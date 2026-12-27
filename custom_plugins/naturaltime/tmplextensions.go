package naturaltime

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/botlabs-gg/yagpdb/v2/common"
	"github.com/botlabs-gg/yagpdb/v2/common/templates"
	"github.com/botlabs-gg/yagpdb/v2/lib/when"
)

//go:embed timezones.json
var timezonesJSON []byte

// tzOffsets maps timezone abbreviations (uppercased) to their UTC offset in minutes.
var tzOffsets map[string]int

// utcOffsetPattern matches explicit UTC/GMT offset expressions.
// e.g. "UTC+1", "GMT-5", "UTC+5:30", "gmt-3:30"
var utcOffsetPattern = regexp.MustCompile(`(?i)\b(UTC|GMT)([+-])(\d{1,2})(?::(\d{2}))?\b`)

// yearPattern matches a standalone four-digit year, e.g. "2027". The
// "when" library's English rule set has no concept of an explicit year
// (ExactMonthDate only captures day + month), so we extract it ourselves
// before parsing and re-apply it to the result afterward.
var yearPattern = regexp.MustCompile(`\b([1-9][0-9]{3})\b`)

// unixTimestampPattern matches input that, once trimmed, is nothing but an
// (optionally negative) integer - i.e. a raw Unix timestamp in seconds.
var unixTimestampPattern = regexp.MustCompile(`^-?\d+$`)

const (
	// minTimestampYear/maxTimestampYear bound what we consider a "real"
	// calendar date when interpreting a raw Unix timestamp. This keeps
	// wildly out-of-range numbers (which would still technically convert
	// to *some* time.Time) from being treated as valid dates.
	minTimestampYear = 1
	maxTimestampYear = 9999
)

var logger = common.GetPluginLogger(&Plugin{})

type Plugin struct{}

func (p *Plugin) PluginInfo() *common.PluginInfo {
	return &common.PluginInfo{
		Name:     "Natural Time Parser",
		SysName:  "naturaltime",
		Category: common.PluginCategoryMisc,
	}
}

// RegisterPlugin registers naturaltime with YAGPDB.
// Called from cmd/yagpdb/main.go alongside other plugin registrations.
func RegisterPlugin() {
	common.RegisterPlugin(&Plugin{})
}

func init() {
	if err := json.Unmarshal(timezonesJSON, &tzOffsets); err != nil {
		logger.WithError(err).Fatal("naturaltime: failed to parse timezones.json")
		return
	}

	// Uppercase all keys so lookups are case-insensitive.
	for k, v := range tzOffsets {
		upper := strings.ToUpper(k)
		if upper != k {
			tzOffsets[upper] = v
			delete(tzOffsets, k)
		}
	}

	templates.RegisterSetupFunc(func(ctx *templates.Context) {
		ctx.ContextFuncs["parseNaturalTime"] = tmplParseNaturalTime(ctx)
	})
}

// parseTimezone attempts to extract a timezone from the input string.
// It checks for UTC/GMT offset expressions first (e.g. "UTC+1", "GMT-5:30"),
// then scans whitespace-separated tokens against the known abbreviations map
// (e.g. "EDT", "CEST").
// Returns the resolved location, the input string with the timezone removed,
// and whether a timezone was found.
func parseTimezone(input string) (*time.Location, string, bool) {
	// Check for UTC+N / GMT-N style offsets first.
	if m := utcOffsetPattern.FindStringSubmatchIndex(input); m != nil {
		full := input[m[0]:m[1]]
		sign := input[m[4]:m[5]]
		hoursStr := input[m[6]:m[7]]

		hours, _ := strconv.Atoi(hoursStr)
		minutes := 0
		if m[8] != -1 {
			minutes, _ = strconv.Atoi(input[m[8]:m[9]])
		}

		offsetMinutes := hours*60 + minutes
		if sign == "-" {
			offsetMinutes = -offsetMinutes
		}

		loc := time.FixedZone(full, offsetMinutes*60)
		cleaned := strings.TrimSpace(utcOffsetPattern.ReplaceAllString(input, ""))
		return loc, cleaned, true
	}

	// Scan whitespace-separated tokens for a known timezone abbreviation.
	for token := range strings.FieldsSeq(input) {
		upper := strings.ToUpper(token)
		if offsetMinutes, ok := tzOffsets[upper]; ok {
			loc := time.FixedZone(upper, offsetMinutes*60)
			cleaned := strings.TrimSpace(strings.Replace(input, token, "", 1))
			return loc, cleaned, true
		}
	}

	return nil, input, false
}

// parseYear extracts an explicit standalone four-digit year from the
// input, if present. Returns the year, the input with the year token
// removed (so it doesn't confuse the "when" parser's day/month rules),
// and whether a year was found.
func parseYear(input string) (int, string, bool) {
	loc := yearPattern.FindStringIndex(input)
	if loc == nil {
		return 0, input, false
	}

	year, err := strconv.Atoi(input[loc[0]:loc[1]])
	if err != nil {
		return 0, input, false
	}

	cleaned := input[:loc[0]] + " " + input[loc[1]:]
	cleaned = strings.Join(strings.Fields(cleaned), " ")

	return year, cleaned, true
}

// parseUnixTimestamp checks whether the trimmed input is nothing but a raw
// Unix timestamp (seconds since epoch). isTimestamp reports whether the
// input even looked like a timestamp (i.e. was purely numeric); validDate
// reports whether that timestamp resolves to a sane, real calendar date.
func parseUnixTimestamp(trimmed string) (t time.Time, isTimestamp bool, validDate bool) {
	if !unixTimestampPattern.MatchString(trimmed) {
		return time.Time{}, false, false
	}

	seconds, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		// Too large/small to fit an int64 - not a usable timestamp.
		return time.Time{}, true, false
	}

	t = time.Unix(seconds, 0).UTC()
	year := t.Year()

	return t, true, year >= minTimestampYear && year <= maxTimestampYear
}

// tmplParseNaturalTime parses a natural language time string, automatically
// detecting any timezone abbreviation, UTC/GMT offset, or explicit year in
// the input. If the input is instead a raw Unix timestamp, it's used
// directly provided it resolves to a real calendar date - otherwise an
// error is returned rather than falling through to natural language
// parsing. Returns a time.Time in UTC.
//
// Counts against the template's generic API-call budget (100 calls per execution).
//
// Usage in a custom command:
//
//	{{$t := parseNaturalTime "tomorrow at 9pm EDT"}}
//	{{$t := parseNaturalTime "friday 3pm UTC+1"}}
//	{{$t := parseNaturalTime "next monday 10am GMT-5:30"}}
//	{{$t := parseNaturalTime "2 January 2027 at 5pm EST"}}
//	{{$t := parseNaturalTime "1735689600"}}
//	{{$t.Format "2006-01-02T15:04:05Z"}}
func tmplParseNaturalTime(ctx *templates.Context) interface{} {
	return func(input string) (time.Time, error) {
		if ctx.IncreaseCheckGenericAPICall() {
			return time.Time{}, templates.ErrTooManyAPICalls
		}

		trimmed := strings.TrimSpace(input)

		// A raw Unix timestamp bypasses natural language / timezone
		// parsing entirely - it's already an absolute point in time.
		if t, isTimestamp, validDate := parseUnixTimestamp(trimmed); isTimestamp {
			if !validDate {
				return time.Time{}, fmt.Errorf("could not understand time: %q", input)
			}
			return t.Truncate(time.Minute), nil
		}

		loc, cleaned, foundTZ := parseTimezone(input)
		if !foundTZ {
			return time.Time{}, fmt.Errorf("No timezone provided. Could not understand time.")
		}

		year, cleaned, foundYear := parseYear(cleaned)

		base := time.Now().In(loc)
		r, err := when.EN.Parse(cleaned, base)
		if err != nil {
			return time.Time{}, err
		}
		if r == nil {
			return time.Time{}, fmt.Errorf("could not understand time: %q", input)
		}

		result := r.Time
		if foundYear {
			result = time.Date(year, result.Month(), result.Day(), result.Hour(), result.Minute(), result.Second(), result.Nanosecond(), result.Location())
		}

		return result.UTC().Truncate(time.Minute), nil
	}
}

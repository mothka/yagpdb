package naturaltime

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // fallback if the host has no time zone database

	"github.com/botlabs-gg/yagpdb/v2/common"
	"github.com/botlabs-gg/yagpdb/v2/common/templates"
	"github.com/botlabs-gg/yagpdb/v2/lib/when"
	"github.com/botlabs-gg/yagpdb/v2/lib/when/rules/en"
)

//go:embed timezones.json
var timezonesJSON []byte

// tzOffsets maps timezone abbreviations (uppercased) to their UTC offset in minutes.
var tzOffsets map[string]int

// regionalZoneNames are the generic abbreviations that follow daylight saving
// time. They are checked before the fixed offsets in timezones.json.
var regionalZoneNames = map[string]string{
	"ET": "America/New_York",
	"CT": "America/Chicago",
	"MT": "America/Denver",
	"PT": "America/Los_Angeles",
}

// regionalZones holds the loaded locations for regionalZoneNames.
var regionalZones = make(map[string]*time.Location)

// utcOffsetPattern matches explicit UTC/GMT offset expressions.
// e.g. "UTC+1", "GMT-5", "UTC+5:30", "gmt-3:30"
var utcOffsetPattern = regexp.MustCompile(`(?i)\b(UTC|GMT)([+-])(\d{1,2})(?::(\d{2}))?\b`)

// yearPattern matches a standalone four-digit year, e.g. "2027". The
// "when" library's English rule set has no concept of an explicit year
// (ExactMonthDate only captures day + month), so we extract it ourselves
// before parsing and re-apply it to the result afterward.
var yearPattern = regexp.MustCompile(`\b([1-9][0-9]{3})\b`)

// monthPattern matches a month name, as understood by the "when" library.
var monthPattern = regexp.MustCompile(`(?i)\b` + en.MONTH_OFFSET_PATTERN + `(?:\W|$)`)

// monthThenTimePattern matches a month name directly followed by a clock time,
// e.g. "March 11:59pm". The "when" library reads the hour there as the day of
// the month ("6 March 11:59pm" becomes 11 March), so we put "at" in between.
var monthThenTimePattern = regexp.MustCompile(`(?i)\b(` + en.MONTH_OFFSET_PATTERN + `),?\s*(\d{1,2}(?::\d{2}|\s*[ap]\.?m\b))`)

// unixTimestampPattern matches input that, once trimmed, is nothing but an
// (optionally negative) integer - i.e. a raw Unix timestamp in seconds.
var unixTimestampPattern = regexp.MustCompile(`^-?\d+$`)

// discordTimestampPattern matches a Discord timestamp tag, with or without a
// style letter, e.g. "<t:1800227700>" or "<t:1800227700:R>".
var discordTimestampPattern = regexp.MustCompile(`^<t:(-?\d+)(?::[tTdDfFsSR])?>$`)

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

	for abbreviation, name := range regionalZoneNames {
		loc, err := time.LoadLocation(name)
		if err != nil {
			logger.WithError(err).Fatal("naturaltime: failed to load time zone " + name)
			return
		}
		regionalZones[abbreviation] = loc
	}

	templates.RegisterSetupFunc(func(ctx *templates.Context) {
		ctx.ContextFuncs["parseNaturalTime"] = tmplParseNaturalTime(ctx)
	})
}

// parseTimezone attempts to extract a timezone from the input string.
// It checks for UTC/GMT offset expressions first (e.g. "UTC+1", "GMT-5:30"),
// then scans whitespace-separated tokens against the regional abbreviations
// (e.g. "ET", "PT") and the fixed-offset ones (e.g. "EDT", "CEST").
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
	tokens := strings.Fields(input)
	for i, token := range tokens {
		upper := strings.ToUpper(token)
		loc, ok := regionalZones[upper]
		if !ok {
			offsetMinutes, known := tzOffsets[upper]
			if !known {
				continue
			}
			loc = time.FixedZone(upper, offsetMinutes*60)
		}
		// Remove this token only. A substring replace would also hit words
		// that contain it, such as the "ct" in "oct" or the "pt" in "sept".
		cleaned := strings.Join(append(tokens[:i:i], tokens[i+1:]...), " ")
		return loc, cleaned, true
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

// parseNaturalTimeAt does the parsing for parseNaturalTime, relative to now.
func parseNaturalTimeAt(input string, now time.Time) (time.Time, error) {
	trimmed := strings.TrimSpace(input)
	// A Discord timestamp tag is treated like the bare number inside it.
	if m := discordTimestampPattern.FindStringSubmatch(trimmed); m != nil {
		trimmed = m[1]
	}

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
	cleaned = monthThenTimePattern.ReplaceAllString(cleaned, "${1} at ${2}")

	base := now.In(loc)
	r, err := when.EN.Parse(cleaned, base)
	if err != nil {
		return time.Time{}, err
	}
	if r == nil {
		return time.Time{}, fmt.Errorf("could not understand time: %q", input)
	}

	result := r.Time
	switch {
	case foundYear:
		result = time.Date(year, result.Month(), result.Day(), result.Hour(), result.Minute(), result.Second(), result.Nanosecond(), result.Location())
	case monthPattern.MatchString(cleaned) && result.Before(base.Truncate(time.Minute)):
		// A month and day without a year means the next time that date comes around.
		result = result.AddDate(1, 0, 0)
	}

	return result.UTC().Truncate(time.Minute), nil
}

// tmplParseNaturalTime parses a natural language time string, automatically
// detecting any timezone abbreviation, UTC/GMT offset, or explicit year in
// the input. ET, CT, MT and PT follow daylight saving time on the date given;
// other abbreviations are fixed offsets. A date with a month name but no year
// that has already passed is moved to next year. If the input is instead a raw
// Unix timestamp or a Discord timestamp tag, it's used directly provided it resolves to a real calendar
// date - otherwise an error is returned rather than falling through to natural
// language parsing. Returns a time.Time in UTC.
//
// Counts against the template's generic API-call budget (100 calls per execution).
//
// Usage in a custom command:
//
//	{{$t := parseNaturalTime "tomorrow at 9pm ET"}}
//	{{$t := parseNaturalTime "friday 3pm UTC+1"}}
//	{{$t := parseNaturalTime "next monday 10am GMT-5:30"}}
//	{{$t := parseNaturalTime "2 January 2027 at 5pm EST"}}
//	{{$t := parseNaturalTime "1735689600"}}
//	{{$t := parseNaturalTime "<t:1735689600:R>"}}
//	{{$t.Format "2006-01-02T15:04:05Z"}}
func tmplParseNaturalTime(ctx *templates.Context) interface{} {
	return func(input string) (time.Time, error) {
		if ctx.IncreaseCheckGenericAPICall() {
			return time.Time{}, templates.ErrTooManyAPICalls
		}
		return parseNaturalTimeAt(input, time.Now())
	}
}

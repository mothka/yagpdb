// todo: https://github.com/olebedev/when may update soon to account for years. If that happens, take this logic out of this plugin.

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

// Unix timestamps are accepted as seconds (9-10 digits) or milliseconds (13 digits).
// Requiring at least 9 digits prevents ordinary day/year numbers from being treated as timestamps.
var unixSecondsPattern = regexp.MustCompile(`^-?\d{9,10}$`)
var unixMillisPattern = regexp.MustCompile(`^-?\d{13}$`)

// Discord timestamp syntax: <t:UNIX_SECONDS> or <t:UNIX_SECONDS:STYLE>.
// Supported styles are t, T, d, D, f, F, and R.
var discordTimestampPattern = regexp.MustCompile(`^<t:(-?\d+)(?::[tTdDfFR])?>$`)

var explicitYearPattern = regexp.MustCompile(`\b(\d{4})\b`)

const (
	monthPattern = `(?:jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|jun(?:e)?|jul(?:y)?|aug(?:ust)?|sep(?:t(?:ember)?)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)`
	dayPattern   = `(?:\d{1,2}(?:st|nd|rd|th)?|first|second|third|fourth|fifth|sixth|seventh|eighth|ninth|tenth|eleventh|twelfth|thirteenth|fourteenth|fifteenth|sixteenth|seventeenth|eighteenth|nineteenth|twentieth|twenty(?:[- ](?:first|second|third|fourth|fifth|sixth|seventh|eighth|ninth))?|thirtieth|thirty[- ]first)`
)

// monthDayPattern matches the month/day forms understood by when.EN. It is used
// to distinguish an omitted year from relative expressions such as "yesterday"
// or "last Friday", which should remain in the past when appropriate.
var monthDayPattern = regexp.MustCompile(`(?i)(?:\b` + dayPattern + `\s+(?:of\s+)?` + monthPattern + `\.?(?:\s|,|$)|\b` + monthPattern + `\.?\s+` + dayPattern + `\b)`)

var logger = common.GetPluginLogger(&Plugin{})

type Plugin struct{}

func (p *Plugin) PluginInfo() *common.PluginInfo {
	return &common.PluginInfo{
		Name:     "Custom Natural Time Parser",
		SysName:  "custom_naturaltime",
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

// parseUnixTimestamp recognises Unix timestamps in seconds or milliseconds.
// Unix timestamps already identify an absolute instant, so they are returned in UTC
// and do not require a timezone in the input.
func parseUnixTimestamp(input string) (time.Time, bool) {
	input = strings.TrimSpace(input)

	if unixSecondsPattern.MatchString(input) {
		unix, err := strconv.ParseInt(input, 10, 64)
		if err == nil {
			return time.Unix(unix, 0).UTC(), true
		}
	}

	if unixMillisPattern.MatchString(input) {
		unixMillis, err := strconv.ParseInt(input, 10, 64)
		if err == nil {
			return time.UnixMilli(unixMillis).UTC(), true
		}
	}

	return time.Time{}, false
}

// parseDiscordTimestamp recognises a Discord timestamp tag, such as
// <t:1798761600:R>. Discord timestamps always contain Unix seconds; the
// optional style suffix only changes how Discord displays the timestamp.
func parseDiscordTimestamp(input string) (time.Time, bool) {
	matches := discordTimestampPattern.FindStringSubmatch(strings.TrimSpace(input))
	if matches == nil {
		return time.Time{}, false
	}

	unix, err := strconv.ParseInt(matches[1], 10, 64)
	if err != nil {
		return time.Time{}, false
	}

	return time.Unix(unix, 0).UTC(), true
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

// tmplParseNaturalTime parses a natural language time string, automatically
// detecting any timezone abbreviation or UTC/GMT offset in the input.
// Month/day dates without a year are resolved to their next occurrence if this
// year's date has already passed. An explicit year is honoured, including past years.
// Unix timestamps in seconds or milliseconds, including Discord timestamp tags, are also accepted without a timezone.
// Returns a time.Time in UTC.
//
// Counts against the template's generic API-call budget (100 calls per execution).
//
// Usage in a custom command:
//
//	{{$t := parseNaturalTime "tomorrow at 9pm EDT"}}
//	{{$t := parseNaturalTime "friday 3pm UTC+1"}}
//	{{$t := parseNaturalTime "next monday 10am GMT-5:30"}}
//	{{$t := parseNaturalTime "1 January 2027 UTC"}}
//	{{$t := parseNaturalTime "1798761600"}} // Unix seconds
//	{{$t := parseNaturalTime "<t:1798761600:R>"}} // Discord timestamp
//	{{$t.Format "2006-01-02T15:04:05Z"}}
func tmplParseNaturalTime(ctx *templates.Context) interface{} {
	return func(input string) (time.Time, error) {
		if ctx.IncreaseCheckGenericAPICall() {
			return time.Time{}, templates.ErrTooManyAPICalls
		}

		input = strings.TrimSpace(input)
		if parsed, ok := parseDiscordTimestamp(input); ok {
			return parsed, nil
		}
		if parsed, ok := parseUnixTimestamp(input); ok {
			return parsed, nil
		}

		loc, cleaned, foundTZ := parseTimezone(input)
		if !foundTZ {
			return time.Time{}, fmt.Errorf("No timezone provided. Could not understand time.")
		}

		// A timestamp may also be followed by a timezone token. The timezone does
		// not change the instant represented by the timestamp.
		if parsed, ok := parseUnixTimestamp(cleaned); ok {
			return parsed, nil
		}

		base := time.Now().In(loc)
		hasMonthDay := monthDayPattern.MatchString(cleaned)
		hasExplicitYear := false
		if hasMonthDay {
			if yearMatch := explicitYearPattern.FindStringSubmatch(cleaned); len(yearMatch) > 1 {
				year, err := strconv.Atoi(yearMatch[1])
				if err != nil || year < 1 || year > 9999 {
					return time.Time{}, fmt.Errorf("invalid year in time expression: %q", yearMatch[1])
				}

				hasExplicitYear = true
				// The when parser uses the supplied base year for month/day rules.
				// Removing the year avoids it being mistaken for another numeric rule.
				cleaned = strings.TrimSpace(explicitYearPattern.ReplaceAllString(cleaned, " "))
				base = time.Date(year, base.Month(), base.Day(), base.Hour(), base.Minute(), base.Second(), base.Nanosecond(), loc)
			}
		}

		r, err := when.EN.Parse(cleaned, base)
		if err != nil {
			return time.Time{}, err
		}
		if r == nil {
			return time.Time{}, fmt.Errorf("could not understand time: %q", input)
		}

		parsed := r.Time.In(loc)
		if hasMonthDay && !hasExplicitYear && parsed.Before(base) {
			// Only roll forward month/day expressions without an explicit year.
			// Relative expressions such as "yesterday" and "last Friday" are untouched.
			parsed = parsed.AddDate(1, 0, 0)
		}

		return parsed.UTC().Truncate(time.Minute), nil
	}
}

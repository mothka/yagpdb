package naturaltime

import (
	"strings"
	"testing"
	"time"
)

func TestParseNaturalTimeAt(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 30, 500, time.UTC)

	for input, want := range map[string]string{
		// A day before the month, followed by a time.
		"6 March 11:59pm PST":   "2027-03-07T07:59:00Z",
		"6th March, 11:59pm ET": "2027-03-07T04:59:00Z",
		"6 March 8 pm MT":       "2027-03-07T03:00:00Z",
		"6 March 20:00 UTC":     "2027-03-06T20:00:00Z",

		// Daylight saving follows the event date.
		"July 6 8pm ET":      "2027-07-07T00:00:00Z",
		"July 6 8pm EST":     "2027-07-07T01:00:00Z",
		"December 30 8pm CT": "2026-12-31T02:00:00Z",

		// Removing the zone must not damage the month.
		"oct 5 8pm ct":  "2027-10-06T01:00:00Z",
		"sept 5 8pm pt": "2027-09-06T03:00:00Z",

		// Only passed dates without a year move forward.
		"December 27 8pm ET":    "2026-12-28T01:00:00Z",
		"March 6 2026 8pm PT":   "2026-03-07T04:00:00Z",
		"2 January 2027 5pm ET": "2027-01-02T22:00:00Z",

		"1735689600":       "2025-01-01T00:00:00Z",
		"<t:1735689600>":   "2025-01-01T00:00:00Z",
		"<t:1735689600:R>": "2025-01-01T00:00:00Z",
	} {
		got, err := parseNaturalTimeAt(input, now)
		if err != nil {
			t.Errorf("%q: %v", input, err)
			continue
		}
		if formatted := got.Format(time.RFC3339); formatted != want {
			t.Errorf("%q = %s, want %s", input, formatted, want)
		}
	}
}

func TestParseNaturalTimeAtNeedsATimezone(t *testing.T) {
	_, err := parseNaturalTimeAt("6 March 8pm", time.Now())
	if err == nil || !strings.Contains(err.Error(), "timezone") {
		t.Fatalf("expected a timezone error, got %v", err)
	}
}

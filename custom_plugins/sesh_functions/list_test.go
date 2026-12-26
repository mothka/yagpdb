package sesh_functions

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/botlabs-gg/yagpdb/v2/common/templates"
)

func listedEvent(id, name, channel string, start time.Time, end time.Duration) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"channel_id":%s,"start_time":%q,"end_time":%q}`,
		id, name, channel, start.UTC().Format(time.RFC3339), start.Add(end).UTC().Format(time.RFC3339))
}

// useListServer serves the events in two pages, regardless of the date filters,
// so the client-side filtering is exercised too.
func useListServer(t *testing.T) *seshTestServer {
	t.Helper()
	now := time.Now()
	channel := `"` + testChannelID + `"`
	pages := [][]string{
		{
			listedEvent("3", "Movie Night", channel, now.Add(48*time.Hour), time.Hour),
			listedEvent("2", "Game Night", `"999"`, now.Add(24*time.Hour), time.Hour),
			listedEvent("9", "Web only", `null`, now.Add(24*time.Hour), time.Hour),
		},
		{
			listedEvent("1", "Old Game", channel, now.Add(-48*time.Hour), time.Hour),
			listedEvent("4", "Running Now", channel, now.Add(-time.Minute), time.Hour),
		},
	}
	return useSeshServer(t, func(w http.ResponseWriter, r *http.Request) {
		page, more := 0, true
		if r.URL.Query().Get("offset") != "0" {
			page, more = 1, false
		}
		fmt.Fprintf(w, `{"data":[%s],"pagination":{"has_more":%t}}`, strings.Join(pages[page], ","), more)
	})
}

func listedIDs(events templates.Slice) string {
	ids := make([]string, len(events))
	for i, event := range events {
		ids[i] = event.(templates.SDict)["id"].(string)
	}
	return strings.Join(ids, ",")
}

func TestListSeshEventsFilters(t *testing.T) {
	for name, tc := range map[string]struct {
		input []any
		want  string
	}{
		"default is upcoming": {nil, "2,3"},
		"completed":           {[]any{templates.SDict{"status": "completed"}}, "1"},
		"all":                 {[]any{templates.SDict{"status": "all"}}, "1,4,2,3"},
		"channel":             {[]any{templates.SDict{"channel_id": int64(223456789012345678)}}, "3"},
		"title regex":         {[]any{templates.SDict{"status": "all", "title_regex": `(?i)game`}}, "1,2"},
		"regex is cased":      {[]any{templates.SDict{"title_regex": `game`}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			useListServer(t)
			events, err := listSeshEvents(context.Background(), testGuildID, tc.input...)
			if err != nil {
				t.Fatal(err)
			}
			if got := listedIDs(events); got != tc.want {
				t.Fatalf("ids = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestListSeshEventsInATemplate(t *testing.T) {
	srv := useListServer(t)
	out, err := execTemplate(t, newTestContext(testGuildID),
		`{{ range listSeshEvents (sdict "channel_id" "`+testChannelID+`") }}{{ .title }} {{ .link }} {{ gt .start_time.Unix 0 }}{{ end }}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("Movie Night https://discord.com/channels/%d/%s/3 true", testGuildID, testChannelID)
	if out != want {
		t.Fatalf("output = %q, want %q", out, want)
	}
	call := srv.lastCall(t)
	if call.method != http.MethodGet || call.path != "/api/v1/events" || !strings.Contains(call.query, "start_after=") || !strings.Contains(call.query, "offset=3") {
		t.Fatalf("unexpected request %s %s?%s", call.method, call.path, call.query)
	}
}

func TestListSeshEventsRejectsBadFilters(t *testing.T) {
	srv := useListServer(t)
	for want, input := range map[string]any{
		"at most one sdict": "all",
		`"status" must be`:  templates.SDict{"status": "old"},
		"title_regex":       templates.SDict{"title_regex": "("},
		"unsupported":       templates.SDict{"title": "x"},
		"wrong type":        templates.SDict{"status": 1},
		"start_after":       templates.SDict{"start_after": "tomorrow"},
	} {
		_, err := listSeshEvents(context.Background(), testGuildID, input)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("expected error containing %q, got %v", want, err)
		}
	}
	if srv.callCount() != 0 {
		t.Fatalf("invalid filters must not send requests, got %d", srv.callCount())
	}
}

func TestListSeshEventsStopsAtThePageCap(t *testing.T) {
	srv := useSeshServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"1"}],"pagination":{"has_more":true}}`)
	})
	_, err := listSeshEvents(context.Background(), testGuildID)
	if err == nil || !strings.Contains(err.Error(), "narrow the list") || srv.callCount() != seshMaxListPages {
		t.Fatalf("calls = %d, err = %v", srv.callCount(), err)
	}
}

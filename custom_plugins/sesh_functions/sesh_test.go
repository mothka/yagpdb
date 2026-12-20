package sesh_functions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/botlabs-gg/yagpdb/v2/common/templates"
	"github.com/botlabs-gg/yagpdb/v2/lib/dstate"
	"github.com/botlabs-gg/yagpdb/v2/lib/template"
)

const (
	testGuildID   int64 = 123456789012345678
	testChannelID       = "223456789012345678"
	testMessageID       = "323456789012345678"
	testStart           = "2026-12-01T21:00:00-05:00"
)

func testToken(guildID int64) string {
	return fmt.Sprintf("sesh_g%d_unit-test-secret", guildID)
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

type seshCall struct {
	method string
	path   string
	header http.Header
	body   []byte
}

type seshTestServer struct {
	*httptest.Server
	mu    sync.Mutex
	calls []seshCall
}

func (s *seshTestServer) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *seshTestServer) lastCall(t *testing.T) seshCall {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 {
		t.Fatal("expected at least one request to the Sesh test server")
	}
	return s.calls[len(s.calls)-1]
}

func createdResponse(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte(`{"data":{"id":"` + testMessageID + `","name":"Game Night","rsvp_count":3,"nested":{"ok":true},"list":[1,2]}}`))
}

// useSeshServer points the plugin at a local test server and gives the test
// isolated globals: a guild token, a fresh rate limiter and an empty template
// directory. A nil handler answers 201 with an event.
func useSeshServer(t *testing.T, handler http.HandlerFunc) *seshTestServer {
	t.Helper()
	if handler == nil {
		handler = createdResponse
	}
	srv := &seshTestServer{}
	srv.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := new(bytes.Buffer)
		_, _ = body.ReadFrom(r.Body)
		srv.mu.Lock()
		srv.calls = append(srv.calls, seshCall{r.Method, r.URL.Path, r.Header.Clone(), body.Bytes()})
		srv.mu.Unlock()
		handler(w, r)
	}))

	oldBase, oldLimiter, oldTimeout := seshAPIBaseURL, seshLimiter, seshRequestTimeout
	seshAPIBaseURL = srv.URL + "/api/v1"
	seshLimiter = newSeshRateLimiter(1000, time.Minute)
	t.Cleanup(func() {
		srv.Close()
		seshAPIBaseURL, seshLimiter, seshRequestTimeout = oldBase, oldLimiter, oldTimeout
	})

	t.Setenv("SESH_API_TOKEN", "")
	t.Setenv(fmt.Sprintf("SESH_API_TOKEN_%d", testGuildID), testToken(testGuildID))
	t.Setenv("SESH_TEMPLATES_DIR", t.TempDir())
	return srv
}

func decodeBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	decoded, err := decodeJSONObject(body, "request body is not a JSON object")
	if err != nil {
		t.Fatal(err)
	}
	return decoded
}

func number(t *testing.T, value any) string {
	t.Helper()
	n, ok := value.(json.Number)
	if !ok {
		t.Fatalf("expected a JSON number, got %T (%v)", value, value)
	}
	return n.String()
}

func baseEvent(extra map[string]any) map[string]any {
	event := map[string]any{"name": "Game Night", "start_time": testStart, "channel_id": testChannelID}
	for key, value := range extra {
		event[key] = value
	}
	return event
}

func mustEncode(t *testing.T, input map[string]any) map[string]any {
	t.Helper()
	body, _, err := encodeSeshCreateEventRequest(testGuildID, input)
	if err != nil {
		t.Fatalf("encodeSeshCreateEventRequest returned error: %v", err)
	}
	return decodeBody(t, body)
}

func expectEncodeError(t *testing.T, input map[string]any, wantSubstring string) {
	t.Helper()
	_, _, err := encodeSeshCreateEventRequest(testGuildID, input)
	if err == nil {
		t.Fatalf("expected an error containing %q, got nil", wantSubstring)
	}
	if !strings.Contains(err.Error(), wantSubstring) {
		t.Fatalf("expected error containing %q, got %q", wantSubstring, err.Error())
	}
}

func writeTemplate(t *testing.T, root string, guildID int64, name, content string) {
	t.Helper()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("%d_%s.json", guildID, name)), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newTestContext(guildID int64) *templates.Context {
	ctx := &templates.Context{
		ContextFuncs: make(map[string]any),
		GS:           &dstate.GuildSet{GuildState: dstate.GuildState{ID: guildID}},
		Counters:     make(map[string]int),
	}
	registerSeshTemplateFuncs(ctx)
	return ctx
}

// execTemplate runs src the way YAGPDB does: the context functions are bound
// to the template, with sdict/cslice available from the template package.
func execTemplate(t *testing.T, ctx *templates.Context, src string, data map[string]any) (string, error) {
	t.Helper()
	funcs := template.FuncMap{
		"sdict":      templates.StringKeyDictionary,
		"cslice":     templates.CreateSlice,
		"toDuration": time.ParseDuration,
	}
	for name, fn := range ctx.ContextFuncs {
		funcs[name] = fn
	}
	tmpl, err := template.New("test").Funcs(funcs).Parse(src)
	if err != nil {
		t.Fatalf("template does not parse: %v", err)
	}
	var out bytes.Buffer
	err = tmpl.Execute(&out, data)
	return out.String(), err
}

// ---------------------------------------------------------------------------
// Duration, RSVP lock and ID conversion
// ---------------------------------------------------------------------------

func TestDurationSecondsConvertToMilliseconds(t *testing.T) {
	for name, tc := range map[string]struct {
		input any
		want  string
	}{
		"integer seconds":    {5400, "5400000"},
		"fractional seconds": {1.5, "1500"},
		"float seconds":      {float64(7200), "7200000"},
		"time.Duration":      {2 * time.Hour, "7200000"},
		"sub-millisecond":    {0.0006, "1"},
	} {
		t.Run(name, func(t *testing.T) {
			decoded := mustEncode(t, baseEvent(map[string]any{"duration": tc.input}))
			if got := number(t, decoded["duration"]); got != tc.want {
				t.Fatalf("duration = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestDurationRejectsInvalidValues(t *testing.T) {
	for name, tc := range map[string]struct {
		input any
		want  string
	}{
		"zero":        {0, "greater than zero"},
		"negative":    {-5, "cannot be negative"},
		"rounds to 0": {0.0004, "greater than zero"},
		"string":      {"7200", "number of seconds"},
		"bool":        {true, "number of seconds"},
		"too large":   {1e15, "too large"},
	} {
		t.Run(name, func(t *testing.T) {
			expectEncodeError(t, baseEvent(map[string]any{"duration": tc.input}), tc.want)
		})
	}
}

func TestRSVPLockConvertsSecondsAndDropsAlias(t *testing.T) {
	decoded := mustEncode(t, baseEvent(map[string]any{"rsvp_lock_before": 3600}))
	if _, exists := decoded["rsvp_lock_before"]; exists {
		t.Fatal("command-facing rsvp_lock_before must not be sent to Sesh")
	}
	if got := number(t, decoded["rsvp_lock_before_ms"]); got != "3600000" {
		t.Fatalf("rsvp_lock_before_ms = %s, want 3600000", got)
	}
}

func TestRSVPLockZeroIsAllowedAndNegativeIsRejected(t *testing.T) {
	decoded := mustEncode(t, baseEvent(map[string]any{"rsvp_lock_before": 0}))
	if got := number(t, decoded["rsvp_lock_before_ms"]); got != "0" {
		t.Fatalf("rsvp_lock_before_ms = %s, want 0", got)
	}
	expectEncodeError(t, baseEvent(map[string]any{"rsvp_lock_before": -1}), "cannot be negative")
}

func TestRSVPLockRejectsMillisecondInput(t *testing.T) {
	expectEncodeError(t, baseEvent(map[string]any{"rsvp_lock_before_ms": 3600000}), "use rsvp_lock_before in seconds")
}

func TestOutboundFieldNamesAreTheAPINames(t *testing.T) {
	decoded := mustEncode(t, baseEvent(map[string]any{
		"duration":         60,
		"rsvp_lock_before": 60,
		"custom_notifications": []any{
			map[string]any{"fire_before": 60, "message_title": "x"},
		},
	}))
	for _, forbidden := range []string{"rsvp_lock_before", "custom_notifications", "template", "mirror_to_native_event"} {
		if _, exists := decoded[forbidden]; exists {
			t.Errorf("command-facing key %q leaked into the outbound request", forbidden)
		}
	}
	for _, required := range []string{"duration", "rsvp_lock_before_ms", "server_reminders"} {
		if _, exists := decoded[required]; !exists {
			t.Errorf("API field %q is missing from the outbound request", required)
		}
	}
}

func TestDiscordIDsAcceptIntegersAndStrings(t *testing.T) {
	decoded := mustEncode(t, map[string]any{
		"name":              "Game Night",
		"start_time":        testStart,
		"channel_id":        int64(223456789012345678), // what .Channel.ID is in YAGPDB
		"eligible_role_ids": []any{int64(111111111111111111), "222222222222222222"},
		"forum_tag_ids":     []any{int64(333333333333333333)},
		"on_create_mentions": map[string]any{
			"user_ids": []any{int64(444444444444444444)},
			"role_ids": []any{"555555555555555555"},
		},
		"on_start_mentions":  nil,
		"attendee_role_data": map[string]any{"role_ids": []any{int64(666666666666666666)}, "remove_on_end": true},
	})
	if decoded["channel_id"] != "223456789012345678" {
		t.Fatalf("channel_id = %#v, want the string 223456789012345678", decoded["channel_id"])
	}
	if got := decoded["eligible_role_ids"].([]any); got[0] != "111111111111111111" || got[1] != "222222222222222222" {
		t.Fatalf("eligible_role_ids = %#v", got)
	}
	if got := decoded["forum_tag_ids"].([]any); got[0] != "333333333333333333" {
		t.Fatalf("forum_tag_ids = %#v", got)
	}
	create := decoded["on_create_mentions"].(map[string]any)
	if create["user_ids"].([]any)[0] != "444444444444444444" || create["role_ids"].([]any)[0] != "555555555555555555" {
		t.Fatalf("on_create_mentions = %#v", create)
	}
	if _, exists := decoded["on_start_mentions"]; exists {
		t.Fatal("a null on_start_mentions should be dropped")
	}
	if decoded["attendee_role_data"].(map[string]any)["role_ids"].([]any)[0] != "666666666666666666" {
		t.Fatalf("attendee_role_data = %#v", decoded["attendee_role_data"])
	}
}

func TestDiscordIDsRejectInvalidValues(t *testing.T) {
	for name, tc := range map[string]struct {
		extra map[string]any
		want  string
	}{
		"channel name":      {map[string]any{"channel_id": "#general"}, "channel_id must be a Discord ID"},
		"channel mention":   {map[string]any{"channel_id": "<#223456789012345678>"}, "channel_id must be a Discord ID"},
		"channel float":     {map[string]any{"channel_id": 2.2345678901234568e17}, "too large to be exact"},
		"channel bool":      {map[string]any{"channel_id": true}, "channel_id must be a Discord ID"},
		"role list type":    {map[string]any{"eligible_role_ids": "111"}, "list (cslice)"},
		"role item type":    {map[string]any{"eligible_role_ids": []any{"abc"}}, "eligible_role_ids[0]"},
		"too many tags":     {map[string]any{"forum_tag_ids": []any{"1", "2", "3", "4", "5", "6"}}, "maximum of 5"},
		"mentions type":     {map[string]any{"on_create_mentions": "everyone"}, "on_create_mentions must be an sdict"},
		"mentions key":      {map[string]any{"on_start_mentions": map[string]any{"everyone": true}}, "unsupported on_start_mentions field"},
		"attendee no roles": {map[string]any{"attendee_role_data": map[string]any{}}, "role_ids is required"},
	} {
		t.Run(name, func(t *testing.T) {
			expectEncodeError(t, baseEvent(tc.extra), tc.want)
		})
	}
}

// ---------------------------------------------------------------------------
// Required fields and general validation
// ---------------------------------------------------------------------------

func TestRequiredFields(t *testing.T) {
	for _, field := range []string{"name", "start_time", "channel_id"} {
		t.Run("missing "+field, func(t *testing.T) {
			event := baseEvent(nil)
			delete(event, field)
			expectEncodeError(t, event, "missing required field \""+field+"\"")
		})
		t.Run("empty "+field, func(t *testing.T) {
			expectEncodeError(t, baseEvent(map[string]any{field: "  "}), field)
		})
	}
	t.Run("name length", func(t *testing.T) {
		mustEncode(t, baseEvent(map[string]any{"name": strings.Repeat("é", 256)}))
		expectEncodeError(t, baseEvent(map[string]any{"name": strings.Repeat("é", 257)}), "256 characters")
	})
	t.Run("name must be a string", func(t *testing.T) {
		expectEncodeError(t, baseEvent(map[string]any{"name": 5}), "\"name\" must be a non-empty string")
	})
}

func TestStartTimeAcceptsTimeTime(t *testing.T) {
	start := time.Date(2027, 1, 2, 3, 4, 0, 0, time.UTC)
	decoded := mustEncode(t, baseEvent(map[string]any{"start_time": start, "end_time": start.Add(time.Hour)}))
	if decoded["start_time"] != "2027-01-02T03:04:00Z" || decoded["end_time"] != "2027-01-02T04:04:00Z" {
		t.Fatalf("unexpected times: %v / %v", decoded["start_time"], decoded["end_time"])
	}
}

func TestUnsupportedAndNonObjectInput(t *testing.T) {
	expectEncodeError(t, baseEvent(map[string]any{"templat": "x"}), "unsupported Sesh create-event field")
	expectEncodeError(t, baseEvent(map[string]any{"poll": true}), "unsupported Sesh create-event field")
	for name, input := range map[string]any{"string": "x", "nil": nil, "number": 5, "slice": []any{1}} {
		if _, _, err := encodeSeshCreateEventRequest(testGuildID, input); err == nil || !strings.Contains(err.Error(), "expects an sdict") {
			t.Errorf("%s input: expected an sdict error, got %v", name, err)
		}
	}
}

func TestCyclicInputReturnsAnErrorInsteadOfPanicking(t *testing.T) {
	event := baseEvent(nil)
	event["self"] = event
	expectEncodeError(t, event, "nested too deeply")
}

func TestRequestSizeLimit(t *testing.T) {
	expectEncodeError(t, baseEvent(map[string]any{"description": strings.Repeat("a", maxSeshRequestSize)}), "exceeds")
}

func TestTemplateKeyMustBeAString(t *testing.T) {
	expectEncodeError(t, baseEvent(map[string]any{"template": 5}), "non-empty template name")
	expectEncodeError(t, baseEvent(map[string]any{"template": " "}), "non-empty template name")
}

// ---------------------------------------------------------------------------
// Custom notifications
// ---------------------------------------------------------------------------

func TestCustomNotificationsAreConverted(t *testing.T) {
	decoded := mustEncode(t, baseEvent(map[string]any{
		"custom_notifications": []any{
			map[string]any{
				"fire_before":         3600,
				"message_title":       "Starts soon",
				"message_description": "Please join",
				"user_mention_ids":    []any{int64(111111111111111111)},
				"role_mention_ids":    []any{"222222222222222222"},
				"desired_channel_id":  int64(333333333333333333),
			},
			map[string]any{"fire_before": 0.5, "message_description": "Now", "desired_channel_id": ""},
		},
	}))
	reminders, ok := decoded["server_reminders"].([]any)
	if !ok || len(reminders) != 2 {
		t.Fatalf("expected two server_reminders, got %#v", decoded["server_reminders"])
	}
	first := reminders[0].(map[string]any)
	if got := number(t, first["fire_before_ms"]); got != "3600000" {
		t.Fatalf("fire_before_ms = %s, want 3600000", got)
	}
	if _, exists := first["fire_before"]; exists {
		t.Fatal("fire_before (seconds) must not be sent to Sesh")
	}
	if first["message_title"] != "Starts soon" || first["message_description"] != "Please join" {
		t.Fatalf("message fields not retained: %#v", first)
	}
	if first["user_mention_ids"].([]any)[0] != "111111111111111111" || first["role_mention_ids"].([]any)[0] != "222222222222222222" {
		t.Fatalf("mention IDs not normalized to strings: %#v", first)
	}
	if first["desired_channel_id"] != "333333333333333333" {
		t.Fatalf("desired_channel_id = %#v", first["desired_channel_id"])
	}
	second := reminders[1].(map[string]any)
	if got := number(t, second["fire_before_ms"]); got != "500" {
		t.Fatalf("fire_before 0.5 should become 500 ms, got %s", got)
	}
	if _, exists := second["desired_channel_id"]; exists {
		t.Fatal("an empty desired_channel_id should be omitted")
	}
}

func TestCustomNotificationsAtTheLimitsAreAccepted(t *testing.T) {
	notifications := make([]any, 5)
	for i := range notifications {
		notifications[i] = map[string]any{"fire_before": i * 60, "message_title": strings.Repeat("t", 256), "message_description": strings.Repeat("d", 2000)}
	}
	mustEncode(t, baseEvent(map[string]any{"custom_notifications": notifications}))
}

func TestCustomNotificationsValidation(t *testing.T) {
	valid := func(extra map[string]any) map[string]any {
		n := map[string]any{"fire_before": 60, "message_title": "x"}
		for k, v := range extra {
			n[k] = v
		}
		return n
	}
	tooMany := make([]any, 6)
	for i := range tooMany {
		tooMany[i] = valid(nil)
	}
	for name, tc := range map[string]struct {
		value any
		want  string
	}{
		"six notifications":    {tooMany, "maximum of 5"},
		"not a slice":          {"hello", "must be a slice"},
		"item not a map":       {[]any{"x"}, "custom_notifications[0] must be an sdict"},
		"missing fire_before":  {[]any{map[string]any{"message_title": "x"}}, "missing fire_before"},
		"negative fire_before": {[]any{valid(map[string]any{"fire_before": -1})}, "cannot be negative"},
		"string fire_before":   {[]any{valid(map[string]any{"fire_before": "60"})}, "number of seconds"},
		"unknown field":        {[]any{valid(map[string]any{"fire_before_ms": 60000})}, "unsupported custom_notifications[0] field"},
		"no message":           {[]any{map[string]any{"fire_before": 60}}, "message_title or message_description"},
		"blank message":        {[]any{map[string]any{"fire_before": 60, "message_title": "  ", "message_description": ""}}, "message_title or message_description"},
		"title too long":       {[]any{valid(map[string]any{"message_title": strings.Repeat("é", 257)})}, "message_title cannot exceed 256"},
		"description too long": {[]any{valid(map[string]any{"message_description": strings.Repeat("d", 2001)})}, "message_description cannot exceed 2000"},
		"title not a string":   {[]any{valid(map[string]any{"message_title": 5})}, "message_title must be a string"},
		"bad user mention":     {[]any{valid(map[string]any{"user_mention_ids": []any{"someone"}})}, "user_mention_ids[0]"},
		"mention not a list":   {[]any{valid(map[string]any{"role_mention_ids": "123"})}, "list (cslice)"},
		"bad desired channel":  {[]any{valid(map[string]any{"desired_channel_id": "#general"})}, "desired_channel_id"},
	} {
		t.Run(name, func(t *testing.T) {
			expectEncodeError(t, baseEvent(map[string]any{"custom_notifications": tc.value}), tc.want)
		})
	}
}

func TestRawServerRemindersAreRejected(t *testing.T) {
	expectEncodeError(t, baseEvent(map[string]any{
		"server_reminders": []any{map[string]any{"fire_before_ms": 60000}},
	}), "use custom_notifications")
}

func TestNullCustomNotificationsAreIgnored(t *testing.T) {
	decoded := mustEncode(t, baseEvent(map[string]any{"custom_notifications": nil}))
	if _, exists := decoded["server_reminders"]; exists {
		t.Fatal("null custom_notifications should not produce server_reminders")
	}
}

// ---------------------------------------------------------------------------
// Placeholders
// ---------------------------------------------------------------------------

func TestFormatSeshPlaceholder(t *testing.T) {
	for input, expected := range map[string]string{
		"EventName":       "$EventName",
		"$EventName":      "$EventName",
		" DT_Time ":       "$DT_Time",
		"EventRSVPCounts": "$EventRSVPCounts",
		"TS_Duration":     "$TS_Duration",
	} {
		got, err := formatSeshPlaceholder(input)
		if err != nil || got != expected {
			t.Errorf("formatSeshPlaceholder(%q) = %q, %v; want %q", input, got, err, expected)
		}
	}
	for _, input := range []string{"", "$", "../EventName", "Event Name", "$EventName$", "1Event", "Event-Name", "Event\nName"} {
		if _, err := formatSeshPlaceholder(input); err == nil {
			t.Errorf("formatSeshPlaceholder(%q) should reject invalid names", input)
		}
	}
}

func TestEveryNamedPlaceholderFunctionEmitsItsLiteralToken(t *testing.T) {
	ctx := newTestContext(testGuildID)
	if len(seshNamedPlaceholderTokens) < 10 {
		t.Fatalf("expected the placeholder table to keep at least the 10 documented helpers, got %d", len(seshNamedPlaceholderTokens))
	}
	for functionName, token := range seshNamedPlaceholderTokens {
		fn, ok := ctx.ContextFuncs[functionName].(func() string)
		if !ok {
			t.Errorf("%s was not registered as a zero-argument function", functionName)
			continue
		}
		if got := fn(); got != token {
			t.Errorf("%s returned %q, want %q", functionName, got, token)
		}
		// Convention: sesh<Name> emits $<Name>, with Sesh's capitalization intact.
		if want := "$" + strings.TrimPrefix(functionName, "sesh"); token != want {
			t.Errorf("%s emits %q but the naming convention requires %q", functionName, token, want)
		}
	}
	for functionName, want := range map[string]string{
		"seshEventName": "$EventName", "seshEventRSVPCounts": "$EventRSVPCounts",
		"seshDT_Weekday": "$DT_Weekday", "seshDT_DateLong": "$DT_DateLong", "seshDT_Time": "$DT_Time",
		"seshDT_TimezoneShort": "$DT_TimezoneShort", "seshDT_TimeRelative": "$DT_TimeRelative", "seshTS_Duration": "$TS_Duration",
	} {
		if got := seshNamedPlaceholderTokens[functionName]; got != want {
			t.Errorf("%s emits %q, want %q", functionName, got, want)
		}
	}
}

func TestPlaceholdersStayLiteralInTemplateAndInTheRequest(t *testing.T) {
	srv := useSeshServer(t, nil)
	ctx := newTestContext(testGuildID)

	out, err := execTemplate(t, ctx, `{{ seshEventName }}|{{ seshDT_Time }} {{ seshDT_TimezoneShort }}|{{ seshPlaceholder "EventName" }}|{{ print seshEventName " starts" }}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out != "$EventName|$DT_Time $DT_TimezoneShort|$EventName|$EventName starts" {
		t.Fatalf("unexpected placeholder output %q", out)
	}

	_, err = execTemplate(t, ctx, `{{ createSeshEvent (sdict "name" "Game Night" "start_time" "`+testStart+`" "channel_id" "`+testChannelID+`"
		"custom_notifications" (cslice (sdict "fire_before" 3600
			"message_title" (print seshEventName " starts in one hour")
			"message_description" (print "When: " seshDT_Weekday ", " seshDT_DateLong " at " seshDT_Time " " seshDT_TimezoneShort)))) }}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	reminder := decodeBody(t, srv.lastCall(t).body)["server_reminders"].([]any)[0].(map[string]any)
	if reminder["message_title"] != "$EventName starts in one hour" {
		t.Fatalf("title = %q", reminder["message_title"])
	}
	if reminder["message_description"] != "When: $DT_Weekday, $DT_DateLong at $DT_Time $DT_TimezoneShort" {
		t.Fatalf("description = %q", reminder["message_description"])
	}
}

func TestPlaceholdersWorkInThreadAndNativeEventText(t *testing.T) {
	decoded := mustEncode(t, baseEvent(map[string]any{
		"thread_settings":        map[string]any{"name": "$EventName chat"},
		"mirror_to_native_event": true,
		"native_event_data": map[string]any{
			"location":           map[string]any{"type": "event_link"},
			"custom_description": "$EventName at $DT_Time",
		},
	}))
	if decoded["thread_settings"].(map[string]any)["name"] != "$EventName chat" {
		t.Fatal("thread placeholder was altered")
	}
	if decoded["native_event_data"].(map[string]any)["custom_description"] != "$EventName at $DT_Time" {
		t.Fatal("native event placeholder was altered")
	}
}

// ---------------------------------------------------------------------------
// Native Discord events
// ---------------------------------------------------------------------------

func TestNativeEventSwitch(t *testing.T) {
	native := map[string]any{"location": map[string]any{"type": "event_link"}}

	for name, extra := range map[string]map[string]any{
		"omitted":                 {"native_event_data": native},
		"false":                   {"native_event_data": native, "mirror_to_native_event": false},
		"false with invalid data": {"native_event_data": "garbage", "mirror_to_native_event": false},
	} {
		t.Run(name, func(t *testing.T) {
			decoded := mustEncode(t, baseEvent(extra))
			if _, exists := decoded["native_event_data"]; exists {
				t.Fatal("native_event_data must not be sent unless mirror_to_native_event is true")
			}
			if _, exists := decoded["mirror_to_native_event"]; exists {
				t.Fatal("mirror_to_native_event is not an API field")
			}
		})
	}

	decoded := mustEncode(t, baseEvent(map[string]any{"mirror_to_native_event": true, "native_event_data": native}))
	if _, exists := decoded["native_event_data"]; !exists {
		t.Fatal("native_event_data should be sent when mirroring is enabled")
	}
	if _, exists := decoded["mirror_to_native_event"]; exists {
		t.Fatal("mirror_to_native_event is not an API field")
	}
}

func TestNativeEventFullPayloadMatchesTheDocumentedShape(t *testing.T) {
	decoded := mustEncode(t, baseEvent(map[string]any{
		"mirror_to_native_event": true,
		"native_event_data": map[string]any{
			"location":           map[string]any{"type": "voice_channel", "value": int64(333333333333333333)},
			"custom_description": "Join us for the event!",
			"image_url":          "https://example.com/banner.png",
		},
	}))
	want := `{"custom_description":"Join us for the event!","image_url":"https://example.com/banner.png","location":{"type":"voice_channel","value":"333333333333333333"}}`
	got, _ := json.Marshal(decoded["native_event_data"])
	if string(got) != want {
		t.Fatalf("native_event_data = %s\nwant %s", got, want)
	}
}

func TestNativeEventValidation(t *testing.T) {
	mirror := func(native any) map[string]any {
		return baseEvent(map[string]any{"mirror_to_native_event": true, "native_event_data": native})
	}
	loc := func(typ, value any) map[string]any {
		l := map[string]any{"type": typ}
		if value != nil {
			l["value"] = value
		}
		return map[string]any{"location": l}
	}
	for name, tc := range map[string]struct {
		native any
		want   string
	}{
		"missing data":          {nil, "native_event_data is required"},
		"not an object":         {"x", "must be an sdict"},
		"empty object":          {map[string]any{}, "location is required"},
		"unknown field":         {map[string]any{"location": map[string]any{"type": "event_link"}, "extra": 1}, "unsupported native_event_data field"},
		"location not object":   {map[string]any{"location": "voice"}, "location must be an sdict"},
		"location without type": {map[string]any{"location": map[string]any{}}, "location.type is required"},
		"location unknown key":  {map[string]any{"location": map[string]any{"type": "event_link", "id": 1}}, "unsupported native_event_data.location field"},
		"type not a string":     {loc(5, nil), "location.type is required"},
		"unsupported type":      {loc("podcast", nil), "is not supported"},
		"voice without value":   {loc("voice_channel", nil), "channel ID) is required for voice_channel"},
		"stage without value":   {loc("stage_channel", nil), "required for stage_channel"},
		"voice invalid value":   {loc("voice_channel", "general"), "must be a Discord ID"},
		"elsewhere no value":    {loc("elsewhere", nil), "required for elsewhere"},
		"elsewhere blank":       {loc("elsewhere", "  "), "required for elsewhere"},
		"link value type":       {loc("event_link", 5), "must be a string"},
		"description too long":  {map[string]any{"location": map[string]any{"type": "event_link"}, "custom_description": strings.Repeat("d", 1001)}, "custom_description cannot exceed 1000"},
		"image not a url":       {map[string]any{"location": map[string]any{"type": "event_link"}, "image_url": "banner.png"}, "absolute http(s) URL"},
		"image bad scheme":      {map[string]any{"location": map[string]any{"type": "event_link"}, "image_url": "javascript:alert(1)"}, "absolute http(s) URL"},
	} {
		t.Run(name, func(t *testing.T) {
			expectEncodeError(t, mirror(tc.native), tc.want)
		})
	}
	t.Run("mirror must be boolean", func(t *testing.T) {
		expectEncodeError(t, baseEvent(map[string]any{"mirror_to_native_event": "yes"}), "must be a boolean")
	})
	for _, valid := range []map[string]any{
		loc("event_link", nil), loc("event_link", "https://example.com"), loc("voice_channel", "333333333333333333"),
		loc("stage_channel", "333333333333333333"), loc("elsewhere", "Community centre"),
	} {
		mustEncode(t, mirror(valid))
	}
}

// ---------------------------------------------------------------------------
// Server templates
// ---------------------------------------------------------------------------

func TestTemplateDefaultsAndOverrides(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SESH_TEMPLATES_DIR", root)
	writeTemplate(t, root, testGuildID, "weekly", `{
		"name":"Template Name","channel_id":"111111111111111111","duration":7200,
		"native_event_data":{"location":{"type":"event_link"},"custom_description":"Default"},
		"custom_notifications":[{"fire_before":3600,"message_title":"Template"},{"fire_before":60,"message_title":"Template 2"}],
		"mirror_to_native_event":true}`)

	decoded := mustEncode(t, map[string]any{
		"template":   "weekly",
		"name":       "Command Override",
		"start_time": testStart,
		"native_event_data": map[string]any{
			"custom_description": "Command description",
		},
		"custom_notifications": []any{map[string]any{"fire_before": 120, "message_title": "Command"}},
	})
	if decoded["name"] != "Command Override" {
		t.Fatalf("name = %#v", decoded["name"])
	}
	if decoded["channel_id"] != "111111111111111111" {
		t.Fatalf("template default channel_id was not used: %#v", decoded["channel_id"])
	}
	if got := number(t, decoded["duration"]); got != "7200000" {
		t.Fatalf("template duration (seconds) should be converted exactly once, got %s", got)
	}
	native := decoded["native_event_data"].(map[string]any)
	if native["custom_description"] != "Command description" {
		t.Fatalf("nested command override was not applied: %#v", native)
	}
	if native["location"].(map[string]any)["type"] != "event_link" {
		t.Fatalf("nested template default was not retained: %#v", native)
	}
	reminders := decoded["server_reminders"].([]any)
	if len(reminders) != 1 || reminders[0].(map[string]any)["message_title"] != "Command" {
		t.Fatalf("slices must be replaced, not merged: %#v", reminders)
	}
}

func TestCommandCanTurnOffMirroringThatATemplateEnables(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SESH_TEMPLATES_DIR", root)
	writeTemplate(t, root, testGuildID, "mirrored", `{"name":"N","channel_id":"111111111111111111","mirror_to_native_event":true,"native_event_data":{"location":{"type":"event_link"}}}`)
	decoded := mustEncode(t, map[string]any{"template": "mirrored", "start_time": testStart, "mirror_to_native_event": false})
	if _, exists := decoded["native_event_data"]; exists {
		t.Fatal("native_event_data must be dropped when the command sets mirror_to_native_event to false")
	}
}

func TestTemplatesAreIsolatedByGuild(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SESH_TEMPLATES_DIR", root)
	const guildA, guildB int64 = 111111111111111111, 222222222222222222
	writeTemplate(t, root, guildA, "secret", `{"name":"Guild A only","channel_id":"111111111111111111"}`)
	writeTemplate(t, root, guildB, "other", `{"name":"Guild B","channel_id":"222222222222222222"}`)

	if body, _, err := encodeSeshCreateEventRequest(guildA, map[string]any{"template": "secret", "start_time": testStart}); err != nil || !strings.Contains(string(body), "Guild A only") {
		t.Fatalf("guild A could not use its own template: %v", err)
	}
	_, _, err := encodeSeshCreateEventRequest(guildB, map[string]any{"template": "secret", "start_time": testStart})
	if err == nil || !strings.Contains(err.Error(), "was not found for this server") {
		t.Fatalf("guild B must not see guild A's template, got %v", err)
	}
	if strings.Contains(err.Error(), root) {
		t.Fatalf("the error must not reveal the server's file path: %v", err)
	}
}

func TestEachTemplateIsItsOwnFileNamedWithTheGuildID(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SESH_TEMPLATES_DIR", root)
	writeTemplate(t, root, testGuildID, "weeklyGameNight", `{"name":"Weekly","channel_id":"111111111111111111"}`)
	writeTemplate(t, root, testGuildID, "movieNight", `{"name":"Movie","channel_id":"111111111111111111"}`)

	for _, file := range []string{fmt.Sprintf("%d_weeklyGameNight.json", testGuildID), fmt.Sprintf("%d_movieNight.json", testGuildID)} {
		if _, err := os.Stat(filepath.Join(root, file)); err != nil {
			t.Fatalf("expected a flat template file %s: %v", file, err)
		}
	}
	if got := mustEncode(t, map[string]any{"template": "weeklyGameNight", "start_time": testStart})["name"]; got != "Weekly" {
		t.Fatalf("name = %v", got)
	}
	if got := mustEncode(t, map[string]any{"template": "movieNight", "start_time": testStart})["name"]; got != "Movie" {
		t.Fatalf("name = %v", got)
	}
}

func TestTemplateNamesRejectTraversalAndUnsafeNames(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SESH_TEMPLATES_DIR", root)
	// A file next to the template files that a traversal name such as ../escape
	// would try to reach.
	if err := os.WriteFile(filepath.Join(root, "escape.json"), []byte(`{"name":"escaped"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"../escape", "..", ".", "a/b", `a\b`, "/etc/passwd", "../../etc/passwd", ".hidden", "name.json", "with space",
		"", "  ", "nul\x00byte", strings.Repeat("a", 65), "..%2fescape", "ünïcode", "-leading",
		// Not camelCase: underscores, hyphens and a leading capital or digit.
		"weekly_game_night", "movie-night", "Weekly", "1weekly",
	} {
		_, err := loadSeshEventTemplate(testGuildID, name)
		if err == nil || !strings.Contains(err.Error(), "invalid Sesh template name") {
			t.Errorf("template name %q should be rejected as invalid, got %v", name, err)
		}
	}
	for _, name := range []string{"a", "weeklyGameNight", "movieNight", "a1B2", strings.Repeat("a", 64)} {
		if !seshTemplateNameRE.MatchString(name) {
			t.Errorf("template name %q should be valid", name)
		}
	}
	if _, err := loadSeshEventTemplate(0, "weekly"); err == nil {
		t.Error("a zero guild ID must be rejected")
	}
}

func TestMissingTemplateAndMissingTemplateDirectoryErrors(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SESH_TEMPLATES_DIR", root)
	_, err := loadSeshEventTemplate(testGuildID, "nope")
	if err == nil || !strings.Contains(err.Error(), `"nope" was not found for this server`) {
		t.Fatalf("unexpected missing-template error: %v", err)
	}

	t.Setenv("SESH_TEMPLATES_DIR", filepath.Join(root, "does-not-exist"))
	_, err = loadSeshEventTemplate(testGuildID, "nope")
	if err == nil || !strings.Contains(err.Error(), "not available on this bot host") {
		t.Fatalf("a missing templates directory should be reported as a host problem: %v", err)
	}
	if strings.Contains(err.Error(), "does-not-exist") {
		t.Fatalf("the error must not reveal the server's file path: %v", err)
	}
}

func TestBrokenTemplateFiles(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SESH_TEMPLATES_DIR", root)
	writeTemplate(t, root, testGuildID, "badjson", `{"name": `)
	writeTemplate(t, root, testGuildID, "array", `[1,2]`)
	writeTemplate(t, root, testGuildID, "null", `null`)
	writeTemplate(t, root, testGuildID, "trailing", `{"name":"x"} {"name":"y"}`)
	writeTemplate(t, root, testGuildID, "huge", `{"description":"`+strings.Repeat("a", maxSeshTemplateSize)+`"}`)
	writeTemplate(t, root, testGuildID, "unknownfield", `{"name":"x","channel_id":"1","bogus":true}`)

	for _, name := range []string{"badjson", "array", "null", "trailing"} {
		if _, err := loadSeshEventTemplate(testGuildID, name); err == nil || !strings.Contains(err.Error(), "must contain a JSON object") {
			t.Errorf("template %q: expected a JSON object error, got %v", name, err)
		}
	}
	if _, err := loadSeshEventTemplate(testGuildID, "huge"); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("oversized template: got %v", err)
	}
	expectEncodeError(t, map[string]any{"template": "unknownfield", "start_time": testStart}, "unsupported Sesh create-event field")
}

func TestTemplateDirectoryResolution(t *testing.T) {
	t.Run("environment variable wins", func(t *testing.T) {
		t.Setenv("SESH_TEMPLATES_DIR", "/custom/templates")
		if got := seshTemplatesRoot(); got != "/custom/templates" {
			t.Fatalf("root = %q", got)
		}
	})
	t.Run("default is found relative to the working directory", func(t *testing.T) {
		t.Setenv("SESH_TEMPLATES_DIR", "")
		work := t.TempDir()
		root := filepath.Join(work, seshDefaultTemplatesDirectory)
		writeTemplate(t, root, testGuildID, "weekly", `{"name":"From default dir","channel_id":"111111111111111111"}`)
		t.Chdir(work)
		body, _, err := encodeSeshCreateEventRequest(testGuildID, map[string]any{"template": "weekly", "start_time": testStart})
		if err != nil || !strings.Contains(string(body), "From default dir") {
			t.Fatalf("default templates directory was not used: %v", err)
		}
	})
}

func TestTemplatesAreReadAtCallTime(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SESH_TEMPLATES_DIR", root)
	writeTemplate(t, root, testGuildID, "live", `{"name":"v1","channel_id":"111111111111111111"}`)
	if got := mustEncode(t, map[string]any{"template": "live", "start_time": testStart})["name"]; got != "v1" {
		t.Fatalf("name = %v", got)
	}
	writeTemplate(t, root, testGuildID, "live", `{"name":"v2","channel_id":"111111111111111111"}`)
	if got := mustEncode(t, map[string]any{"template": "live", "start_time": testStart})["name"]; got != "v2" {
		t.Fatalf("edited template was not picked up without a restart: %v", got)
	}
}

func TestShippedExampleTemplateProducesAValidRequest(t *testing.T) {
	example, err := os.ReadFile(filepath.Join("templates", "SERVER_ID_HERE_weeklyGameNight.json"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	t.Setenv("SESH_TEMPLATES_DIR", root)
	writeTemplate(t, root, testGuildID, "weeklyGameNight", string(example))

	decoded := mustEncode(t, map[string]any{"template": "weeklyGameNight", "start_time": testStart})
	if got := number(t, decoded["duration"]); got != "7200000" {
		t.Errorf("duration = %s", got)
	}
	if got := number(t, decoded["rsvp_lock_before_ms"]); got != "3600000" {
		t.Errorf("rsvp_lock_before_ms = %s", got)
	}
	reminder := decoded["server_reminders"].([]any)[0].(map[string]any)
	if got := number(t, reminder["fire_before_ms"]); got != "3600000" {
		t.Errorf("fire_before_ms = %s", got)
	}
	if reminder["message_title"] != "$EventName starts in one hour" {
		t.Errorf("literal placeholder in the JSON template was altered: %v", reminder["message_title"])
	}
	if _, ok := decoded["native_event_data"].(map[string]any); !ok {
		t.Error("the example template should mirror to a native event")
	}
}

// ---------------------------------------------------------------------------
// Tokens
// ---------------------------------------------------------------------------

func TestTokenSelection(t *testing.T) {
	guildEnv := fmt.Sprintf("SESH_API_TOKEN_%d", testGuildID)
	good := testToken(testGuildID)

	t.Run("guild-specific token", func(t *testing.T) {
		t.Setenv(guildEnv, good)
		t.Setenv("SESH_API_TOKEN", "")
		if got, err := seshTokenForGuild(testGuildID); err != nil || got != good {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("fallback token for the matching guild", func(t *testing.T) {
		t.Setenv(guildEnv, "")
		t.Setenv("SESH_API_TOKEN", "  "+good+"\n")
		if got, err := seshTokenForGuild(testGuildID); err != nil || got != good {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("guild-specific token wins over the fallback", func(t *testing.T) {
		t.Setenv(guildEnv, good)
		t.Setenv("SESH_API_TOKEN", testToken(999))
		if got, err := seshTokenForGuild(testGuildID); err != nil || got != good {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	for name, tc := range map[string]struct{ guildToken, fallback string }{
		"missing":                       {"", ""},
		"fallback for another guild":    {"", testToken(999)},
		"guild token for another guild": {testToken(999), good}, // must not fall back to a valid fallback
		"prefix only":                   {fmt.Sprintf("sesh_g%d_", testGuildID), ""},
		"similar prefix (extra digits)": {fmt.Sprintf("sesh_g%d9_secret", testGuildID), ""},
		"not a sesh token":              {"hunter2", ""},
		"whitespace inside":             {fmt.Sprintf("sesh_g%d_se cret", testGuildID), ""},
		"control character inside":      {fmt.Sprintf("sesh_g%d_se\r\nX: y", testGuildID), ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(guildEnv, tc.guildToken)
			t.Setenv("SESH_API_TOKEN", tc.fallback)
			token, err := seshTokenForGuild(testGuildID)
			if !errors.Is(err, errSeshNotConfigured) || token != "" {
				t.Fatalf("expected errSeshNotConfigured and no token, got %q, %v", token, err)
			}
			for _, secret := range []string{tc.guildToken, tc.fallback, "SESH_API_TOKEN"} {
				if secret != "" && strings.Contains(err.Error(), strings.TrimSpace(secret)) {
					t.Fatalf("the error leaks %q: %v", secret, err)
				}
			}
		})
	}
}

func TestMissingTokenMakesNoHTTPRequest(t *testing.T) {
	srv := useSeshServer(t, nil)
	t.Setenv(fmt.Sprintf("SESH_API_TOKEN_%d", testGuildID), "")

	if _, err := createSeshEvent(context.Background(), testGuildID, baseEvent(nil)); !errors.Is(err, errSeshNotConfigured) {
		t.Fatalf("create: %v", err)
	}
	if _, err := deleteSeshEvent(context.Background(), testGuildID, testMessageID); !errors.Is(err, errSeshNotConfigured) {
		t.Fatalf("delete: %v", err)
	}
	if srv.callCount() != 0 {
		t.Fatalf("no request should be sent without a token, got %d", srv.callCount())
	}
}

// ---------------------------------------------------------------------------
// HTTP behaviour: create
// ---------------------------------------------------------------------------

func TestCreateEventSendsTheDocumentedRequestAndReturnsAnSDict(t *testing.T) {
	srv := useSeshServer(t, nil)
	result, err := createSeshEvent(context.Background(), testGuildID, baseEvent(map[string]any{"duration": 5400}))
	if err != nil {
		t.Fatal(err)
	}

	call := srv.lastCall(t)
	if call.method != http.MethodPost || call.path != "/api/v1/events" {
		t.Fatalf("unexpected request %s %s", call.method, call.path)
	}
	if got := call.header.Get("Authorization"); got != "Bearer "+testToken(testGuildID) {
		t.Fatalf("Authorization = %q", got)
	}
	if call.header.Get("Content-Type") != "application/json" || call.header.Get("Accept") != "application/json" {
		t.Fatalf("unexpected headers: %v", call.header)
	}
	if got := number(t, decodeBody(t, call.body)["duration"]); got != "5400000" {
		t.Fatalf("duration on the wire = %s", got)
	}

	if result["id"] != testMessageID || result["name"] != "Game Night" {
		t.Fatalf("unexpected result %#v", result)
	}
	if result["rsvp_count"] != int64(3) {
		t.Fatalf("numbers should be int64 in templates, got %T", result["rsvp_count"])
	}
	if nested, ok := result["nested"].(templates.SDict); !ok || nested["ok"] != true {
		t.Fatalf("nested objects should be sdicts, got %#v", result["nested"])
	}
	if list, ok := result["list"].(templates.Slice); !ok || list[0] != int64(1) {
		t.Fatalf("arrays should be cslices, got %#v", result["list"])
	}
}

func TestCreateEventAPIErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		headers map[string]string
		body    string
		want    string
	}{
		"validation":                 {400, nil, `{"error":{"code":"VALIDATION_ERROR","message":"Invalid request body"}}`, "Sesh API error VALIDATION_ERROR: Invalid request body"},
		"unauthorized":               {401, nil, `{"error":{"code":"UNAUTHORIZED","message":"Invalid API key"}}`, "Sesh API error UNAUTHORIZED: Invalid API key"},
		"premium":                    {403, nil, `{"error":{"code":"FORBIDDEN","message":"Premium required"}}`, "Sesh API error FORBIDDEN: Premium required"},
		"channel":                    {404, nil, `{"error":{"code":"NOT_FOUND","message":"Channel not found"}}`, "Channel not found"},
		"message only":               {400, nil, `{"error":{"message":"Nope"}}`, "Sesh API error: Nope"},
		"server error":               {500, nil, `{"error":{"code":"INTERNAL","message":"boom"}}`, "Sesh API error INTERNAL: boom"},
		"html error page":            {502, nil, `<html>Bad gateway</html>`, "Sesh API returned HTTP 502"},
		"empty body":                 {503, nil, ``, "Sesh API returned HTTP 503"},
		"rate limited, Retry-After":  {429, map[string]string{"Retry-After": "12"}, `{"error":{"code":"RATE_LIMITED","message":"slow down"}}`, "try again in 12 seconds"},
		"rate limited, reset header": {429, map[string]string{"X-RateLimit-Reset": "7.2"}, ``, "try again in 8 seconds"},
		"rate limited, no headers":   {429, nil, ``, "try again shortly"},
		"redirect is not followed":   {302, map[string]string{"Location": "https://example.invalid/"}, ``, "Sesh API returned HTTP 302"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := useSeshServer(t, func(w http.ResponseWriter, r *http.Request) {
				for key, value := range tc.headers {
					w.Header().Set(key, value)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			_, err := createSeshEvent(context.Background(), testGuildID, baseEvent(nil))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
			if strings.Contains(err.Error(), testToken(testGuildID)) {
				t.Fatalf("the error leaks the API token: %v", err)
			}
			if srv.callCount() != 1 {
				t.Fatalf("a failed create must not be retried automatically; got %d requests", srv.callCount())
			}
		})
	}
}

func TestLongAPIErrorMessagesAreTruncated(t *testing.T) {
	useSeshServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":{"code":"X","message":"` + strings.Repeat("a", 5000) + `"}}`))
	})
	_, err := createSeshEvent(context.Background(), testGuildID, baseEvent(nil))
	if err == nil || len(err.Error()) > 400 {
		t.Fatalf("expected a truncated error, got %d bytes", len(fmt.Sprint(err)))
	}
}

func TestCreateEventBadSuccessResponses(t *testing.T) {
	for name, body := range map[string]string{
		"no data":       `{"data":null}`,
		"missing data":  `{}`,
		"not json":      `created`,
		"data is array": `{"data":[1]}`,
	} {
		t.Run(name, func(t *testing.T) {
			useSeshServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(body))
			})
			_, err := createSeshEvent(context.Background(), testGuildID, baseEvent(nil))
			if err == nil || !strings.Contains(err.Error(), "may still have been created") {
				t.Fatalf("expected a warning that the event may exist, got %v", err)
			}
		})
	}
}

func TestCreateEventTimeoutWarnsAboutPossibleDuplicates(t *testing.T) {
	srv := useSeshServer(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		createdResponse(w, r)
	})
	seshRequestTimeout = 50 * time.Millisecond
	started := time.Now()
	_, err := createSeshEvent(context.Background(), testGuildID, baseEvent(nil))
	if err == nil || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "may still have been created") {
		t.Fatalf("unexpected timeout error: %v", err)
	}
	if time.Since(started) > 300*time.Millisecond {
		t.Fatalf("the request did not honour the timeout (took %s)", time.Since(started))
	}
	if srv.callCount() != 1 {
		t.Fatalf("timeouts must not be retried, got %d requests", srv.callCount())
	}
}

func TestCreateEventHonoursContextCancellation(t *testing.T) {
	useSeshServer(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		createdResponse(w, r)
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := createSeshEvent(ctx, testGuildID, baseEvent(nil)); err == nil {
		t.Fatal("expected an error for a cancelled context")
	}
}

func TestOversizedResponsesAreRejected(t *testing.T) {
	useSeshServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"data":{"id":"1","pad":"` + strings.Repeat("a", maxSeshResponseSize) + `"}}`))
	})
	if _, err := createSeshEvent(context.Background(), testGuildID, baseEvent(nil)); err == nil || !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("expected a response-size error, got %v", err)
	}
}

func TestRedirectsNeverForwardTheToken(t *testing.T) {
	var leaked bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			leaked = true
		}
	}))
	defer other.Close()
	srv := useSeshServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	})
	_, err := createSeshEvent(context.Background(), testGuildID, baseEvent(nil))
	if err == nil {
		t.Fatal("expected an error for a redirect")
	}
	if leaked || srv.callCount() != 1 {
		t.Fatalf("redirect was followed (leaked=%v, calls=%d)", leaked, srv.callCount())
	}
}

func TestNetworkErrorsDoNotLeakTheTokenOrURL(t *testing.T) {
	srv := useSeshServer(t, nil)
	srv.Close() // connection refused
	_, err := createSeshEvent(context.Background(), testGuildID, baseEvent(nil))
	if err == nil || !strings.Contains(err.Error(), "may still have been created") {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(err.Error(), testToken(testGuildID)) || strings.Contains(err.Error(), srv.URL) {
		t.Fatalf("network error leaks details: %v", err)
	}
}

// ---------------------------------------------------------------------------
// HTTP behaviour: delete
// ---------------------------------------------------------------------------

func TestDeleteEvent(t *testing.T) {
	srv := useSeshServer(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	ok, err := deleteSeshEvent(context.Background(), testGuildID, testMessageID)
	if err != nil || !ok {
		t.Fatalf("delete = %v, %v", ok, err)
	}
	call := srv.lastCall(t)
	if call.method != http.MethodDelete || call.path != "/api/v1/events/"+testMessageID {
		t.Fatalf("unexpected request %s %s", call.method, call.path)
	}
	if call.header.Get("Authorization") != "Bearer "+testToken(testGuildID) {
		t.Fatalf("Authorization = %q", call.header.Get("Authorization"))
	}
	if len(call.body) != 0 || call.header.Get("Content-Type") != "" {
		t.Fatal("a DELETE must not send a body or Content-Type")
	}
}

func TestDeleteEventFromLinkUsesOnlyTheMessageID(t *testing.T) {
	srv := useSeshServer(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	link := fmt.Sprintf("https://discord.com/channels/%d/%s/%s", testGuildID, testChannelID, testMessageID)
	if ok, err := deleteSeshEvent(context.Background(), testGuildID, link); err != nil || !ok {
		t.Fatalf("delete = %v, %v", ok, err)
	}
	if got := srv.lastCall(t).path; got != "/api/v1/events/"+testMessageID {
		t.Fatalf("path = %q", got)
	}
}

func TestDeleteEventRejectsOtherGuildsLinksWithoutAnyRequest(t *testing.T) {
	srv := useSeshServer(t, nil)
	_, err := deleteSeshEvent(context.Background(), testGuildID, "https://discord.com/channels/999/456/789")
	if err == nil || !strings.Contains(err.Error(), "belongs to guild 999") {
		t.Fatalf("expected cross-guild rejection, got %v", err)
	}
	if srv.callCount() != 0 {
		t.Fatal("no request may be sent for another guild's link")
	}
}

func TestDeleteEventAPIErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"not found": {404, `{"error":{"code":"NOT_FOUND","message":"Event not found"}}`, "Sesh API error NOT_FOUND: Event not found"},
		"forbidden": {403, `{"error":{"code":"FORBIDDEN","message":"Insufficient permissions"}}`, "Insufficient permissions"},
		"rate":      {429, ``, "try again shortly"},
		"plain 500": {500, `oops`, "Sesh API returned HTTP 500"},
	} {
		t.Run(name, func(t *testing.T) {
			useSeshServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			ok, err := deleteSeshEvent(context.Background(), testGuildID, testMessageID)
			if ok || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected false and an error containing %q, got %v, %v", tc.want, ok, err)
			}
		})
	}
}

func TestParseSeshEventMessageID(t *testing.T) {
	guildLink := func(host string) string {
		return fmt.Sprintf("https://%s/channels/%d/%s/%s", host, testGuildID, testChannelID, testMessageID)
	}
	valid := map[string]any{
		"raw string":          testMessageID,
		"padded":              "  " + testMessageID + "\n",
		"int64":               int64(323456789012345678),
		"uint64":              uint64(323456789012345678),
		"json number":         json.Number(testMessageID),
		"standard link":       guildLink("discord.com"),
		"www link":            guildLink("www.discord.com"),
		"discordapp link":     guildLink("discordapp.com"),
		"canary link":         guildLink("canary.discord.com"),
		"ptb link":            guildLink("ptb.discord.com"),
		"wrapped in brackets": "<" + guildLink("discord.com") + ">",
		"no scheme":           strings.TrimPrefix(guildLink("discord.com"), "https://"),
		"query and fragment":  guildLink("discord.com") + "?x=1#frag",
		"trailing slash":      guildLink("discord.com") + "/",
		"http scheme":         strings.Replace(guildLink("discord.com"), "https", "http", 1),
	}
	for name, input := range valid {
		t.Run("valid "+name, func(t *testing.T) {
			id, err := parseSeshEventMessageID(input, testGuildID)
			if err != nil || id != testMessageID {
				t.Fatalf("got %q, %v", id, err)
			}
		})
	}

	invalid := map[string]struct {
		input any
		want  string
	}{
		"empty":                  {"", "cannot be empty"},
		"blank":                  {"   ", "cannot be empty"},
		"letters":                {"abc123", "not a valid Discord message ID"},
		"negative number":        {int64(-5), "not a valid Discord message ID"},
		"too long":               {strings.Repeat("1", 21), "not a valid Discord message ID"},
		"bool":                   {true, "expects a Discord message ID"},
		"float":                  {1.5, "expects a Discord message ID"},
		"nil":                    {nil, "expects a Discord message ID"},
		"other guild":            {"https://discord.com/channels/999/456/789", "belongs to guild 999"},
		"direct message link":    {"https://discord.com/channels/@me/456/789", "belongs to guild @me"},
		"wrong host":             {fmt.Sprintf("https://example.com/channels/%d/1/2", testGuildID), "only accepts Discord message links"},
		"lookalike host":         {fmt.Sprintf("https://discord.com.evil.example/channels/%d/1/2", testGuildID), "only accepts Discord message links"},
		"host in path":           {fmt.Sprintf("https://evil.example/discord.com/channels/%d/1/2", testGuildID), "only accepts Discord message links"},
		"userinfo trick":         {fmt.Sprintf("https://discord.com@evil.example/channels/%d/1/2", testGuildID), "only accepts Discord message links"},
		"missing message":        {fmt.Sprintf("https://discord.com/channels/%d/456", testGuildID), "must have the form"},
		"extra segment":          {fmt.Sprintf("https://discord.com/channels/%d/456/789/extra", testGuildID), "must have the form"},
		"wrong first segment":    {fmt.Sprintf("https://discord.com/guilds/%d/456/789", testGuildID), "must have the form"},
		"non numeric message":    {fmt.Sprintf("https://discord.com/channels/%d/456/abc", testGuildID), "not a valid Discord message ID"},
		"path traversal in link": {fmt.Sprintf("https://discord.com/channels/%d/456/..%%2f..%%2fevents", testGuildID), "must have the form"},
		"garbage URL":            {"https://%zz", "invalid Discord message link"},
	}
	for name, tc := range invalid {
		t.Run("invalid "+name, func(t *testing.T) {
			id, err := parseSeshEventMessageID(tc.input, testGuildID)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %q, %v", tc.want, id, err)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Call budgets
// ---------------------------------------------------------------------------

func TestRateLimiter(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	limiter := newSeshRateLimiter(3, time.Minute)
	limiter.now = func() time.Time { return now }
	const other int64 = 42

	for i := 0; i < 3; i++ {
		if _, ok := limiter.take(testGuildID); !ok {
			t.Fatalf("request %d should be allowed", i+1)
		}
		now = now.Add(10 * time.Second)
	}
	wait, ok := limiter.take(testGuildID)
	if ok {
		t.Fatal("the fourth request inside the window must be refused")
	}
	if wait != 30*time.Second { // the first hit was 30s ago and frees up after 60s
		t.Fatalf("wait = %s, want 30s", wait)
	}
	if _, ok := limiter.take(other); !ok {
		t.Fatal("another guild must have its own budget")
	}

	now = now.Add(30*time.Second + time.Millisecond)
	if _, ok := limiter.take(testGuildID); !ok {
		t.Fatal("a slot should free up once the oldest request leaves the window")
	}

	now = now.Add(5 * time.Minute)
	limiter.take(other) // triggers the sweep of quiet guilds
	limiter.mu.Lock()
	size := len(limiter.hits)
	limiter.mu.Unlock()
	if size != 1 {
		t.Fatalf("quiet guilds should be swept from memory, %d entries remain", size)
	}
}

func TestRateLimiterIsSafeUnderConcurrency(t *testing.T) {
	limiter := newSeshRateLimiter(seshMaxRequestsPerMinute, time.Minute)
	var allowed, refused int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 300; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, ok := limiter.take(testGuildID)
			mu.Lock()
			defer mu.Unlock()
			if ok {
				allowed++
			} else {
				refused++
			}
		}()
	}
	wg.Wait()
	if allowed != seshMaxRequestsPerMinute || refused != 300-seshMaxRequestsPerMinute {
		t.Fatalf("allowed=%d refused=%d, want %d allowed", allowed, refused, seshMaxRequestsPerMinute)
	}
}

func TestTheGuildBudgetIs50PerMinute(t *testing.T) {
	if seshMaxRequestsPerMinute != 50 || seshRateLimitWindow != time.Minute {
		t.Fatalf("budget is %d per %s, want 50 per minute", seshMaxRequestsPerMinute, seshRateLimitWindow)
	}
}

func TestGuildBudgetBlocksRequestsBeforeTheyReachSesh(t *testing.T) {
	srv := useSeshServer(t, nil)
	seshLimiter = newSeshRateLimiter(2, time.Minute)

	for i := 0; i < 2; i++ {
		if _, err := createSeshEvent(context.Background(), testGuildID, baseEvent(nil)); err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
	}
	_, err := createSeshEvent(context.Background(), testGuildID, baseEvent(nil))
	if err == nil || !strings.Contains(err.Error(), "request limit reached") || !strings.Contains(err.Error(), "try again in") {
		t.Fatalf("expected a budget error, got %v", err)
	}
	if _, err := deleteSeshEvent(context.Background(), testGuildID, testMessageID); err == nil || !strings.Contains(err.Error(), "request limit reached") {
		t.Fatalf("deletes share the budget, got %v", err)
	}
	if srv.callCount() != 2 {
		t.Fatalf("only 2 requests should have reached Sesh, got %d", srv.callCount())
	}
}

func TestInvalidRequestsDoNotConsumeBudget(t *testing.T) {
	srv := useSeshServer(t, nil)
	seshLimiter = newSeshRateLimiter(1, time.Minute)
	for i := 0; i < 5; i++ {
		_, _ = createSeshEvent(context.Background(), testGuildID, map[string]any{"name": "missing fields"})
		_, _ = deleteSeshEvent(context.Background(), testGuildID, "not-an-id")
	}
	if _, err := createSeshEvent(context.Background(), testGuildID, baseEvent(nil)); err != nil {
		t.Fatalf("validation failures must not use up the budget: %v", err)
	}
	if srv.callCount() != 1 {
		t.Fatalf("calls = %d", srv.callCount())
	}
}

func TestPerExecutionAPICallBudget(t *testing.T) {
	srv := useSeshServer(t, func(w http.ResponseWriter, r *http.Request) { createdResponse(w, r) })
	ctx := newTestContext(testGuildID)
	ctx.Counters["api_call"] = 100 // the generic budget is already used up

	_, err := execTemplate(t, ctx, `{{ createSeshEvent (sdict "name" "x" "start_time" "`+testStart+`" "channel_id" "`+testChannelID+`") }}`, nil)
	if err == nil || !strings.Contains(err.Error(), templates.ErrTooManyAPICalls.Error()) {
		t.Fatalf("expected ErrTooManyAPICalls, got %v", err)
	}
	_, err = execTemplate(t, ctx, `{{ deleteSeshEvent "`+testMessageID+`" }}`, nil)
	if err == nil || !strings.Contains(err.Error(), templates.ErrTooManyAPICalls.Error()) {
		t.Fatalf("deleteSeshEvent: expected ErrTooManyAPICalls, got %v", err)
	}
	if srv.callCount() != 0 {
		t.Fatalf("no request may be sent once the budget is exhausted, got %d", srv.callCount())
	}
}

// ---------------------------------------------------------------------------
// Registration and end-to-end template execution
// ---------------------------------------------------------------------------

func TestPluginInfo(t *testing.T) {
	info := (&Plugin{}).PluginInfo()
	if info == nil || info.Name == "" || info.SysName != "custom_sesh_functions" || info.Category == nil {
		t.Fatalf("unexpected plugin info: %#v", info)
	}
}

func TestFunctionsAreRegisteredWithTheExpectedSignatures(t *testing.T) {
	ctx := newTestContext(testGuildID)
	if _, ok := ctx.ContextFuncs["createSeshEvent"].(func(any) (templates.SDict, error)); !ok {
		t.Errorf("createSeshEvent has type %T", ctx.ContextFuncs["createSeshEvent"])
	}
	if _, ok := ctx.ContextFuncs["deleteSeshEvent"].(func(any) (bool, error)); !ok {
		t.Errorf("deleteSeshEvent has type %T", ctx.ContextFuncs["deleteSeshEvent"])
	}
	if _, ok := ctx.ContextFuncs["seshPlaceholder"].(func(string) (string, error)); !ok {
		t.Errorf("seshPlaceholder has type %T", ctx.ContextFuncs["seshPlaceholder"])
	}
}

func TestFunctionsRequireAGuildContext(t *testing.T) {
	ctx := &templates.Context{ContextFuncs: map[string]any{}, Counters: map[string]int{}}
	registerSeshTemplateFuncs(ctx)
	if _, err := ctx.ContextFuncs["createSeshEvent"].(func(any) (templates.SDict, error))(baseEvent(nil)); err == nil {
		t.Error("createSeshEvent must fail without a guild")
	}
	if _, err := ctx.ContextFuncs["deleteSeshEvent"].(func(any) (bool, error))(testMessageID); err == nil {
		t.Error("deleteSeshEvent must fail without a guild")
	}
}

func TestEndToEndTemplateCreateThenDelete(t *testing.T) {
	srv := useSeshServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		createdResponse(w, r)
	})
	ctx := newTestContext(testGuildID)
	data := map[string]any{
		"Channel": map[string]any{"ID": int64(223456789012345678)}, // int64, exactly as in a real custom command
		"Start":   time.Date(2027, 1, 2, 3, 4, 0, 0, time.UTC),
	}

	out, err := execTemplate(t, ctx, `{{ $e := createSeshEvent (sdict
		"name" "Game Night"
		"start_time" .Start
		"channel_id" .Channel.ID
		"duration" (toDuration "2h")
		"rsvp_lock_before" 3600
		"custom_notifications" (cslice (sdict "fire_before" 900 "message_title" (print seshEventName " soon") "role_mention_ids" (cslice 111111111111111111)))
	) }}{{ $e.id }}|{{ deleteSeshEvent $e.id }}`, data)
	if err != nil {
		t.Fatalf("template failed: %v", err)
	}
	if out != testMessageID+"|true" {
		t.Fatalf("output = %q", out)
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.calls) != 2 {
		t.Fatalf("expected exactly one create and one delete, got %d requests", len(srv.calls))
	}
	body := decodeBody(t, srv.calls[0].body)
	if body["channel_id"] != "223456789012345678" || body["start_time"] != "2027-01-02T03:04:00Z" {
		t.Fatalf("unexpected body: %v", body)
	}
	if got := number(t, body["duration"]); got != "7200000" {
		t.Fatalf("duration = %s", got)
	}
	reminder := body["server_reminders"].([]any)[0].(map[string]any)
	if reminder["message_title"] != "$EventName soon" || reminder["role_mention_ids"].([]any)[0] != "111111111111111111" || number(t, reminder["fire_before_ms"]) != "900000" {
		t.Fatalf("unexpected reminder: %v", reminder)
	}
	if srv.calls[1].method != http.MethodDelete || srv.calls[1].path != "/api/v1/events/"+testMessageID {
		t.Fatalf("unexpected delete request: %s %s", srv.calls[1].method, srv.calls[1].path)
	}
}

func TestEndToEndErrorsStopTheTemplate(t *testing.T) {
	useSeshServer(t, nil)
	ctx := newTestContext(testGuildID)
	_, err := execTemplate(t, ctx, `{{ createSeshEvent (sdict "name" "No channel" "start_time" "`+testStart+`") }}after`, nil)
	if err == nil || !strings.Contains(err.Error(), `missing required field "channel_id"`) {
		t.Fatalf("expected a missing-field error, got %v", err)
	}
}

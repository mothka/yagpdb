package sesh_functions

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/botlabs-gg/yagpdb/v2/common/templates"
)

func decodeBodyForTest(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		t.Fatalf("request body is not valid JSON: %v", err)
	}
	return decoded
}

func TestEncodeSeshCreateEventRequestConvertsDurationSeconds(t *testing.T) {
	payload := map[string]any{
		"name":       "Game Night",
		"start_time": "2026-12-01T21:00:00-05:00",
		"channel_id": "123456789012345678",
		"duration":   5400,
	}

	body, err := encodeSeshCreateEventRequest(123, payload)
	if err != nil {
		t.Fatalf("encodeSeshCreateEventRequest returned error: %v", err)
	}
	decoded := decodeBodyForTest(t, body)
	if got := decoded["duration"].(json.Number).String(); got != "5.4e+06" && got != "5400000" {
		t.Fatalf("duration should be 5,400,000 milliseconds, got %s", got)
	}
}

func TestEncodeSeshCreateEventRequestConvertsRSVPLockSeconds(t *testing.T) {
	payload := map[string]any{
		"name":             "Game Night",
		"start_time":       "2026-12-01T21:00:00-05:00",
		"channel_id":       "123456789012345678",
		"rsvp_lock_before": 3600,
	}

	body, err := encodeSeshCreateEventRequest(123, payload)
	if err != nil {
		t.Fatalf("encodeSeshCreateEventRequest returned error: %v", err)
	}
	decoded := decodeBodyForTest(t, body)
	if _, exists := decoded["rsvp_lock_before"]; exists {
		t.Fatal("command-facing rsvp_lock_before alias must not be sent to Sesh")
	}
	if got := decoded["rsvp_lock_before_ms"].(json.Number).String(); got != "3.6e+06" && got != "3600000" {
		t.Fatalf("rsvp_lock_before should be converted to 3,600,000 milliseconds, got %s", got)
	}
}

func TestEncodeSeshCreateEventRequestRejectsMillisecondRSVPLockInput(t *testing.T) {
	payload := map[string]any{
		"name":                "Game Night",
		"start_time":          "2026-12-01T21:00:00-05:00",
		"channel_id":          "123456789012345678",
		"rsvp_lock_before_ms": 3600000,
	}
	_, err := encodeSeshCreateEventRequest(123, payload)
	if err == nil || !strings.Contains(err.Error(), "use rsvp_lock_before in seconds") {
		t.Fatalf("expected seconds-only validation error, got %v", err)
	}
}

func TestFormatSeshPlaceholder(t *testing.T) {
	for input, expected := range map[string]string{
		"EventName":       "$EventName",
		"$EventName":      "$EventName",
		"DT_Time":         "$DT_Time",
		"EventRSVPCounts": "$EventRSVPCounts",
	} {
		got, err := formatSeshPlaceholder(input)
		if err != nil || got != expected {
			t.Errorf("formatSeshPlaceholder(%q) = %q, %v; want %q", input, got, err, expected)
		}
	}
	for _, input := range []string{"", "../EventName", "Event Name", "$EventName$"} {
		if _, err := formatSeshPlaceholder(input); err == nil {
			t.Errorf("formatSeshPlaceholder(%q) should reject invalid names", input)
		}
	}
}

func TestRegisterSeshTemplateFuncsExposesPlaceholders(t *testing.T) {
	ctx := &templates.Context{ContextFuncs: make(map[string]any)}
	registerSeshTemplateFuncs(ctx)

	eventNameFunc, ok := ctx.ContextFuncs["seshEventName"].(func() string)
	if !ok {
		t.Fatal("seshEventName was not registered as a zero-argument function")
	}
	if got := eventNameFunc(); got != "$EventName" {
		t.Fatalf("seshEventName returned %q; want $EventName", got)
	}

	genericFunc, ok := ctx.ContextFuncs["seshPlaceholder"].(func(string) (string, error))
	if !ok {
		t.Fatal("seshPlaceholder was not registered")
	}
	if got, err := genericFunc("DT_Time"); err != nil || got != "$DT_Time" {
		t.Fatalf("seshPlaceholder returned %q, %v; want $DT_Time", got, err)
	}
}

func TestNamedSeshPlaceholderTokens(t *testing.T) {
	if got := seshNamedPlaceholderTokens["seshEventName"]; got != "$EventName" {
		t.Fatalf("seshEventName emits %q; want $EventName", got)
	}
	if got := seshNamedPlaceholderTokens["seshEventRSVPCounts"]; got != "$EventRSVPCounts" {
		t.Fatalf("seshEventRSVPCounts emits %q; want $EventRSVPCounts", got)
	}
	if got := seshNamedPlaceholderTokens["seshDT_Time"]; got != "$DT_Time" {
		t.Fatalf("seshDT_Time emits %q; want $DT_Time", got)
	}
}

func TestEncodeSeshCreateEventRequestNormalizesCustomNotifications(t *testing.T) {
	payload := map[string]any{
		"name":       "Game Night",
		"start_time": "2026-12-01T21:00:00-05:00",
		"channel_id": "123456789012345678",
		"custom_notifications": []any{
			map[string]any{
				"fire_before":         3600,
				"message_title":       "Starts soon",
				"message_description": "Please join",
				"role_mention_ids":    []any{"222222222222222222"},
				"desired_channel_id":  "333333333333333333",
			},
		},
	}

	body, err := encodeSeshCreateEventRequest(123, payload)
	if err != nil {
		t.Fatalf("encodeSeshCreateEventRequest returned error: %v", err)
	}
	decoded := decodeBodyForTest(t, body)
	if _, ok := decoded["custom_notifications"]; ok {
		t.Fatal("custom_notifications alias must not be sent to Sesh")
	}
	reminders, ok := decoded["server_reminders"].([]any)
	if !ok || len(reminders) != 1 {
		t.Fatalf("expected one server_reminder, got %#v", decoded["server_reminders"])
	}
	reminder := reminders[0].(map[string]any)
	if got := reminder["fire_before_ms"].(json.Number).String(); got != "3.6e+06" && got != "3600000" {
		t.Fatalf("fire_before should be converted to 3,600,000 milliseconds, got %s", got)
	}
	if reminder["message_title"] != "Starts soon" || reminder["desired_channel_id"] != "333333333333333333" {
		t.Fatalf("notification fields were not retained: %#v", reminder)
	}
}

func TestEncodeSeshCreateEventRequestRequiresNotificationMessage(t *testing.T) {
	payload := map[string]any{
		"name":                 "Game Night",
		"start_time":           "2026-12-01T21:00:00-05:00",
		"channel_id":           "123456789012345678",
		"custom_notifications": []any{map[string]any{"fire_before": 60}},
	}
	_, err := encodeSeshCreateEventRequest(123, payload)
	if err == nil || !strings.Contains(err.Error(), "message_title or message_description") {
		t.Fatalf("expected notification message validation error, got %v", err)
	}
}

func TestEncodeSeshCreateEventRequestNativeEventSwitch(t *testing.T) {
	base := map[string]any{
		"name":       "Game Night",
		"start_time": "2026-12-01T21:00:00-05:00",
		"channel_id": "123456789012345678",
		"native_event_data": map[string]any{
			"location": map[string]any{"type": "event_link"},
		},
	}

	withoutMirror, err := encodeSeshCreateEventRequest(123, base)
	if err != nil {
		t.Fatalf("encode without mirror returned error: %v", err)
	}
	if _, exists := decodeBodyForTest(t, withoutMirror)["native_event_data"]; exists {
		t.Fatal("native_event_data must be omitted when mirror_to_native_event is false/omitted")
	}

	withMirror := map[string]any{
		"name":                   "Game Night",
		"start_time":             "2026-12-01T21:00:00-05:00",
		"channel_id":             "123456789012345678",
		"mirror_to_native_event": true,
		"native_event_data":      map[string]any{"location": map[string]any{"type": "event_link"}},
	}
	body, err := encodeSeshCreateEventRequest(123, withMirror)
	if err != nil {
		t.Fatalf("encode with mirror returned error: %v", err)
	}
	decoded := decodeBodyForTest(t, body)
	if _, exists := decoded["mirror_to_native_event"]; exists {
		t.Fatal("mirror_to_native_event command alias must not be sent to Sesh")
	}
	if _, exists := decoded["native_event_data"]; !exists {
		t.Fatal("native_event_data should be included when mirror_to_native_event is true")
	}
}

func TestEncodeSeshCreateEventRequestRequiresNativeDataWhenMirroring(t *testing.T) {
	payload := map[string]any{
		"name":                   "Game Night",
		"start_time":             "2026-12-01T21:00:00-05:00",
		"channel_id":             "123456789012345678",
		"mirror_to_native_event": true,
	}
	_, err := encodeSeshCreateEventRequest(123, payload)
	if err == nil || !strings.Contains(err.Error(), "native_event_data") {
		t.Fatalf("expected native_event_data requirement, got %v", err)
	}
}

func TestLoadSeshEventTemplateAndMergeOverrides(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SESH_TEMPLATES_DIR", root)
	guildDir := filepath.Join(root, "123")
	if err := os.MkdirAll(guildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	data := `{"name":"Template Name","start_time":"2026-12-01T21:00:00Z","channel_id":"111","native_event_data":{"location":{"type":"event_link"},"custom_description":"Default"}}`
	if err := os.WriteFile(filepath.Join(guildDir, "weekly.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	body, err := encodeSeshCreateEventRequest(123, map[string]any{
		"template":               "weekly",
		"name":                   "Command Override",
		"mirror_to_native_event": true,
		"native_event_data": map[string]any{
			"custom_description": "Command description",
		},
	})
	if err != nil {
		t.Fatalf("encode with template returned error: %v", err)
	}
	decoded := decodeBodyForTest(t, body)
	if decoded["name"] != "Command Override" {
		t.Fatalf("command override was not applied: %#v", decoded["name"])
	}
	native := decoded["native_event_data"].(map[string]any)
	if native["custom_description"] != "Command description" {
		t.Fatalf("nested command override was not applied: %#v", native)
	}
	location := native["location"].(map[string]any)
	if location["type"] != "event_link" {
		t.Fatalf("nested template default was not retained: %#v", location)
	}
}

func TestLoadSeshEventTemplateRejectsTraversal(t *testing.T) {
	_, err := loadSeshEventTemplate(123, "../other-server/event")
	if err == nil || !strings.Contains(err.Error(), "invalid Sesh template name") {
		t.Fatalf("expected invalid template name error, got %v", err)
	}
}

func TestParseSeshEventMessageID(t *testing.T) {
	id, err := parseSeshEventMessageID("1234567890123456789", 123)
	if err != nil || id != "1234567890123456789" {
		t.Fatalf("unexpected raw ID parse result: %q, %v", id, err)
	}

	id, err = parseSeshEventMessageID("https://discord.com/channels/123/456/789", 123)
	if err != nil || id != "789" {
		t.Fatalf("unexpected link parse result: %q, %v", id, err)
	}

	_, err = parseSeshEventMessageID("https://discord.com/channels/999/456/789", 123)
	if err == nil || !strings.Contains(err.Error(), "belongs to guild") {
		t.Fatalf("expected cross-guild URL to be rejected, got %v", err)
	}
}

func TestPostSeshCreateEvent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sesh_g123_testtoken" {
			t.Errorf("unexpected Authorization header: %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("unexpected Content-Type header: %q", got)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"data":{"id":"9876543210987654321","name":"Game Night"}}`))
	}))
	defer server.Close()

	got, err := postSeshCreateEvent(server.Client(), server.URL, "sesh_g123_testtoken", []byte(`{"name":"Game Night"}`))
	if err != nil {
		t.Fatalf("postSeshCreateEvent returned error: %v", err)
	}
	if got["id"] != "9876543210987654321" {
		t.Fatalf("unexpected event id: %#v", got["id"])
	}
}

func TestDeleteSeshEventRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("expected DELETE, got %s", r.Method)
		}
		if r.URL.Path != "/api/v1/events/9876543210987654321" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sesh_g123_testtoken" {
			t.Errorf("unexpected Authorization header: %q", got)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	if err := deleteSeshEventRequest(server.Client(), server.URL+"/api/v1/events/9876543210987654321", "sesh_g123_testtoken"); err != nil {
		t.Fatalf("deleteSeshEventRequest returned error: %v", err)
	}
}

package sesh_functions

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestAddSeshRSVP(t *testing.T) {
	srv := useSeshServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"data":{"option_name":"Going","already_rsvped":false}}`))
	})
	out, err := execTemplate(t, newTestContext(testGuildID),
		`{{ $r := addSeshRSVP "`+testMessageID+`" .ID "✅" }}{{ $r.option_name }} {{ $r.already_rsvped }}`,
		map[string]any{"ID": int64(987654321098765432)})
	if err != nil {
		t.Fatal(err)
	}
	if out != "Going false" {
		t.Fatalf("output = %q", out)
	}
	call := srv.lastCall(t)
	if call.method != http.MethodPost || call.path != "/api/v1/events/"+testMessageID+"/rsvps" {
		t.Fatalf("unexpected request %s %s", call.method, call.path)
	}
	body := decodeBody(t, call.body)
	if body["user_id"] != "987654321098765432" || body["option_emoji"] != "✅" {
		t.Fatalf("unexpected body %v", body)
	}
}

func TestAddSeshRSVPErrors(t *testing.T) {
	srv := useSeshServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"NOT_FOUND","message":"RSVP option not found"}}`))
	})
	for name, tc := range map[string]struct {
		event, user any
		emoji, want string
	}{
		"bad event":   {"abc", testMessageID, "✅", "not a valid Discord message ID"},
		"other guild": {"https://discord.com/channels/999/456/789", testMessageID, "✅", "belongs to guild 999"},
		"bad user":    {testMessageID, "someone", "✅", "user ID must be a Discord ID"},
		"float user":  {testMessageID, 9.87654321098765e17, "✅", "too large to be exact"},
		"no emoji":    {testMessageID, testMessageID, " ", "needs the emoji"},
	} {
		_, err := addSeshRSVP(context.Background(), testGuildID, tc.event, tc.user, tc.emoji)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: expected %q, got %v", name, tc.want, err)
		}
	}
	if srv.callCount() != 0 {
		t.Fatalf("invalid input must not send requests, got %d", srv.callCount())
	}

	_, err := addSeshRSVP(context.Background(), testGuildID, testMessageID, testMessageID, "🎲")
	if err == nil || !strings.Contains(err.Error(), "RSVP option not found") {
		t.Fatalf("expected the API error, got %v", err)
	}
}

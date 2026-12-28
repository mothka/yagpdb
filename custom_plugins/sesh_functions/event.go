package sesh_functions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/botlabs-gg/yagpdb/v2/common/templates"
)

// Fields that hold one value. updateSeshEvent and editSeshEvent accept them.
var seshValueFields = map[string]bool{
	"name": true, "description": true, "start_time": true, "end_time": true,
	"duration": true, "image_url": true, "color": true, "location": true,
	"timezone": true, "rrule": true, "repeat_timezone": true, "hide_attendees": true,
	"allow_maintain_repeat_rsvp": true, "rsvp_lock_before": true,
}

// Fields where Sesh replaces the whole list or object. Only editSeshEvent
// accepts them, because the API can't return the old value to merge with.
var seshReplaceFields = map[string]bool{
	"rsvp_options": true, "custom_notifications": true, "exdates": true, "rdates": true,
	"on_start_mentions": true, "eligible_role_ids": true, "attendee_role_data": true,
	"mirror_to_native_event": true, "native_event_data": true,
}

// API fields editSeshEvent clears (sends as null) when they are not given.
var seshClearableFields = []string{
	"image_url", "color", "location", "rrule", "exdates", "rdates", "on_start_mentions",
	"rsvp_lock_before_ms", "eligible_role_ids", "attendee_role_data", "server_reminders",
	"native_event_data",
}

// Registered here so sesh.go needs no changes.
func init() {
	templates.RegisterSetupFunc(registerSeshEventFuncs)
}

func registerSeshEventFuncs(ctx *templates.Context) {
	ctx.ContextFuncs["getSeshEvent"] = func(messageIDOrLink any) (templates.SDict, error) {
		if ctx.GS == nil {
			return nil, errors.New("getSeshEvent requires a guild context")
		}
		if ctx.IncreaseCheckGenericAPICall() {
			return nil, templates.ErrTooManyAPICalls
		}
		return getSeshEvent(context.Background(), ctx.GS.ID, messageIDOrLink)
	}
	ctx.ContextFuncs["updateSeshEvent"] = func(messageIDOrLink, changes any) (templates.SDict, error) {
		if ctx.GS == nil {
			return nil, errors.New("updateSeshEvent requires a guild context")
		}
		if ctx.IncreaseCheckGenericAPICall() {
			return nil, templates.ErrTooManyAPICalls
		}
		return updateSeshEvent(context.Background(), ctx.GS.ID, messageIDOrLink, changes)
	}
	ctx.ContextFuncs["editSeshEvent"] = func(messageIDOrLink, event any) (templates.SDict, error) {
		if ctx.GS == nil {
			return nil, errors.New("editSeshEvent requires a guild context")
		}
		if ctx.IncreaseCheckGenericAPICall() {
			return nil, templates.ErrTooManyAPICalls
		}
		return editSeshEvent(context.Background(), ctx.GS.ID, messageIDOrLink, event)
	}
}

func getSeshEvent(reqCtx context.Context, guildID int64, messageIDOrLink any) (templates.SDict, error) {
	event, err := seshEventRequest(reqCtx, guildID, http.MethodGet, messageIDOrLink, nil)
	if err != nil {
		return nil, logSeshError(guildID, "get", err)
	}
	return event, nil
}

// updateSeshEvent changes only the given values. It refuses anything that would
// remove existing data.
func updateSeshEvent(reqCtx context.Context, guildID int64, messageIDOrLink, changes any) (templates.SDict, error) {
	body, err := encodeSeshUpdate(changes)
	if err == nil {
		var event templates.SDict
		if event, err = seshEventRequest(reqCtx, guildID, http.MethodPatch, messageIDOrLink, body); err == nil {
			return event, nil
		}
	}
	return nil, logSeshError(guildID, "update", err)
}

// editSeshEvent overwrites the event: optional values that are not given are removed.
func editSeshEvent(reqCtx context.Context, guildID int64, messageIDOrLink, input any) (templates.SDict, error) {
	body, err := encodeSeshEdit(input)
	if err == nil {
		var event templates.SDict
		if event, err = seshEventRequest(reqCtx, guildID, http.MethodPatch, messageIDOrLink, body); err == nil {
			return event, nil
		}
	}
	return nil, logSeshError(guildID, "edit", err)
}

func decodeSeshChanges(input any, function string) (map[string]any, error) {
	notObject := function + " expects an sdict of event fields"
	prepared, err := prepareSeshInput(input, 0)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(prepared)
	if err != nil {
		return nil, errors.New(notObject)
	}
	return decodeJSONObject(encoded, notObject)
}

func isBlankSeshValue(value any) bool {
	text, isText := value.(string)
	return value == nil || (isText && strings.TrimSpace(text) == "")
}

func encodeSeshUpdate(input any) ([]byte, error) {
	args, err := decodeSeshChanges(input, "updateSeshEvent")
	if err != nil {
		return nil, err
	}
	if len(args) == 0 {
		return nil, errors.New("updateSeshEvent was given nothing to change")
	}
	for key, value := range args {
		if seshReplaceFields[key] {
			return nil, fmt.Errorf("updateSeshEvent can't change %q without overwriting what is there; use editSeshEvent", key)
		}
		if !seshValueFields[key] {
			return nil, fmt.Errorf("unsupported updateSeshEvent field %q", key)
		}
		if isBlankSeshValue(value) {
			return nil, fmt.Errorf("updateSeshEvent %q is empty, which would delete it", key)
		}
	}
	return finishSeshBody(args, false)
}

func encodeSeshEdit(input any) ([]byte, error) {
	args, err := decodeSeshChanges(input, "editSeshEvent")
	if err != nil {
		return nil, err
	}
	for key, value := range args {
		if !seshValueFields[key] && !seshReplaceFields[key] {
			return nil, fmt.Errorf("unsupported editSeshEvent field %q", key)
		}
		// Empty means "not given".
		if isBlankSeshValue(value) {
			delete(args, key)
		}
	}
	for _, required := range []string{"name", "start_time"} {
		if _, ok := args[required]; !ok {
			return nil, fmt.Errorf("editSeshEvent requires %q", required)
		}
	}
	return finishSeshBody(args, true)
}

func finishSeshBody(args map[string]any, overwrite bool) ([]byte, error) {
	if name, exists := args["name"]; exists {
		text, ok := name.(string)
		if !ok || utf8.RuneCountInString(text) > 256 {
			return nil, errors.New("Sesh event name must be a string of at most 256 characters")
		}
	}
	// Same unit, ID, notification and native-event handling as createSeshEvent.
	if err := normalizeSeshCreateEventArguments(args); err != nil {
		return nil, err
	}
	if overwrite {
		for _, field := range seshClearableFields {
			if _, exists := args[field]; !exists {
				args[field] = nil
			}
		}
		_, hasEnd := args["end_time"]
		_, hasDuration := args["duration"]
		if !hasEnd && !hasDuration {
			args["end_time"] = nil // back to Sesh's one-hour default
		}
		for field, fallback := range map[string]any{"description": "", "hide_attendees": false, "allow_maintain_repeat_rsvp": true} {
			if _, exists := args[field]; !exists {
				args[field] = fallback
			}
		}
	}
	body, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("could not encode Sesh event request: %w", err)
	}
	if len(body) > maxSeshRequestSize {
		return nil, fmt.Errorf("Sesh event request exceeds %d bytes", maxSeshRequestSize)
	}
	return body, nil
}

// seshEventRequest sends a GET or PATCH for one event and returns it.
func seshEventRequest(reqCtx context.Context, guildID int64, method string, messageIDOrLink any, body []byte) (templates.SDict, error) {
	messageID, err := parseSeshEventMessageID(messageIDOrLink, guildID)
	if err != nil {
		return nil, err
	}
	token, err := seshTokenForGuild(guildID)
	if err != nil {
		return nil, err
	}
	if err := takeSeshRequestSlot(guildID); err != nil {
		return nil, err
	}

	endpoint := seshAPIBaseURL + "/events/" + url.PathEscape(messageID)
	result, err := doSeshRequest(reqCtx, seshHTTPClient, method, endpoint, token, body)
	if err != nil {
		var transportErr *seshTransportError
		if method != http.MethodGet && errors.As(err, &transportErr) {
			return nil, fmt.Errorf("%w; the event may still have been changed", err)
		}
		return nil, err
	}
	// A missing event is not an error for getSeshEvent.
	if method == http.MethodGet && result.status == http.StatusNotFound {
		return templates.SDict{}, nil
	}
	if result.status < http.StatusOK || result.status >= http.StatusMultipleChoices {
		return nil, seshAPIResponseError(result)
	}

	var envelope struct {
		Data map[string]any `json:"data"`
	}
	decoder := json.NewDecoder(bytes.NewReader(result.body))
	decoder.UseNumber()
	if err := decoder.Decode(&envelope); err != nil || envelope.Data == nil {
		return nil, fmt.Errorf("could not decode Sesh API response (HTTP %d)", result.status)
	}
	return seshTemplateEvent(guildID, envelope.Data), nil
}

// seshTemplateEvent gives an event the same shape listSeshEvents returns.
func seshTemplateEvent(guildID int64, raw map[string]any) templates.SDict {
	event, _ := toTemplateValue(raw).(templates.SDict)
	event["title"] = raw["name"]
	id, _ := raw["id"].(string)
	if channelID, _ := raw["channel_id"].(string); id != "" && channelID != "" {
		event["link"] = fmt.Sprintf("https://discord.com/channels/%d/%s/%s", guildID, channelID, id)
	}
	for _, key := range []string{"start_time", "end_time"} {
		text, _ := raw[key].(string)
		if parsed, err := time.Parse(time.RFC3339, text); err == nil {
			event[key] = parsed
		}
	}
	return event
}

// Package sesh_functions adds Sesh event-creation and deletion functions to
// YAGPDB custom-command templates. RegisterPlugin installs the template funcs.
package sesh_functions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/botlabs-gg/yagpdb/v2/common/templates"
)

const (
	seshAPIBaseURL         = "https://sesh.fyi/api/v1"
	seshCreateEventURL     = seshAPIBaseURL + "/events"
	seshTemplatesDirectory = "custom_plugins/sesh_functions/templates"
	seshRequestTimeout     = 15 * time.Second
	maxSeshRequestSize     = 256 << 10 // 256 KiB
	maxSeshResponseSize    = 1 << 20   // 1 MiB
)

var (
	seshHTTPClient        = &http.Client{Timeout: seshRequestTimeout}
	seshTemplateNameRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	seshDiscordIDDigits   = regexp.MustCompile(`^[0-9]{1,25}$`)
	seshPlaceholderNameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)
)

// Sesh placeholders exposed as zero-argument YAGPDB template functions. These
// token spellings are documented or attested in Sesh updates and examples.
// seshPlaceholder is also provided as a forward-compatible escape hatch for
// other Sesh placeholder names.
var seshNamedPlaceholderTokens = map[string]string{
	"seshEventName":        "$EventName",
	"seshEventRSVPCounts":  "$EventRSVPCounts",
	"seshDT_Weekday":       "$DT_Weekday",
	"seshDT_DateLong":      "$DT_DateLong",
	"seshDT_DayNum":        "$DT_DayNum",
	"seshDT_MonthName":     "$DT_MonthName",
	"seshDT_Time":          "$DT_Time",
	"seshDT_TimezoneShort": "$DT_TimezoneShort",
	"seshDT_TimeRelative":  "$DT_TimeRelative",
	"seshTS_Duration":      "$TS_Duration",
}

// These are the documented fields accepted by POST /api/v1/events. The
// command-facing aliases custom_notifications, mirror_to_native_event, and
// template are transformed/removed before the request reaches Sesh.
var seshCreateEventFields = map[string]struct{}{
	"name":                       {},
	"start_time":                 {},
	"channel_id":                 {},
	"description":                {},
	"end_time":                   {},
	"image_url":                  {},
	"color":                      {},
	"location":                   {},
	"duration":                   {}, // Sesh receives milliseconds; commands supply seconds.
	"timezone":                   {},
	"rrule":                      {},
	"repeat_timezone":            {},
	"exdates":                    {},
	"rdates":                     {},
	"allow_maintain_repeat_rsvp": {},
	"on_create_mentions":         {},
	"on_start_mentions":          {},
	"rsvp_options":               {},
	"rsvp_lock_before_ms":        {},
	"hide_attendees":             {},
	"eligible_role_ids":          {},
	"attendee_role_data":         {},
	"thread_settings":            {},
	"forum_tag_ids":              {},
	"server_reminders":           {},
	"native_event_data":          {},
}

// RegisterPlugin registers Sesh template functions with YAGPDB. It is called
// from custom_plugins.RegisterPlugins alongside the other custom plugins.
func RegisterPlugin() {
	templates.RegisterSetupFunc(registerSeshTemplateFuncs)
}

func registerSeshTemplateFuncs(ctx *templates.Context) {
	ctx.ContextFuncs["createSeshEvent"] = func(request any) (map[string]any, error) {
		if ctx.GS == nil {
			return nil, fmt.Errorf("createSeshEvent requires a guild context")
		}
		return createSeshEvent(ctx.GS.ID, request)
	}
	ctx.ContextFuncs["deleteSeshEvent"] = func(messageIDOrLink any) (bool, error) {
		if ctx.GS == nil {
			return false, fmt.Errorf("deleteSeshEvent requires a guild context")
		}
		return deleteSeshEvent(ctx.GS.ID, messageIDOrLink)
	}

	// These functions return literal Sesh placeholder strings. YAGPDB does not
	// re-parse returned strings as template syntax, so the $ tokens survive and
	// are expanded later by Sesh when it sends the notification.
	for functionName, token := range seshNamedPlaceholderTokens {
		placeholder := token // Capture the value for this function.
		ctx.ContextFuncs[functionName] = func() string { return placeholder }
	}
	ctx.ContextFuncs["seshPlaceholder"] = func(name string) (string, error) {
		return formatSeshPlaceholder(name)
	}
}

// createSeshEvent creates an event through Sesh. The optional "template" key
// loads a named JSON template from templates/<guild ID>/<name>.json. Sesh,
// not YAGPDB, posts the event in the requested Discord channel.
func createSeshEvent(guildID int64, input any) (map[string]any, error) {
	body, err := encodeSeshCreateEventRequest(guildID, input)
	if err != nil {
		return nil, err
	}

	token, err := seshTokenForGuild(guildID)
	if err != nil {
		return nil, err
	}

	return postSeshCreateEvent(seshHTTPClient, seshCreateEventURL, token, body)
}

// deleteSeshEvent deletes a Sesh event by its Discord message ID or Discord
// message URL. A URL must refer to a message in the current guild.
func deleteSeshEvent(guildID int64, messageIDOrLink any) (bool, error) {
	messageID, err := parseSeshEventMessageID(messageIDOrLink, guildID)
	if err != nil {
		return false, err
	}

	token, err := seshTokenForGuild(guildID)
	if err != nil {
		return false, err
	}

	endpoint := seshAPIBaseURL + "/events/" + url.PathEscape(messageID)
	if err := deleteSeshEventRequest(seshHTTPClient, endpoint, token); err != nil {
		return false, err
	}
	return true, nil
}

func seshTokenForGuild(guildID int64) (string, error) {
	guildTokenEnv := "SESH_API_TOKEN_" + strconv.FormatInt(guildID, 10)
	token := strings.TrimSpace(os.Getenv(guildTokenEnv))
	if token == "" {
		token = strings.TrimSpace(os.Getenv("SESH_API_TOKEN"))
	}
	if token == "" {
		return "", fmt.Errorf("Sesh API token is not configured; set %s (or SESH_API_TOKEN)", guildTokenEnv)
	}

	wantPrefix := "sesh_g" + strconv.FormatInt(guildID, 10) + "_"
	if !strings.HasPrefix(token, wantPrefix) {
		return "", fmt.Errorf("configured Sesh API token does not belong to guild %d", guildID)
	}
	return token, nil
}

func encodeSeshCreateEventRequest(guildID int64, input any) ([]byte, error) {
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("could not encode createSeshEvent arguments: %w", err)
	}
	args, err := decodeJSONObject(inputJSON, "createSeshEvent expects an sdict (or another JSON object) as its only argument")
	if err != nil {
		return nil, err
	}

	// Load the file-backed server template first, then recursively merge the
	// custom-command arguments over it. Command values take precedence.
	if rawTemplateName, exists := args["template"]; exists {
		templateName, ok := rawTemplateName.(string)
		if !ok || strings.TrimSpace(templateName) == "" {
			return nil, fmt.Errorf("createSeshEvent field \"template\" must be a non-empty template name")
		}
		templateValues, err := loadSeshEventTemplate(guildID, templateName)
		if err != nil {
			return nil, err
		}
		delete(args, "template")
		mergeSeshMaps(templateValues, args)
		args = templateValues
	}

	if err := normalizeSeshCreateEventArguments(args); err != nil {
		return nil, err
	}

	for field := range args {
		if _, ok := seshCreateEventFields[field]; !ok {
			return nil, fmt.Errorf("unsupported Sesh create-event field %q", field)
		}
	}

	for _, required := range []string{"name", "start_time", "channel_id"} {
		raw, ok := args[required]
		if !ok {
			return nil, fmt.Errorf("Sesh create-event request is missing required field %q", required)
		}
		value, ok := raw.(string)
		if !ok || strings.TrimSpace(value) == "" {
			return nil, fmt.Errorf("Sesh create-event field %q must be a non-empty string (start_time may be a time.Time)", required)
		}
		if required == "name" && utf8.RuneCountInString(value) > 256 {
			return nil, fmt.Errorf("Sesh event name cannot exceed 256 characters")
		}
	}

	body, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("could not encode Sesh event request: %w", err)
	}
	if len(body) > maxSeshRequestSize {
		return nil, fmt.Errorf("Sesh create-event request exceeds %d bytes", maxSeshRequestSize)
	}
	return body, nil
}

func normalizeSeshCreateEventArguments(args map[string]any) error {
	// Keep the custom-command interface in seconds. The Sesh API's wire field
	// is rsvp_lock_before_ms, so convert only at the HTTP boundary.
	if _, exists := args["rsvp_lock_before_ms"]; exists {
		return fmt.Errorf("use rsvp_lock_before in seconds; rsvp_lock_before_ms is an API-only field")
	}
	if rawRSVPLock, exists := args["rsvp_lock_before"]; exists {
		milliseconds, err := secondsToMilliseconds(rawRSVPLock, "rsvp_lock_before", false)
		if err != nil {
			return err
		}
		args["rsvp_lock_before_ms"] = milliseconds
		delete(args, "rsvp_lock_before")
	}

	// The custom-command interface consistently takes seconds for durations.
	// Sesh's API field is named duration and expects milliseconds.
	if rawDuration, exists := args["duration"]; exists {
		milliseconds, err := secondsToMilliseconds(rawDuration, "duration", true)
		if err != nil {
			return err
		}
		args["duration"] = milliseconds
	}

	// Present the friendlier custom_notifications shape to YAGPDB users and
	// translate it into the API's server_reminders field.
	if rawNotifications, exists := args["custom_notifications"]; exists {
		if _, alreadySet := args["server_reminders"]; alreadySet {
			return fmt.Errorf("use either custom_notifications or server_reminders, not both")
		}
		serverReminders, err := normalizeSeshCustomNotifications(rawNotifications)
		if err != nil {
			return err
		}
		args["server_reminders"] = serverReminders
		delete(args, "custom_notifications")
	}

	// Sesh creates the native Discord scheduled event when native_event_data is
	// present. This flag is an intentional command-facing switch, not an API key.
	mirrorNative := false
	if rawMirror, exists := args["mirror_to_native_event"]; exists {
		value, ok := rawMirror.(bool)
		if !ok {
			return fmt.Errorf("mirror_to_native_event must be a boolean")
		}
		mirrorNative = value
		delete(args, "mirror_to_native_event")
	}
	if mirrorNative {
		if _, ok := args["native_event_data"].(map[string]any); !ok {
			return fmt.Errorf("native_event_data must be an sdict/object when mirror_to_native_event is true")
		}
	} else {
		delete(args, "native_event_data")
	}
	return nil
}

func normalizeSeshCustomNotifications(input any) ([]any, error) {
	notifications, ok := input.([]any)
	if !ok {
		return nil, fmt.Errorf("custom_notifications must be a slice of sdict objects")
	}
	if len(notifications) > 5 {
		return nil, fmt.Errorf("custom_notifications supports a maximum of 5 notifications")
	}

	allowedFields := map[string]struct{}{
		"fire_before":         {}, // Seconds before the event starts.
		"message_title":       {},
		"message_description": {},
		"user_mention_ids":    {},
		"role_mention_ids":    {},
		"desired_channel_id":  {},
	}

	result := make([]any, 0, len(notifications))
	for index, rawNotification := range notifications {
		notification, ok := rawNotification.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("custom_notifications[%d] must be an sdict/object", index)
		}
		for key := range notification {
			if _, ok := allowedFields[key]; !ok {
				return nil, fmt.Errorf("unsupported custom_notifications[%d] field %q", index, key)
			}
		}

		rawFireBefore, exists := notification["fire_before"]
		if !exists {
			return nil, fmt.Errorf("custom_notifications[%d] is missing fire_before (seconds)", index)
		}
		fireBeforeMS, err := secondsToMilliseconds(rawFireBefore, fmt.Sprintf("custom_notifications[%d].fire_before", index), false)
		if err != nil {
			return nil, err
		}

		title := stringValue(notification["message_title"])
		description := stringValue(notification["message_description"])
		if title == "" && description == "" {
			return nil, fmt.Errorf("custom_notifications[%d] must have a message_title or message_description", index)
		}

		reminder := make(map[string]any, len(notification))
		for key, value := range notification {
			if key != "fire_before" {
				reminder[key] = value
			}
		}
		reminder["fire_before_ms"] = fireBeforeMS
		result = append(result, reminder)
	}
	return result, nil
}

func secondsToMilliseconds(value any, field string, mustBePositive bool) (float64, error) {
	seconds, ok := numberAsFloat64(value)
	if !ok || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0, fmt.Errorf("%s must be a number of seconds", field)
	}
	if mustBePositive && seconds <= 0 {
		return 0, fmt.Errorf("%s must be greater than zero seconds", field)
	}
	if !mustBePositive && seconds < 0 {
		return 0, fmt.Errorf("%s cannot be negative", field)
	}
	milliseconds := seconds * 1000
	if math.IsInf(milliseconds, 0) {
		return 0, fmt.Errorf("%s is too large", field)
	}
	return milliseconds, nil
}

func numberAsFloat64(value any) (float64, bool) {
	switch number := value.(type) {
	case json.Number:
		parsed, err := number.Float64()
		return parsed, err == nil
	case float64:
		return number, true
	case float32:
		return float64(number), true
	case int:
		return float64(number), true
	case int8:
		return float64(number), true
	case int16:
		return float64(number), true
	case int32:
		return float64(number), true
	case int64:
		return float64(number), true
	case uint:
		return float64(number), true
	case uint8:
		return float64(number), true
	case uint16:
		return float64(number), true
	case uint32:
		return float64(number), true
	case uint64:
		return float64(number), true
	default:
		return 0, false
	}
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}

// formatSeshPlaceholder converts a placeholder name such as EventName or
// DT_Time into the literal token $EventName or $DT_Time. A leading '$' is
// accepted for convenience. The token is intentionally not expanded here;
// Sesh expands it when the notification is delivered.
func formatSeshPlaceholder(name string) (string, error) {
	name = strings.TrimSpace(name)
	name = strings.TrimPrefix(name, "$")
	if !seshPlaceholderNameRE.MatchString(name) {
		return "", fmt.Errorf("invalid Sesh placeholder name %q", name)
	}
	return "$" + name, nil
}

func loadSeshEventTemplate(guildID int64, templateName string) (map[string]any, error) {
	if guildID <= 0 {
		return nil, fmt.Errorf("cannot load a Sesh template without a valid guild ID")
	}
	templateName = strings.TrimSpace(templateName)
	if !seshTemplateNameRE.MatchString(templateName) {
		return nil, fmt.Errorf("invalid Sesh template name %q; use 1-64 letters, numbers, underscores, or hyphens", templateName)
	}

	root := strings.TrimSpace(os.Getenv("SESH_TEMPLATES_DIR"))
	if root == "" {
		root = seshTemplatesDirectory
	}
	path := filepath.Join(root, strconv.FormatInt(guildID, 10), templateName+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("Sesh template %q was not found for guild %d at %s", templateName, guildID, path)
		}
		return nil, fmt.Errorf("could not read Sesh template %q: %w", templateName, err)
	}
	if len(data) > maxSeshRequestSize {
		return nil, fmt.Errorf("Sesh template %q exceeds %d bytes", templateName, maxSeshRequestSize)
	}
	return decodeJSONObject(data, fmt.Sprintf("Sesh template %q must contain a JSON object", templateName))
}

func decodeJSONObject(data []byte, errorMessage string) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil || value == nil {
		if err != nil {
			return nil, fmt.Errorf("%s: %w", errorMessage, err)
		}
		return nil, fmt.Errorf("%s", errorMessage)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("%s: unexpected content after the JSON object", errorMessage)
		}
		return nil, fmt.Errorf("%s: %w", errorMessage, err)
	}
	return value, nil
}

func mergeSeshMaps(destination, overrides map[string]any) {
	for key, override := range overrides {
		if baseMap, ok := destination[key].(map[string]any); ok {
			if overrideMap, ok := override.(map[string]any); ok {
				mergeSeshMaps(baseMap, overrideMap)
				continue
			}
		}
		destination[key] = override
	}
}

func postSeshCreateEvent(client *http.Client, endpoint, token string, body []byte) (map[string]any, error) {
	responseBody, statusCode, err := doSeshRequest(client, http.MethodPost, endpoint, token, body)
	if err != nil {
		return nil, err
	}
	if statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices {
		return nil, seshAPIResponseError(statusCode, responseBody)
	}

	var envelope struct {
		Data map[string]any `json:"data"`
	}
	decoder := json.NewDecoder(bytes.NewReader(responseBody))
	decoder.UseNumber()
	if err := decoder.Decode(&envelope); err != nil {
		return nil, fmt.Errorf("could not decode Sesh API response: %w", err)
	}
	if envelope.Data == nil {
		return nil, fmt.Errorf("Sesh API returned HTTP %d without a data object", statusCode)
	}
	return envelope.Data, nil
}

func deleteSeshEventRequest(client *http.Client, endpoint, token string) error {
	responseBody, statusCode, err := doSeshRequest(client, http.MethodDelete, endpoint, token, nil)
	if err != nil {
		return err
	}
	if statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices {
		return seshAPIResponseError(statusCode, responseBody)
	}
	return nil
}

func doSeshRequest(client *http.Client, method, endpoint, token string, body []byte) ([]byte, int, error) {
	requestCtx, cancel := context.WithTimeout(context.Background(), seshRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(requestCtx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, 0, fmt.Errorf("could not create Sesh API request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("Sesh API request failed: %w", err)
	}
	defer resp.Body.Close()

	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, maxSeshResponseSize+1))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("could not read Sesh API response: %w", err)
	}
	if len(responseBody) > maxSeshResponseSize {
		return nil, resp.StatusCode, fmt.Errorf("Sesh API response exceeded %d bytes", maxSeshResponseSize)
	}
	return responseBody, resp.StatusCode, nil
}

func seshAPIResponseError(statusCode int, responseBody []byte) error {
	var apiError struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(responseBody, &apiError) == nil && apiError.Error.Message != "" {
		if apiError.Error.Code != "" {
			return fmt.Errorf("Sesh API error %s: %s", apiError.Error.Code, apiError.Error.Message)
		}
		return fmt.Errorf("Sesh API error: %s", apiError.Error.Message)
	}
	return fmt.Errorf("Sesh API returned HTTP %d", statusCode)
}

func parseSeshEventMessageID(input any, guildID int64) (string, error) {
	var value string
	switch typed := input.(type) {
	case string:
		value = typed
	case json.Number:
		value = typed.String()
	case int:
		value = strconv.Itoa(typed)
	case int64:
		value = strconv.FormatInt(typed, 10)
	case uint64:
		value = strconv.FormatUint(typed, 10)
	default:
		return "", fmt.Errorf("deleteSeshEvent expects a Discord message ID or message link")
	}
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "<")
	value = strings.TrimSuffix(value, ">")
	if value == "" {
		return "", fmt.Errorf("deleteSeshEvent message ID/link cannot be empty")
	}

	if strings.Contains(value, "://") || strings.HasPrefix(value, "discord.com/") || strings.HasPrefix(value, "www.discord.com/") || strings.HasPrefix(value, "discordapp.com/") {
		if !strings.Contains(value, "://") {
			value = "https://" + value
		}
		parsed, err := url.Parse(value)
		if err != nil {
			return "", fmt.Errorf("invalid Discord message link: %w", err)
		}
		host := strings.ToLower(parsed.Hostname())
		switch host {
		case "discord.com", "www.discord.com", "discordapp.com", "www.discordapp.com", "canary.discord.com", "ptb.discord.com":
		default:
			return "", fmt.Errorf("deleteSeshEvent only accepts Discord message links")
		}
		parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
		if len(parts) != 4 || parts[0] != "channels" {
			return "", fmt.Errorf("Discord message link must have the form https://discord.com/channels/GUILD_ID/CHANNEL_ID/MESSAGE_ID")
		}
		if parts[1] != strconv.FormatInt(guildID, 10) {
			return "", fmt.Errorf("Discord message link belongs to guild %s, not the current guild %d", parts[1], guildID)
		}
		value = parts[3]
	}

	if !seshDiscordIDDigits.MatchString(value) {
		return "", fmt.Errorf("%q is not a valid Discord message ID or supported message link", value)
	}
	return value, nil
}

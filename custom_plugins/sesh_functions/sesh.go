// Package sesh_functions adds Sesh event-creation and deletion functions to
// YAGPDB custom-command templates. RegisterPlugin installs the template funcs.
package sesh_functions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/botlabs-gg/yagpdb/v2/common"
	"github.com/botlabs-gg/yagpdb/v2/common/templates"
)

const (
	seshDefaultAPIBaseURL         = "https://sesh.fyi/api/v1"
	seshDefaultTemplatesDirectory = "custom_plugins/sesh_functions/templates"
	seshTemplatesDirEnv           = "SESH_TEMPLATES_DIR"

	// seshMaxRequestsPerMinute is the per-guild budget for requests sent to
	// Sesh by this plugin (creates and deletes combined). Sesh itself allows
	// 60 writes/minute per guild; we stay below that.
	seshMaxRequestsPerMinute = 50
	seshRateLimitWindow      = time.Minute

	maxSeshRequestSize  = 256 << 10 // 256 KiB
	maxSeshResponseSize = 1 << 20   // 1 MiB
	maxSeshTemplateSize = 256 << 10 // 256 KiB

	// Sesh is a JavaScript service, so integers above 2^53-1 are not exact.
	maxSeshSafeInteger = 1<<53 - 1

	maxSeshNotifications           = 5
	maxSeshNotificationTitle       = 256
	maxSeshNotificationDescription = 2000
	maxSeshNativeDescription       = 1000
	maxSeshForumTags               = 5
	maxSeshInputDepth              = 24
	maxSeshErrorMessage            = 300
)

var (
	// Variables (not constants) so tests can point the client at httptest servers.
	seshAPIBaseURL     = seshDefaultAPIBaseURL
	seshRequestTimeout = 10 * time.Second

	seshHTTPClient = &http.Client{
		// The Sesh API never redirects. Refusing redirects means the Authorization
		// header can never be forwarded anywhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	seshLimiter = newSeshRateLimiter(seshMaxRequestsPerMinute, seshRateLimitWindow)

	seshTemplateNameRE    = regexp.MustCompile(`^[a-z][A-Za-z0-9]{0,63}$`)
	seshDiscordIDRE       = regexp.MustCompile(`^[0-9]{1,20}$`)
	seshPlaceholderNameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

	seshNativeLocationTypes = map[string]struct{}{
		"event_link": {}, "voice_channel": {}, "stage_channel": {}, "elsewhere": {},
	}

	errSeshNotConfigured = errors.New("Sesh is not configured for this server (no valid Sesh API token); ask the bot owner to set it up")
)

// Plugin registers the Sesh template functions with YAGPDB.
type Plugin struct{}

func (p *Plugin) PluginInfo() *common.PluginInfo {
	return &common.PluginInfo{
		Name:     "Custom Sesh Event Functions",
		SysName:  "custom_sesh_functions",
		Category: common.PluginCategoryMisc,
	}
}

var logger = common.GetPluginLogger(&Plugin{})

// Sesh placeholders exposed as zero-argument YAGPDB template functions.
//
// Verification status (from the sources available when this was written; the
// table on https://sesh.fyi/manual/placeholders/ is rendered client-side and
// could not be fetched):
//   - Confirmed in Sesh's own material: $EventName, $EventRSVPCounts (Aug 2025
//     update), $DT_Weekday, $DT_DateLong, $DT_Time, $DT_TimezoneShort,
//     $TS_Duration (Sesh roadmap/feature-request examples).
//   - $DT_TimeRelative was supplied by the plugin owner.
//   - NOT confirmed: $DT_DayNum, $DT_MonthName. Check them against the
//     placeholder page before relying on them.
//
// seshPlaceholder is the escape hatch for any other placeholder name.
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

// Fields accepted by POST /api/v1/events (after command-facing aliases such as
// custom_notifications, rsvp_lock_before, mirror_to_native_event and template
// have been transformed or removed).
var seshCreateEventFields = map[string]struct{}{
	"name": {}, "start_time": {}, "channel_id": {}, "description": {}, "end_time": {},
	"image_url": {}, "color": {}, "location": {},
	"duration": {}, // Sesh receives milliseconds; commands supply seconds.
	"timezone": {}, "rrule": {}, "repeat_timezone": {}, "exdates": {}, "rdates": {},
	"allow_maintain_repeat_rsvp": {}, "on_create_mentions": {}, "on_start_mentions": {},
	"rsvp_options": {}, "rsvp_lock_before_ms": {}, "hide_attendees": {},
	"eligible_role_ids": {}, "attendee_role_data": {}, "thread_settings": {},
	"forum_tag_ids": {}, "server_reminders": {}, "native_event_data": {},
}

// RegisterPlugin registers the plugin and its template functions with YAGPDB.
// It is called from custom_plugins.RegisterPlugins.
func RegisterPlugin() {
	common.RegisterPlugin(&Plugin{})
	templates.RegisterSetupFunc(registerSeshTemplateFuncs)
}

func registerSeshTemplateFuncs(ctx *templates.Context) {
	ctx.ContextFuncs["createSeshEvent"] = func(request any) (templates.SDict, error) {
		if ctx.GS == nil {
			return nil, errors.New("createSeshEvent requires a guild context")
		}
		if ctx.IncreaseCheckGenericAPICall() {
			return nil, templates.ErrTooManyAPICalls
		}
		return createSeshEvent(context.Background(), ctx.GS.ID, request)
	}
	ctx.ContextFuncs["deleteSeshEvent"] = func(messageIDOrLink any) (bool, error) {
		if ctx.GS == nil {
			return false, errors.New("deleteSeshEvent requires a guild context")
		}
		if ctx.IncreaseCheckGenericAPICall() {
			return false, templates.ErrTooManyAPICalls
		}
		return deleteSeshEvent(context.Background(), ctx.GS.ID, messageIDOrLink)
	}

	// These functions return literal Sesh placeholder strings. YAGPDB does not
	// re-parse returned strings as template syntax, so the $ tokens survive and
	// are expanded later by Sesh when it sends the notification.
	for functionName, token := range seshNamedPlaceholderTokens {
		placeholder := token
		ctx.ContextFuncs[functionName] = func() string { return placeholder }
	}
	ctx.ContextFuncs["seshPlaceholder"] = func(name string) (string, error) {
		return formatSeshPlaceholder(name)
	}
}

// createSeshEvent creates an event through Sesh. The optional "template" key
// loads a named JSON template from <templates root>/<guild ID>_<name>.json.
// Sesh, not YAGPDB, posts the event in the requested Discord channel.
func createSeshEvent(reqCtx context.Context, guildID int64, input any) (templates.SDict, error) {
	body, templateName, err := encodeSeshCreateEventRequest(guildID, input)
	if err != nil {
		return nil, logSeshError(guildID, "create", templateName, err)
	}
	token, err := seshTokenForGuild(guildID)
	if err != nil {
		return nil, logSeshError(guildID, "create", templateName, err)
	}
	if err := takeSeshRequestSlot(guildID); err != nil {
		return nil, logSeshError(guildID, "create", templateName, err)
	}

	data, err := postSeshCreateEvent(reqCtx, seshHTTPClient, seshAPIBaseURL+"/events", token, body)
	if err != nil {
		return nil, logSeshError(guildID, "create", templateName, err)
	}
	result, _ := toTemplateValue(data).(templates.SDict)
	return result, nil
}

// deleteSeshEvent deletes a Sesh event by its Discord message ID or Discord
// message URL. A URL must refer to a message in the current guild.
func deleteSeshEvent(reqCtx context.Context, guildID int64, messageIDOrLink any) (bool, error) {
	messageID, err := parseSeshEventMessageID(messageIDOrLink, guildID)
	if err != nil {
		return false, logSeshError(guildID, "delete", "", err)
	}
	token, err := seshTokenForGuild(guildID)
	if err != nil {
		return false, logSeshError(guildID, "delete", "", err)
	}
	if err := takeSeshRequestSlot(guildID); err != nil {
		return false, logSeshError(guildID, "delete", "", err)
	}

	endpoint := seshAPIBaseURL + "/events/" + url.PathEscape(messageID)
	if err := deleteSeshEventRequest(reqCtx, seshHTTPClient, endpoint, token); err != nil {
		return false, logSeshError(guildID, "delete", "", err)
	}
	return true, nil
}

// logSeshError records a failure with the guild and template for debugging and
// returns the error unchanged. Neither tokens nor request bodies are logged.
func logSeshError(guildID int64, operation, templateName string, err error) error {
	entry := logger.WithField("guild", guildID).WithField("sesh_operation", operation)
	if templateName != "" {
		entry = entry.WithField("sesh_template", templateName)
	}
	entry.Warn("Sesh function failed: ", err)
	return err
}

// ---------------------------------------------------------------------------
// Per-guild request budget
// ---------------------------------------------------------------------------

type seshRateLimiter struct {
	mu        sync.Mutex
	limit     int
	window    time.Duration
	now       func() time.Time
	hits      map[int64][]time.Time
	lastSweep time.Time
}

func newSeshRateLimiter(limit int, window time.Duration) *seshRateLimiter {
	return &seshRateLimiter{limit: limit, window: window, now: time.Now, hits: make(map[int64][]time.Time)}
}

func pruneSeshHits(hits []time.Time, cutoff time.Time) []time.Time {
	i := 0
	for i < len(hits) && !hits[i].After(cutoff) {
		i++
	}
	return hits[i:]
}

// take reserves one request slot for the guild. When the budget is used up it
// returns how long to wait until a slot frees up.
func (l *seshRateLimiter) take(guildID int64) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	cutoff := now.Add(-l.window)

	// Occasionally drop guilds that have gone quiet so the map cannot grow forever.
	if now.Sub(l.lastSweep) >= l.window {
		for id, hits := range l.hits {
			hits = pruneSeshHits(hits, cutoff)
			if len(hits) == 0 {
				delete(l.hits, id)
			} else {
				l.hits[id] = hits
			}
		}
		l.lastSweep = now
	}

	hits := pruneSeshHits(l.hits[guildID], cutoff)
	if len(hits) >= l.limit {
		l.hits[guildID] = hits
		return hits[0].Add(l.window).Sub(now), false
	}
	l.hits[guildID] = append(hits, now)
	return 0, true
}

func takeSeshRequestSlot(guildID int64) error {
	wait, ok := seshLimiter.take(guildID)
	if ok {
		return nil
	}
	return fmt.Errorf("Sesh request limit reached for this server (%d per minute); try again in %d seconds",
		seshMaxRequestsPerMinute, ceilSeconds(wait))
}

func ceilSeconds(d time.Duration) int {
	seconds := int(math.Ceil(d.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	return seconds
}

// ---------------------------------------------------------------------------
// Token handling
// ---------------------------------------------------------------------------

func seshTokenForGuild(guildID int64) (string, error) {
	guild := strconv.FormatInt(guildID, 10)
	guildTokenEnv := "SESH_API_TOKEN_" + guild
	token := strings.TrimSpace(os.Getenv(guildTokenEnv))
	if token == "" {
		token = strings.TrimSpace(os.Getenv("SESH_API_TOKEN"))
	}

	// Details go to the bot's log only; custom-command authors get a generic
	// message so server-side configuration is not disclosed to them.
	if token == "" {
		logger.WithField("guild", guildID).Errorf("Sesh API token is not configured; set %s (or SESH_API_TOKEN)", guildTokenEnv)
		return "", errSeshNotConfigured
	}
	wantPrefix := "sesh_g" + guild + "_"
	if !strings.HasPrefix(token, wantPrefix) || len(token) == len(wantPrefix) {
		logger.WithField("guild", guildID).Errorf("The configured Sesh API token does not belong to guild %d (expected the form %s...)", guildID, wantPrefix)
		return "", errSeshNotConfigured
	}
	if strings.IndexFunc(token, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		logger.WithField("guild", guildID).Error("The configured Sesh API token contains whitespace or control characters")
		return "", errSeshNotConfigured
	}
	return token, nil
}

// ---------------------------------------------------------------------------
// Request building
// ---------------------------------------------------------------------------

// encodeSeshCreateEventRequest turns the custom-command sdict (optionally
// merged over a server template) into the JSON body for POST /api/v1/events.
// It also returns the template name (if any) for logging, even on error.
func encodeSeshCreateEventRequest(guildID int64, input any) ([]byte, string, error) {
	const notObject = "createSeshEvent expects an sdict (or another JSON object) as its only argument"

	prepared, err := prepareSeshInput(input, 0)
	if err != nil {
		return nil, "", err
	}
	if _, ok := prepared.(map[string]any); !ok {
		return nil, "", errors.New(notObject)
	}
	inputJSON, err := json.Marshal(prepared)
	if err != nil {
		return nil, "", fmt.Errorf("could not encode createSeshEvent arguments: %w", err)
	}
	args, err := decodeJSONObject(inputJSON, notObject)
	if err != nil {
		return nil, "", err
	}

	// Load the file-backed server template first, then recursively merge the
	// custom-command arguments over it. Command values take precedence.
	templateName := ""
	if rawTemplateName, exists := args["template"]; exists {
		name, ok := rawTemplateName.(string)
		if !ok || strings.TrimSpace(name) == "" {
			return nil, "", errors.New(`createSeshEvent field "template" must be a non-empty template name`)
		}
		templateName = strings.TrimSpace(name)
		templateValues, err := loadSeshEventTemplate(guildID, templateName)
		if err != nil {
			return nil, templateName, err
		}
		delete(args, "template")
		mergeSeshMaps(templateValues, args)
		args = templateValues
	}

	if err := normalizeSeshCreateEventArguments(args); err != nil {
		return nil, templateName, err
	}
	for field := range args {
		if _, ok := seshCreateEventFields[field]; !ok {
			return nil, templateName, fmt.Errorf("unsupported Sesh create-event field %q", field)
		}
	}

	for _, required := range []string{"name", "start_time", "channel_id"} {
		raw, ok := args[required]
		if !ok {
			return nil, templateName, fmt.Errorf("Sesh create-event request is missing required field %q", required)
		}
		value, ok := raw.(string)
		if !ok || strings.TrimSpace(value) == "" {
			return nil, templateName, fmt.Errorf("Sesh create-event field %q must be a non-empty string (start_time may be a time.Time)", required)
		}
		if required == "name" && utf8.RuneCountInString(value) > 256 {
			return nil, templateName, errors.New("Sesh event name cannot exceed 256 characters")
		}
	}

	body, err := json.Marshal(args)
	if err != nil {
		return nil, templateName, fmt.Errorf("could not encode Sesh event request: %w", err)
	}
	if len(body) > maxSeshRequestSize {
		return nil, templateName, fmt.Errorf("Sesh create-event request exceeds %d bytes", maxSeshRequestSize)
	}
	return body, templateName, nil
}

// prepareSeshFloat rejects floats too large to hold an exact integer. A Discord
// ID stored in a float64 has already lost its low digits, and would otherwise be
// sent to Sesh as the wrong (but valid-looking) ID.
func prepareSeshFloat(value float64) (any, error) {
	if math.Abs(value) > maxSeshSafeInteger {
		return nil, errors.New("a number in the Sesh request is too large to be exact; pass Discord IDs as strings or integers, not floats")
	}
	return value, nil
}

// prepareSeshInput converts template values (sdict, cslice, ...) into plain
// maps and slices. A time.Duration (for example from toDuration) is converted
// to seconds, so "duration" (toDuration "2h") behaves like "duration" 7200
// instead of being read as 7.2e12 "seconds".
func prepareSeshInput(value any, depth int) (any, error) {
	if depth > maxSeshInputDepth {
		return nil, errors.New("createSeshEvent arguments are nested too deeply (or contain a cycle)")
	}
	switch typed := value.(type) {
	case nil, string, bool, json.Number, time.Time, *time.Time:
		return value, nil
	case time.Duration:
		return typed.Seconds(), nil
	case float32:
		return prepareSeshFloat(float64(typed))
	case float64:
		return prepareSeshFloat(typed)
	}

	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return value, nil
		}
		out := make(map[string]any, rv.Len())
		for _, key := range rv.MapKeys() {
			converted, err := prepareSeshInput(rv.MapIndex(key).Interface(), depth+1)
			if err != nil {
				return nil, err
			}
			out[key.String()] = converted
		}
		return out, nil
	case reflect.Slice, reflect.Array:
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			return value, nil
		}
		out := make([]any, rv.Len())
		for i := range out {
			converted, err := prepareSeshInput(rv.Index(i).Interface(), depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = converted
		}
		return out, nil
	}
	return value, nil
}

func normalizeSeshCreateEventArguments(args map[string]any) error {
	// The custom-command interface is in seconds; the Sesh wire fields are in
	// milliseconds. Convert only here, at the HTTP boundary.
	if _, exists := args["rsvp_lock_before_ms"]; exists {
		return errors.New("use rsvp_lock_before in seconds; rsvp_lock_before_ms is an API-only field")
	}
	if _, exists := args["server_reminders"]; exists {
		return errors.New("use custom_notifications (with fire_before in seconds); server_reminders is an API-only field")
	}

	if rawRSVPLock, exists := args["rsvp_lock_before"]; exists {
		milliseconds, err := secondsToMilliseconds(rawRSVPLock, "rsvp_lock_before", false)
		if err != nil {
			return err
		}
		args["rsvp_lock_before_ms"] = milliseconds
		delete(args, "rsvp_lock_before")
	}

	// Sesh's API field is named duration and expects milliseconds.
	if rawDuration, exists := args["duration"]; exists {
		milliseconds, err := secondsToMilliseconds(rawDuration, "duration", true)
		if err != nil {
			return err
		}
		args["duration"] = milliseconds
	}

	if err := normalizeSeshIDFields(args); err != nil {
		return err
	}

	// Present the friendlier custom_notifications shape to YAGPDB users and
	// translate it into the API's server_reminders field.
	if rawNotifications, exists := args["custom_notifications"]; exists {
		delete(args, "custom_notifications")
		if rawNotifications != nil {
			reminders, err := normalizeSeshCustomNotifications(rawNotifications)
			if err != nil {
				return err
			}
			args["server_reminders"] = reminders
		}
	}

	// Sesh creates the native Discord scheduled event when native_event_data is
	// present. mirror_to_native_event is a command-facing switch, not an API key.
	mirrorNative := false
	if rawMirror, exists := args["mirror_to_native_event"]; exists {
		value, ok := rawMirror.(bool)
		if !ok {
			return errors.New("mirror_to_native_event must be a boolean")
		}
		mirrorNative = value
		delete(args, "mirror_to_native_event")
	}
	if mirrorNative {
		native, err := normalizeSeshNativeEventData(args["native_event_data"])
		if err != nil {
			return err
		}
		args["native_event_data"] = native
	} else {
		delete(args, "native_event_data")
	}
	return nil
}

// seshID accepts a Discord ID given as a string or as an integer (YAGPDB
// exposes IDs such as .Channel.ID as int64) and returns it as a string, which
// is what the Sesh API requires.
func seshID(value any, field string) (string, error) {
	var text string
	switch typed := value.(type) {
	case string:
		text = strings.TrimSpace(typed)
	case json.Number:
		text = typed.String()
	default:
		return "", fmt.Errorf("%s must be a Discord ID (a string or an integer)", field)
	}
	if !seshDiscordIDRE.MatchString(text) {
		return "", fmt.Errorf("%s must be a Discord ID made of digits only", field)
	}
	return text, nil
}

func seshIDList(value any, field string, maxItems int) ([]any, error) {
	list, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be a list (cslice) of Discord IDs", field)
	}
	if maxItems > 0 && len(list) > maxItems {
		return nil, fmt.Errorf("%s supports a maximum of %d IDs", field, maxItems)
	}
	out := make([]any, 0, len(list))
	for i, item := range list {
		id, err := seshID(item, fmt.Sprintf("%s[%d]", field, i))
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

// normalizeSeshIDFields converts every Discord-ID field of the create request
// to the string form the API expects.
func normalizeSeshIDFields(args map[string]any) error {
	if raw, exists := args["channel_id"]; exists {
		id, err := seshID(raw, "channel_id")
		if err != nil {
			return err
		}
		args["channel_id"] = id
	}
	for field, maxItems := range map[string]int{"eligible_role_ids": 0, "forum_tag_ids": maxSeshForumTags} {
		raw, exists := args[field]
		if !exists {
			continue
		}
		list, err := seshIDList(raw, field, maxItems)
		if err != nil {
			return err
		}
		args[field] = list
	}
	for _, field := range []string{"on_create_mentions", "on_start_mentions"} {
		raw, exists := args[field]
		if !exists {
			continue
		}
		if raw == nil {
			delete(args, field)
			continue
		}
		mentions, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("%s must be an sdict with user_ids and/or role_ids", field)
		}
		for key, value := range mentions {
			if key != "user_ids" && key != "role_ids" {
				return fmt.Errorf("unsupported %s field %q", field, key)
			}
			list, err := seshIDList(value, field+"."+key, 0)
			if err != nil {
				return err
			}
			mentions[key] = list
		}
	}
	if raw, exists := args["attendee_role_data"]; exists {
		data, ok := raw.(map[string]any)
		if !ok {
			return errors.New("attendee_role_data must be an sdict with role_ids")
		}
		rawRoles, ok := data["role_ids"]
		if !ok {
			return errors.New("attendee_role_data.role_ids is required")
		}
		list, err := seshIDList(rawRoles, "attendee_role_data.role_ids", 0)
		if err != nil {
			return err
		}
		data["role_ids"] = list
	}
	return nil
}

func optionalSeshString(source map[string]any, key, field string, maxRunes int) (string, error) {
	raw, exists := source[key]
	if !exists || raw == nil {
		return "", nil
	}
	text, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", field)
	}
	if utf8.RuneCountInString(text) > maxRunes {
		return "", fmt.Errorf("%s cannot exceed %d characters", field, maxRunes)
	}
	return text, nil
}

func normalizeSeshCustomNotifications(input any) ([]any, error) {
	notifications, ok := input.([]any)
	if !ok {
		return nil, errors.New("custom_notifications must be a slice of sdict objects")
	}
	if len(notifications) > maxSeshNotifications {
		return nil, fmt.Errorf("custom_notifications supports a maximum of %d notifications", maxSeshNotifications)
	}

	allowedFields := map[string]struct{}{
		"fire_before":   {}, // Seconds before the event starts.
		"message_title": {}, "message_description": {},
		"user_mention_ids": {}, "role_mention_ids": {}, "desired_channel_id": {},
	}

	result := make([]any, 0, len(notifications))
	for index, rawNotification := range notifications {
		prefix := fmt.Sprintf("custom_notifications[%d]", index)
		notification, ok := rawNotification.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s must be an sdict/object", prefix)
		}
		for key := range notification {
			if _, ok := allowedFields[key]; !ok {
				return nil, fmt.Errorf("unsupported %s field %q", prefix, key)
			}
		}

		rawFireBefore, exists := notification["fire_before"]
		if !exists {
			return nil, fmt.Errorf("%s is missing fire_before (seconds)", prefix)
		}
		fireBeforeMS, err := secondsToMilliseconds(rawFireBefore, prefix+".fire_before", false)
		if err != nil {
			return nil, err
		}

		title, err := optionalSeshString(notification, "message_title", prefix+".message_title", maxSeshNotificationTitle)
		if err != nil {
			return nil, err
		}
		description, err := optionalSeshString(notification, "message_description", prefix+".message_description", maxSeshNotificationDescription)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(title) == "" && strings.TrimSpace(description) == "" {
			return nil, fmt.Errorf("%s must have a message_title or message_description", prefix)
		}

		reminder := map[string]any{"fire_before_ms": fireBeforeMS}
		if title != "" {
			reminder["message_title"] = title
		}
		if description != "" {
			reminder["message_description"] = description
		}
		for _, key := range []string{"user_mention_ids", "role_mention_ids"} {
			if raw, exists := notification[key]; exists && raw != nil {
				list, err := seshIDList(raw, prefix+"."+key, 0)
				if err != nil {
					return nil, err
				}
				reminder[key] = list
			}
		}
		if raw, exists := notification["desired_channel_id"]; exists && raw != nil && raw != "" {
			id, err := seshID(raw, prefix+".desired_channel_id")
			if err != nil {
				return nil, err
			}
			reminder["desired_channel_id"] = id
		}
		result = append(result, reminder)
	}
	return result, nil
}

// normalizeSeshNativeEventData validates native_event_data against the API
// schema: location.type is required and must be one of the documented values.
func normalizeSeshNativeEventData(raw any) (map[string]any, error) {
	if raw == nil {
		return nil, errors.New("native_event_data is required when mirror_to_native_event is true")
	}
	native, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("native_event_data must be an sdict/object")
	}
	for key := range native {
		switch key {
		case "location", "custom_description", "image_url":
		default:
			return nil, fmt.Errorf("unsupported native_event_data field %q", key)
		}
	}

	rawLocation, exists := native["location"]
	if !exists || rawLocation == nil {
		return nil, errors.New("native_event_data.location is required (an sdict with a type)")
	}
	location, ok := rawLocation.(map[string]any)
	if !ok {
		return nil, errors.New("native_event_data.location must be an sdict/object")
	}
	for key := range location {
		if key != "type" && key != "value" {
			return nil, fmt.Errorf("unsupported native_event_data.location field %q", key)
		}
	}
	locationType, ok := location["type"].(string)
	if !ok {
		return nil, errors.New("native_event_data.location.type is required (event_link, voice_channel, stage_channel or elsewhere)")
	}
	if _, ok := seshNativeLocationTypes[locationType]; !ok {
		return nil, fmt.Errorf("native_event_data.location.type %q is not supported; use event_link, voice_channel, stage_channel or elsewhere", locationType)
	}

	switch locationType {
	case "voice_channel", "stage_channel":
		rawValue, exists := location["value"]
		if !exists || rawValue == nil {
			return nil, fmt.Errorf("native_event_data.location.value (the channel ID) is required for %s", locationType)
		}
		id, err := seshID(rawValue, "native_event_data.location.value")
		if err != nil {
			return nil, err
		}
		location["value"] = id
	case "elsewhere":
		value, ok := location["value"].(string)
		if !ok || strings.TrimSpace(value) == "" {
			return nil, errors.New("native_event_data.location.value (the location text) is required for elsewhere")
		}
	case "event_link":
		if rawValue, exists := location["value"]; exists && rawValue != nil {
			if _, ok := rawValue.(string); !ok {
				return nil, errors.New("native_event_data.location.value must be a string")
			}
		}
	}

	if _, err := optionalSeshString(native, "custom_description", "native_event_data.custom_description", maxSeshNativeDescription); err != nil {
		return nil, err
	}
	if raw, exists := native["image_url"]; exists && raw != nil {
		text, ok := raw.(string)
		if !ok {
			return nil, errors.New("native_event_data.image_url must be a string")
		}
		parsed, err := url.Parse(text)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return nil, errors.New("native_event_data.image_url must be an absolute http(s) URL")
		}
	}
	return native, nil
}

// secondsToMilliseconds converts a command-facing number of seconds to the
// integer milliseconds Sesh expects, rounding to the nearest millisecond.
func secondsToMilliseconds(value any, field string, mustBePositive bool) (int64, error) {
	seconds, ok := numberAsFloat64(value)
	if !ok || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0, fmt.Errorf("%s must be a number of seconds", field)
	}
	if seconds < 0 {
		return 0, fmt.Errorf("%s cannot be negative", field)
	}
	milliseconds := math.Round(seconds * 1000)
	if milliseconds > maxSeshSafeInteger {
		return 0, fmt.Errorf("%s is too large", field)
	}
	if mustBePositive && milliseconds <= 0 {
		return 0, fmt.Errorf("%s must be greater than zero seconds", field)
	}
	return int64(milliseconds), nil
}

func numberAsFloat64(value any) (float64, bool) {
	switch number := value.(type) {
	case json.Number:
		parsed, err := number.Float64()
		return parsed, err == nil
	case float64:
		return number, true
	default:
		return 0, false
	}
}

// formatSeshPlaceholder converts a placeholder name such as EventName or
// DT_Time into the literal token $EventName or $DT_Time. A leading '$' is
// accepted for convenience. The token is intentionally not expanded here;
// Sesh expands it when the notification is delivered.
func formatSeshPlaceholder(name string) (string, error) {
	name = strings.TrimPrefix(strings.TrimSpace(name), "$")
	if !seshPlaceholderNameRE.MatchString(name) {
		return "", fmt.Errorf("invalid Sesh placeholder name %q", name)
	}
	return "$" + name, nil
}

// ---------------------------------------------------------------------------
// Templates
// ---------------------------------------------------------------------------

// seshTemplatesRoot returns the directory that holds the template files, one
// <guild ID>_<name>.json file per template. SESH_TEMPLATES_DIR wins. Otherwise
// the default location is looked up relative to the working directory and then
// relative to the executable (the Docker image runs /app/yagpdb with /app as
// the working directory).
func seshTemplatesRoot() string {
	if dir := strings.TrimSpace(os.Getenv(seshTemplatesDirEnv)); dir != "" {
		return dir
	}
	candidates := []string{seshDefaultTemplatesDirectory}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), seshDefaultTemplatesDirectory))
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
	}
	return candidates[0]
}

func loadSeshEventTemplate(guildID int64, templateName string) (map[string]any, error) {
	if guildID <= 0 {
		return nil, errors.New("cannot load a Sesh template without a valid guild ID")
	}
	templateName = strings.TrimSpace(templateName)
	if !seshTemplateNameRE.MatchString(templateName) {
		return nil, fmt.Errorf("invalid Sesh template name %q; use camelCase: 1-64 letters and numbers, starting with a lowercase letter", templateName)
	}

	root := seshTemplatesRoot()
	path := filepath.Join(root, strconv.FormatInt(guildID, 10)+"_"+templateName+".json")
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if _, statErr := os.Stat(root); statErr != nil {
				logger.WithField("guild", guildID).Errorf("Sesh templates directory %q is not available: %v (set %s or mount the templates there)", root, statErr, seshTemplatesDirEnv)
				return nil, errors.New("Sesh templates are not available on this bot host; ask the bot owner to set them up")
			}
			return nil, fmt.Errorf("Sesh template %q was not found for this server", templateName)
		}
		logger.WithField("guild", guildID).Errorf("could not open Sesh template %q: %v", path, err)
		return nil, fmt.Errorf("could not read Sesh template %q", templateName)
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxSeshTemplateSize+1))
	if err != nil {
		logger.WithField("guild", guildID).Errorf("could not read Sesh template %q: %v", path, err)
		return nil, fmt.Errorf("could not read Sesh template %q", templateName)
	}
	if len(data) > maxSeshTemplateSize {
		return nil, fmt.Errorf("Sesh template %q exceeds %d bytes", templateName, maxSeshTemplateSize)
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
		return nil, errors.New(errorMessage)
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

// mergeSeshMaps recursively merges overrides into destination. Maps are merged
// key by key; every other value type (including slices) is replaced.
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

// toTemplateValue converts decoded JSON into types that behave naturally in
// YAGPDB templates: objects become sdicts, arrays become cslices and numbers
// become int64/float64 instead of json.Number.
func toTemplateValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(templates.SDict, len(typed))
		for key, item := range typed {
			out[key] = toTemplateValue(item)
		}
		return out
	case []any:
		out := make(templates.Slice, len(typed))
		for i, item := range typed {
			out[i] = toTemplateValue(item)
		}
		return out
	case json.Number:
		if i, err := typed.Int64(); err == nil {
			return i
		}
		if f, err := typed.Float64(); err == nil {
			return f
		}
		return typed.String()
	default:
		return value
	}
}

// ---------------------------------------------------------------------------
// HTTP
// ---------------------------------------------------------------------------

type seshHTTPResult struct {
	status int
	header http.Header
	body   []byte
}

// seshTransportError marks failures after the request may have been sent.
type seshTransportError struct{ err error }

func (e *seshTransportError) Error() string { return e.err.Error() }
func (e *seshTransportError) Unwrap() error { return e.err }

func postSeshCreateEvent(reqCtx context.Context, client *http.Client, endpoint, token string, body []byte) (map[string]any, error) {
	result, err := doSeshRequest(reqCtx, client, http.MethodPost, endpoint, token, body)
	if err != nil {
		var transportErr *seshTransportError
		if errors.As(err, &transportErr) {
			// Never retry automatically; tell the author instead.
			return nil, fmt.Errorf("%w; the event may still have been created, so check the channel before trying again", err)
		}
		return nil, err
	}
	if result.status < http.StatusOK || result.status >= http.StatusMultipleChoices {
		return nil, seshAPIResponseError(result)
	}

	var envelope struct {
		Data map[string]any `json:"data"`
	}
	decoder := json.NewDecoder(bytes.NewReader(result.body))
	decoder.UseNumber()
	if err := decoder.Decode(&envelope); err != nil {
		return nil, fmt.Errorf("could not decode Sesh API response (HTTP %d); the event may still have been created: %w", result.status, err)
	}
	if envelope.Data == nil {
		return nil, fmt.Errorf("Sesh API returned HTTP %d without a data object; the event may still have been created", result.status)
	}
	return envelope.Data, nil
}

func deleteSeshEventRequest(reqCtx context.Context, client *http.Client, endpoint, token string) error {
	result, err := doSeshRequest(reqCtx, client, http.MethodDelete, endpoint, token, nil)
	if err != nil {
		return err
	}
	if result.status < http.StatusOK || result.status >= http.StatusMultipleChoices {
		return seshAPIResponseError(result)
	}
	return nil
}

func doSeshRequest(reqCtx context.Context, client *http.Client, method, endpoint, token string, body []byte) (*seshHTTPResult, error) {
	if reqCtx == nil {
		reqCtx = context.Background()
	}
	requestCtx, cancel := context.WithTimeout(reqCtx, seshRequestTimeout)
	defer cancel()

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(requestCtx, method, endpoint, reader)
	if err != nil {
		return nil, errors.New("could not create Sesh API request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, &seshTransportError{errors.New("Sesh API request timed out")}
		}
		return nil, &seshTransportError{errors.New("Sesh API request failed (network error)")}
	}
	defer resp.Body.Close()

	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, maxSeshResponseSize+1))
	if err != nil {
		return nil, &seshTransportError{errors.New("could not read Sesh API response")}
	}
	if len(responseBody) > maxSeshResponseSize {
		return nil, &seshTransportError{fmt.Errorf("Sesh API response exceeded %d bytes", maxSeshResponseSize)}
	}
	return &seshHTTPResult{status: resp.StatusCode, header: resp.Header, body: responseBody}, nil
}

func seshAPIResponseError(result *seshHTTPResult) error {
	if result.status == http.StatusTooManyRequests {
		if wait, ok := seshRetryAfterSeconds(result.header); ok {
			return fmt.Errorf("Sesh rate limit reached (HTTP 429); try again in %d seconds", wait)
		}
		return errors.New("Sesh rate limit reached (HTTP 429); try again shortly")
	}

	var apiError struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(result.body, &apiError) == nil && apiError.Error.Message != "" {
		message := apiError.Error.Message
		if runes := []rune(message); len(runes) > maxSeshErrorMessage {
			message = string(runes[:maxSeshErrorMessage]) + "…"
		}
		if apiError.Error.Code != "" {
			return fmt.Errorf("Sesh API error %s: %s", apiError.Error.Code, message)
		}
		return fmt.Errorf("Sesh API error: %s", message)
	}
	return fmt.Errorf("Sesh API returned HTTP %d", result.status)
}

// seshRetryAfterSeconds reads Retry-After (seconds) or, failing that, Sesh's
// X-RateLimit-Reset header, which the API documents as "seconds until reset".
func seshRetryAfterSeconds(header http.Header) (int, bool) {
	for _, name := range []string{"Retry-After", "X-RateLimit-Reset"} {
		raw := strings.TrimSpace(header.Get(name))
		if raw == "" {
			continue
		}
		if seconds, err := strconv.ParseFloat(raw, 64); err == nil && seconds >= 0 && seconds < 86400 {
			return ceilSeconds(time.Duration(seconds * float64(time.Second))), true
		}
	}
	return 0, false
}

// ---------------------------------------------------------------------------
// Message IDs and links
// ---------------------------------------------------------------------------

func parseSeshEventMessageID(input any, guildID int64) (string, error) {
	var value string
	switch typed := input.(type) {
	case string:
		value = typed
	case json.Number:
		value = typed.String()
	case int:
		value = strconv.Itoa(typed)
	case int32:
		value = strconv.FormatInt(int64(typed), 10)
	case int64:
		value = strconv.FormatInt(typed, 10)
	case uint:
		value = strconv.FormatUint(uint64(typed), 10)
	case uint64:
		value = strconv.FormatUint(typed, 10)
	default:
		return "", errors.New("deleteSeshEvent expects a Discord message ID or message link")
	}
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "<")
	value = strings.TrimSuffix(value, ">")
	if value == "" {
		return "", errors.New("deleteSeshEvent message ID/link cannot be empty")
	}

	if strings.Contains(value, "://") || strings.HasPrefix(value, "discord.com/") || strings.HasPrefix(value, "www.discord.com/") || strings.HasPrefix(value, "discordapp.com/") {
		if !strings.Contains(value, "://") {
			value = "https://" + value
		}
		parsed, err := url.Parse(value)
		if err != nil {
			return "", errors.New("invalid Discord message link")
		}
		switch strings.ToLower(parsed.Hostname()) {
		case "discord.com", "www.discord.com", "discordapp.com", "www.discordapp.com", "canary.discord.com", "ptb.discord.com":
		default:
			return "", errors.New("deleteSeshEvent only accepts Discord message links")
		}
		parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
		if len(parts) != 4 || parts[0] != "channels" {
			return "", errors.New("Discord message link must have the form https://discord.com/channels/GUILD_ID/CHANNEL_ID/MESSAGE_ID")
		}
		if parts[1] != strconv.FormatInt(guildID, 10) {
			return "", fmt.Errorf("Discord message link belongs to guild %s, not the current guild %d", parts[1], guildID)
		}
		value = parts[3]
	}

	if !seshDiscordIDRE.MatchString(value) {
		return "", fmt.Errorf("%q is not a valid Discord message ID or supported message link", value)
	}
	return value, nil
}

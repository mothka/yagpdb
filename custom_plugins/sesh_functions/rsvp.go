package sesh_functions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/botlabs-gg/yagpdb/v2/common/templates"
)

// addSeshRSVP signs a user up for one of an event's RSVP options. The event is
// given as a message ID or link, the option by its emoji.
func addSeshRSVP(reqCtx context.Context, guildID int64, messageIDOrLink, userID any, emoji string) (templates.SDict, error) {
	fail := func(err error) (templates.SDict, error) {
		return nil, logSeshError(guildID, "rsvp", err)
	}

	messageID, err := parseSeshEventMessageID(messageIDOrLink, guildID)
	if err != nil {
		return fail(err)
	}

	// Template IDs are integers; seshID wants a string or a json.Number.
	// prepareSeshInput rejects floats too large to hold an ID exactly.
	prepared, err := prepareSeshInput(userID, 0)
	if err != nil {
		return fail(err)
	}
	encoded, err := json.Marshal(prepared)
	if err != nil {
		return fail(errors.New("addSeshRSVP user ID must be a Discord ID"))
	}
	var decoded any
	decoder := json.NewDecoder(strings.NewReader(string(encoded)))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		return fail(errors.New("addSeshRSVP user ID must be a Discord ID"))
	}
	user, err := seshID(decoded, "addSeshRSVP user ID")
	if err != nil {
		return fail(err)
	}

	emoji = strings.TrimSpace(emoji)
	if emoji == "" {
		return fail(errors.New("addSeshRSVP needs the emoji of an RSVP option"))
	}
	body, err := json.Marshal(map[string]string{"user_id": user, "option_emoji": emoji})
	if err != nil {
		return fail(err)
	}

	token, err := seshTokenForGuild(guildID)
	if err != nil {
		return fail(err)
	}
	if err := takeSeshRequestSlot(guildID); err != nil {
		return fail(err)
	}

	endpoint := seshAPIBaseURL + "/events/" + url.PathEscape(messageID) + "/rsvps"
	result, err := doSeshRequest(reqCtx, seshHTTPClient, http.MethodPost, endpoint, token, body)
	if err != nil {
		var transportErr *seshTransportError
		if errors.As(err, &transportErr) {
			return fail(fmt.Errorf("%w; the RSVP may still have been added", err))
		}
		return fail(err)
	}
	if result.status < http.StatusOK || result.status >= http.StatusMultipleChoices {
		return fail(seshAPIResponseError(result))
	}

	var envelope struct {
		Data map[string]any `json:"data"`
	}
	decoder = json.NewDecoder(strings.NewReader(string(result.body)))
	decoder.UseNumber()
	if err := decoder.Decode(&envelope); err != nil || envelope.Data == nil {
		return fail(fmt.Errorf("could not decode Sesh API response (HTTP %d); the RSVP may still have been added", result.status))
	}
	data, _ := toTemplateValue(envelope.Data).(templates.SDict)
	return data, nil
}

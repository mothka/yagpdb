package sesh_functions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/botlabs-gg/yagpdb/v2/common"
	"github.com/botlabs-gg/yagpdb/v2/common/templates"
)

const (
	seshListPageSize = 100 // the API maximum
	seshMaxListPages = 10

	seshStatusUpcoming  = "upcoming"
	seshStatusCompleted = "completed"
	seshStatusAll       = "all"
)

type seshListOptions struct {
	status      string
	channelID   string
	title       *regexp.Regexp
	startAfter  time.Time
	startBefore time.Time
}

type seshEventPage struct {
	Data       []map[string]any `json:"data"`
	Pagination struct {
		HasMore bool `json:"has_more"`
	} `json:"pagination"`
}

// parseSeshListOptions reads the optional sdict given to listSeshEvents.
func parseSeshListOptions(input []any) (seshListOptions, error) {
	options := seshListOptions{status: seshStatusUpcoming}
	if len(input) == 0 {
		return options, nil
	}
	const notObject = "listSeshEvents takes at most one sdict of filters"
	if len(input) > 1 {
		return options, errors.New(notObject)
	}
	prepared, err := prepareSeshInput(input[0], 0)
	if err != nil {
		return options, err
	}
	encoded, err := json.Marshal(prepared)
	if err != nil {
		return options, errors.New(notObject)
	}
	args, err := decodeJSONObject(encoded, notObject)
	if err != nil {
		return options, errors.New(notObject)
	}

	for key, value := range args {
		if key == "channel_id" {
			if options.channelID, err = seshID(value, key); err != nil {
				return options, err
			}
			continue
		}
		text, ok := value.(string)
		if !ok {
			return options, fmt.Errorf("listSeshEvents filter %q has the wrong type", key)
		}
		switch key {
		case "status":
			if text != seshStatusUpcoming && text != seshStatusCompleted && text != seshStatusAll {
				return options, errors.New(`listSeshEvents "status" must be upcoming, completed or all`)
			}
			options.status = text
		case "title_regex":
			// The same compiler and complexity limit that reFind uses.
			options.title, _, err = common.CompileUserRegex(text, common.MaxTemplateRegexProgramSize)
		case "start_after":
			options.startAfter, err = time.Parse(time.RFC3339, text)
		case "start_before":
			options.startBefore, err = time.Parse(time.RFC3339, text)
		default:
			return options, fmt.Errorf("unsupported listSeshEvents filter %q", key)
		}
		if err != nil {
			return options, fmt.Errorf("listSeshEvents %q: %w", key, err)
		}
	}
	return options, nil
}

// listSeshEvents returns the server's events that have a Discord message,
// earliest first. Only upcoming events are returned unless "status" says otherwise.
func listSeshEvents(reqCtx context.Context, guildID int64, input ...any) (templates.Slice, error) {
	fail := func(err error) (templates.Slice, error) {
		return nil, logSeshError(guildID, "list", err)
	}

	options, err := parseSeshListOptions(input)
	if err != nil {
		return fail(err)
	}
	token, err := seshTokenForGuild(guildID)
	if err != nil {
		return fail(err)
	}

	// Let Sesh narrow by start time; everything else is filtered here.
	now := time.Now()
	after, before := options.startAfter, options.startBefore
	switch options.status {
	case seshStatusUpcoming:
		if after.Before(now) {
			after = now
		}
	case seshStatusCompleted:
		if before.IsZero() || before.After(now) {
			before = now
		}
	}
	query := url.Values{"limit": {strconv.Itoa(seshListPageSize)}}
	if !after.IsZero() {
		query.Set("start_after", after.UTC().Format(time.RFC3339))
	}
	if !before.IsZero() {
		query.Set("start_before", before.UTC().Format(time.RFC3339))
	}

	type listed struct {
		start time.Time
		event templates.SDict
	}
	var found []listed
	seen := make(map[string]bool)
	offset := 0

	for page := 0; ; page++ {
		if page == seshMaxListPages {
			return fail(fmt.Errorf("more than %d Sesh events match; narrow the list with start_after or start_before", seshListPageSize*seshMaxListPages))
		}
		// Each page is one request against the guild's budget.
		if err := takeSeshRequestSlot(guildID); err != nil {
			return fail(err)
		}
		query.Set("offset", strconv.Itoa(offset))
		result, err := getSeshEventPage(reqCtx, seshAPIBaseURL+"/events?"+query.Encode(), token)
		if err != nil {
			return fail(err)
		}

		for _, raw := range result.Data {
			id, _ := raw["id"].(string)
			channelID, _ := raw["channel_id"].(string)
			// Web-only events have no channel, so there is no message to link to.
			if id == "" || channelID == "" || seen[id] {
				continue
			}
			seen[id] = true

			name, _ := raw["name"].(string)
			if options.channelID != "" && channelID != options.channelID {
				continue
			}
			if options.title != nil && !options.title.MatchString(name) {
				continue
			}

			startText, _ := raw["start_time"].(string)
			start, err := time.Parse(time.RFC3339, startText)
			if err != nil {
				return fail(fmt.Errorf("Sesh returned an invalid start_time for event %s", id))
			}
			// Sesh's default length is one hour.
			end := start.Add(time.Hour)
			endText, _ := raw["end_time"].(string)
			if parsed, err := time.Parse(time.RFC3339, endText); err == nil {
				end = parsed
			}
			if options.status == seshStatusCompleted && end.After(now) {
				continue
			}
			if options.status == seshStatusUpcoming && start.Before(now) {
				continue
			}

			event, _ := toTemplateValue(raw).(templates.SDict)
			event["title"] = name
			event["link"] = fmt.Sprintf("https://discord.com/channels/%d/%s/%s", guildID, channelID, id)
			event["start_time"] = start
			event["end_time"] = end
			found = append(found, listed{start, event})
		}

		offset += len(result.Data)
		if !result.Pagination.HasMore || len(result.Data) == 0 {
			break
		}
	}

	slices.SortStableFunc(found, func(a, b listed) int { return a.start.Compare(b.start) })
	events := make(templates.Slice, len(found))
	for i, item := range found {
		events[i] = item.event
	}
	return events, nil
}

func getSeshEventPage(reqCtx context.Context, endpoint, token string) (*seshEventPage, error) {
	result, err := doSeshRequest(reqCtx, seshHTTPClient, http.MethodGet, endpoint, token, nil)
	if err != nil {
		return nil, err
	}
	if result.status < http.StatusOK || result.status >= http.StatusMultipleChoices {
		return nil, seshAPIResponseError(result)
	}

	var page seshEventPage
	decoder := json.NewDecoder(strings.NewReader(string(result.body)))
	decoder.UseNumber()
	if err := decoder.Decode(&page); err != nil || page.Data == nil {
		return nil, fmt.Errorf("could not decode Sesh API response (HTTP %d)", result.status)
	}
	return &page, nil
}

# Sesh custom-command functions for YAGPDB

Template functions:

- `createSeshEvent` – create a Sesh event from an `sdict`.
- `getSeshEvent` – get one event.
- `listSeshEvents` – list events with links to their RSVP messages.
- `updateSeshEvent` – change some values of an event.
- `editSeshEvent` – overwrite an event.
- `deleteSeshEvent` – delete an event.
- `addSeshRSVP` – RSVP a user to an event.

Plus `.SeshUser` and the `watchSesh` trigger (see below).

Sesh posts, edits and deletes the event messages. YAGPDB only calls the Sesh API.

## Layout

```text
custom_plugins/
  registry.go
  naturaltime/
  sesh_functions/
    sesh.go      # create, delete, shared helpers
    list.go      # list
    event.go     # get, update, edit
    rsvp.go      # RSVP
  sesh_watch/
    sesh_watch.go  # watchSesh trigger
    seshuser.go    # .SeshUser
```

`cmd/yagpdb/custom_plugins.go` keeps calling `custom_plugins.RegisterPlugins()`.

## Configuration

Set these in the YAGPDB process environment (`app.env` for Docker):

```sh
SESH_API_TOKEN_123456789012345678='sesh_g123456789012345678_your_secret_token'
SESH_BOT_ID='123456'
```

- The API needs Sesh Pro. `SESH_API_TOKEN` is a fallback for a single server.
  The token's guild ID must match the current guild.
- `SESH_BOT_ID` is used by `watchSesh` and `.SeshUser`.

Authors only see a generic "Sesh is not configured" error; details go to the
bot log. Never put tokens in custom commands.

## `.SeshUser`

Sesh's user object, like `.BotUser`: `{{ .SeshUser.ID }}`,
`{{ .SeshUser.Username }}`, `{{ .SeshUser.Mention }}`.

```gotemplate
{{ if eq .User.ID .SeshUser.ID }}Sesh triggered this{{ end }}
```

It is nil if `SESH_BOT_ID` is unset or the user could not be fetched.

## Triggering commands from Sesh messages

A custom command with `{{/* watchSesh */}}` on its own line also triggers on
messages from the Sesh bot. It does not work when Sesh posts through a webhook.

## Event objects

`getSeshEvent`, `listSeshEvents`, `updateSeshEvent` and `editSeshEvent` return
Sesh's fields plus `title` and `link`; `start_time` and `end_time` are
`time.Time`. `createSeshEvent` returns Sesh's fields (times as strings) plus
`link`.

## `createSeshEvent`

```gotemplate
{{ $event := createSeshEvent (sdict
    "name" "Friday Game Night"
    "start_time" (parseNaturalTime "Friday at 8PM EST")
    "channel_id" .Channel.ID
    "duration" 7200
) }}
```

Required: `name` (max 256), `start_time` (ISO-8601 string or `time.Time`),
`channel_id`. Errors abort the template.

Optional: `description`, `end_time`, `duration`, `image_url`, `color`,
`location`, `timezone`, `rrule`, `repeat_timezone`, `exdates`, `rdates`,
`allow_maintain_repeat_rsvp`, `on_create_mentions`, `on_start_mentions`,
`rsvp_options`, `rsvp_lock_before`, `hide_attendees`, `eligible_role_ids`,
`attendee_role_data`, `thread_settings`, `forum_tag_ids`,
`custom_notifications`, `mirror_to_native_event`, `native_event_data`.
Unknown fields are rejected.

- IDs may be strings or integers, not floats.
- `duration` and `rsvp_lock_before` are in seconds; `(toDuration "2h")` works.
  If `end_time` is also given, `end_time` wins.

### Custom notifications

`custom_notifications` is a cslice of up to 5 sdicts:

| Field                 | Notes                            |
| --------------------- | -------------------------------- |
| `fire_before`         | Required. Seconds before start.  |
| `message_title`       | Max 256 characters.              |
| `message_description` | Max 2000 characters.             |
| `user_mention_ids`    | cslice of IDs.                   |
| `role_mention_ids`    | cslice of IDs.                   |
| `desired_channel_id`  | Omit to use the event's channel. |

A title or description is required.

```gotemplate
"custom_notifications" (cslice
    (sdict "fire_before" 3600 "message_title" "$EventName starts in one hour")
)
```

### Sesh placeholders

Write them inside quoted strings, e.g. `"$EventName at $DT_Time"`. Supported in
notifications, thread titles and native-event descriptions. Known:
`$EventName`, `$EventRSVPCounts`, `$DT_Weekday`, `$DT_DateLong`, `$DT_Time`,
`$DT_TimezoneShort`, `$TS_Duration`, `$DT_TimeRelative`. Unconfirmed:
`$DT_DayNum`, `$DT_MonthName`.

### Native Discord events

`native_event_data` is only sent when `mirror_to_native_event` is true.

```gotemplate
"mirror_to_native_event" true
"native_event_data" (sdict
    "location" (sdict "type" "voice_channel" "value" .Channel.ID)
    "custom_description" "Join the voice channel."
)
```

`location.type` is `event_link`, `voice_channel`, `stage_channel` or
`elsewhere`. `value` is a channel ID (voice/stage) or text (elsewhere).

## `getSeshEvent`

Returns an empty sdict if the event isn't found:

```gotemplate
{{ if $event }}{{ $event.title }}{{ else }}Event not found.{{ end }}
```

## `updateSeshEvent`

```gotemplate
{{ $event := updateSeshEvent $id (sdict "description" "New text") }}
```

Only the given values change; RSVPs and notifications are not sent, so Sesh
keeps them. Accepts `name`, `description`, `start_time`, `end_time`,
`duration`, `image_url`, `color`, `location`, `timezone`, `rrule`,
`repeat_timezone`, `hide_attendees`, `allow_maintain_repeat_rsvp`,
`rsvp_lock_before`.

Empty values are rejected. Lists and objects (notifications, RSVP options,
mentions, roles, native event, exdates, rdates) are rejected because Sesh
replaces them whole and the API can't return the old value to merge.

When moving `start_time`, also give `end_time` or `duration`. A new
`start_time` must be in the future.

## `editSeshEvent`

```gotemplate
{{ $event := editSeshEvent $id (sdict "name" "Game Night" "start_time" $start) }}
```

`name` and `start_time` are required. Takes the `updateSeshEvent` fields and the
list/object fields. **Anything not given is removed or reset**, including
description, location, image, color, repeat settings, mentions, role settings,
notifications and the native event. Without `end_time` or `duration` the end
time is cleared.

Kept when not given: channel, timezone, RSVP options and signups. Giving
`rsvp_options` replaces them and may affect signups. `channel_id`,
`on_create_mentions`, `thread_settings` and `forum_tag_ids` can't be changed.

## `listSeshEvents`

```gotemplate
{{ range listSeshEvents }}
[{{ .title }}]({{ .link }}) <t:{{ .start_time.Unix }}:F>
{{ end }}
{{ $past := listSeshEvents (sdict "status" "completed" "channel_id" .Channel.ID "title_regex" "(?i)game") }}
```

| Filter                        | Meaning                                     |
| ----------------------------- | ------------------------------------------- |
| `status`                      | `upcoming` (default), `completed` or `all`. |
| `channel_id`                  | Only events in this channel.                |
| `title_regex`                 | Same syntax as `reFind`.                    |
| `start_after`, `start_before` | `time.Time` or RFC 3339 string.             |

Events in progress appear only with `all`. Web-only events are left out. Each
100 events costs one request; more than 1,000 is an error.

## `addSeshRSVP`

```gotemplate
{{ $rsvp := addSeshRSVP $event.id .User.ID "✅" }}
```

The emoji must match an option on the event.

## `deleteSeshEvent`

```gotemplate
{{ $ok := deleteSeshEvent $event.id }}
```

Takes a message ID or a message link from the current server.

## Limits and errors

- 50 Sesh requests per minute per server, shared by all functions (per bot
  process). Each call also counts toward YAGPDB's generic API-call limit.
- Requests time out after 10 seconds and are not retried. After a timeout on a
  create, update or edit, check the event before running it again.
- API failures abort the template and are logged without tokens.
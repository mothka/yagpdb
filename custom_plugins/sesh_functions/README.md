# Sesh custom-command functions for YAGPDB

This package adds two YAGPDB custom-command template functions:

- `createSeshEvent`: create a Sesh event from an `sdict`, optionally applying a
  per-server JSON template.
- `deleteSeshEvent`: delete a Sesh event by Discord message ID or message link.

Sesh handles posting and deleting the event messages. YAGPDB only calls the Sesh
API; it does not send or delete Discord messages itself.

## Repository layout

```text
custom_plugins/
  registry.go
  naturaltime/                    # your existing plugin
  sesh_functions/
    sesh.go
    sesh_test.go
    templates/
      README.md
      SERVER_ID_HERE/
        weekly_game_night.json
```

The registry imports `sesh_functions` and calls `sesh_functions.RegisterPlugin()`.
Do not change `cmd/yagpdb/custom_plugins.go`; it should continue registering
`custom_plugins.RegisterPlugins()`.

## Configure API credentials

Sesh API access requires Sesh Pro. Create an API token in the Sesh dashboard and
configure it in the YAGPDB process environment. Prefer one token variable per
guild:

```sh
SESH_API_TOKEN_123456789012345678='sesh_g123456789012345678_your_secret_token'
```

`SESH_API_TOKEN` is also accepted as a fallback for a single-guild deployment.
The code checks that the token's embedded guild ID matches the current guild.
Never put API tokens in JSON templates, custom commands, or public source code.

## Named, per-server templates

Add a JSON file at:

```text
custom_plugins/sesh_functions/templates/GUILD_ID/TEMPLATE_NAME.json
```

Replace `GUILD_ID` with the numeric Discord server (guild) ID. The bundled
`templates/SERVER_ID_HERE/weekly_game_night.json` is an example; rename that
folder to your server ID and edit the example's channel IDs and event defaults.

Select a template by its filename, without `.json`, using the `template` key:

```gotemplate
{{ $start := parseNaturalTime "Friday at 8PM" }}
{{ $event := createSeshEvent (sdict
    "template" "weekly_game_night"
    "name" "Friday Game Night"
    "start_time" $start
    "channel_id" "123456789012345678"
) }}
{{/* $event.id is the Sesh event's Discord message ID. */}}
```

Template values are defaults. Values passed in the custom-command `sdict`
override template values. Nested objects such as `native_event_data` are merged
recursively; slices/arrays are replaced by the command value. If no `template`
key is provided, the function uses the supplied `sdict` directly.

The default template directory is relative to YAGPDB's current working
directory: `custom_plugins/sesh_functions/templates`. Set `SESH_TEMPLATES_DIR`
to override the root directory. The template is read from disk at call time, so
you can edit JSON files without rebuilding YAGPDB.

Template filenames may contain 1-64 ASCII letters, digits, underscores, or
hyphens. Path separators and traversal segments are rejected. Each guild has a
separate directory, and the active guild ID determines which directory is used.

## `createSeshEvent` arguments

The function takes one `sdict` and returns the Sesh API response's `data` object.
The `id` field of that object is the Discord message ID of the event.

Required fields:

- `name`: event title (1-256 characters).
- `start_time`: future ISO-8601 string or Go `time.Time` (for example, the return
  value of your existing `parseNaturalTime` function).
- `channel_id`: destination Discord channel ID.

Other event fields supported by Sesh's `POST /api/v1/events` endpoint include
`description`, `end_time`, `image_url`, `color`, `location`, `timezone`,
`rrule`, `repeat_timezone`, `exdates`, `rdates`, `allow_maintain_repeat_rsvp`,
`on_create_mentions`, `on_start_mentions`, `rsvp_options`, `rsvp_lock_before`,
`hide_attendees`, `eligible_role_ids`, `attendee_role_data`, `thread_settings`,
`forum_tag_ids`, and `server_reminders`. These API fields retain the names and
units documented by Sesh, unless noted below.

### Duration uses seconds in YAGPDB

Pass `duration` in seconds. The helper multiplies it by 1,000 before sending
the API request. For example:

```gotemplate
"duration" 7200
```

means two hours. You do not need to pass milliseconds. If both `end_time` and
`duration` are provided, Sesh documents that `end_time` takes precedence.

### RSVP lock uses seconds in YAGPDB

Use `rsvp_lock_before` in seconds. The helper converts it to Sesh's API-only
`rsvp_lock_before_ms` field before sending the request. For example:

```gotemplate
"rsvp_lock_before" 3600
```

locks RSVP changes one hour before the event. `0` means the lock time is the
event start. Do not supply `rsvp_lock_before_ms` directly; that is the wire
field used by Sesh, not the custom-command interface.

### Custom notifications

Use `custom_notifications` instead of the API's `server_reminders` field. It
accepts a slice of up to five sdicts. Each notification supports:

- `fire_before`: seconds before the event starts; converted to Sesh's
  `fire_before_ms` milliseconds field.
- `message_title`: optional title/heading.
- `message_description`: optional body text (Discord Markdown supported).
- `user_mention_ids`: optional Discord user IDs to mention.
- `role_mention_ids`: optional Discord role IDs to mention.
- `desired_channel_id`: optional destination channel; omit to use the event's
  channel.

At least one of `message_title` or `message_description` must be non-empty.
The helper converts the notifications to the API's `server_reminders` field.

Example:

```gotemplate
"custom_notifications" (cslice
    (sdict
        "fire_before" 3600
        "message_title" "Starting in one hour"
        "message_description" "The event starts soon."
        "role_mention_ids" (cslice "111111111111111111")
        "desired_channel_id" "222222222222222222"
    )
)
```

The uploaded Sesh API schema names this property `server_reminders` and
specifies `fire_before_ms`; the higher-level `custom_notifications` alias is
provided for ease of use. Do not supply both keys in the same request.

#### Sesh placeholders in notification text

Sesh expands its placeholder tokens when it sends the notification. In a
YAGPDB custom command, use the corresponding `sesh`-prefixed helper instead of
writing a `$` token directly. These helpers return the literal Sesh token; they
do not substitute the event data inside YAGPDB.

Convenience helpers currently included:

| YAGPDB helper | Literal Sesh placeholder |
|---|---|
| `seshEventName` | `$EventName` |
| `seshEventRSVPCounts` | `$EventRSVPCounts` |
| `seshDT_Weekday` | `$DT_Weekday` |
| `seshDT_DateLong` | `$DT_DateLong` |
| `seshDT_DayNum` | `$DT_DayNum` |
| `seshDT_MonthName` | `$DT_MonthName` |
| `seshDT_Time` | `$DT_Time` |
| `seshDT_TimezoneShort` | `$DT_TimezoneShort` |
| `seshDT_TimeRelative` | `$DT_TimeRelative` |
| `seshTS_Duration` | `$TS_Duration` |

For any other Sesh placeholder, use `seshPlaceholder` with the placeholder name
(without `$`). For example, `(seshPlaceholder "EventName")` returns
`$EventName`. This also lets you use newly added Sesh placeholders without
requiring another YAGPDB code update.

Example:

```gotemplate
"custom_notifications" (cslice
    (sdict
        "fire_before" 3600
        "message_title" (print seshEventName " starts in one hour")
        "message_description" (print "When: " seshDT_Weekday ", " seshDT_DateLong " at " seshDT_Time " " seshDT_TimezoneShort)
    )
)
```

The literal `$` tokens are sent inside `message_title` and
`message_description`; Sesh replaces them when it delivers the notification.
In a JSON template file, you can write the literal Sesh tokens directly as
ordinary JSON strings because YAGPDB does not parse that file as a template.

### Native Discord scheduled events

Set `mirror_to_native_event` to a boolean. It defaults to `false`.

When it is `true`, provide `native_event_data` as another sdict. This object is
passed to Sesh so Sesh can create the linked native Discord scheduled event.
When it is `false` or omitted, `native_event_data` is omitted from the API
request even if it exists in a template.

Example:

```gotemplate
"mirror_to_native_event" true
"native_event_data" (sdict
    "location" (sdict
        "type" "voice_channel"
        "value" "333333333333333333"
    )
    "custom_description" "Join the voice channel for this event."
    "image_url" "https://example.com/event-banner.png"
)
```

The API's `native_event_data.location.type` supports `event_link`,
`voice_channel`, `stage_channel`, and `elsewhere`. Use `value` for a voice or
stage channel ID, or for custom `elsewhere` text. The API requires the location
object whenever native-event mirroring is requested.

## `deleteSeshEvent` arguments

The function takes either:

1. A Discord message ID (recommended when your command already has the event
   ID), or
2. A standard Discord message link in the form
   `https://discord.com/channels/GUILD_ID/CHANNEL_ID/MESSAGE_ID`.

Examples:

```gotemplate
{{ $deleted := deleteSeshEvent "1234567890123456789" }}
```

```gotemplate
{{ $deleted := deleteSeshEvent "https://discord.com/channels/123/456/789" }}
```

The function returns `true` when Sesh confirms a successful 2xx deletion
response; API failures return a template error. When using a message link, the
helper checks that the guild ID in the link matches the current guild. A bare
message ID is simpler and is recommended when available: the guild-specific
API token scopes the request to that server.

The documented Sesh delete endpoint is `DELETE /api/v1/events/{id}`, where
`id` is the Discord event message ID. This is why a message ID is the natural
identifier; the URL is accepted only as a convenience and is reduced to that
same ID before the API call.

## API behavior and error handling

- Event creation calls `POST https://sesh.fyi/api/v1/events`.
- Event deletion calls `DELETE https://sesh.fyi/api/v1/events/{message ID}`.
- Both calls use Bearer-token authentication and a 15-second timeout.
- Request/response bodies are size-limited.
- API validation/authentication failures are returned as template errors with
  Sesh's error code/message when the response contains them.
- Event creation is not automatically retried, to avoid accidental duplicate
  events if a network failure happens after Sesh processes the request.

Sesh's API requires Sesh Pro. The provided API documentation says that Sesh
posts the event message in the selected channel; this package does not invoke
YAGPDB message-send functions.

# Sesh custom-command functions for YAGPDB

Four YAGPDB template functions:

- `createSeshEvent` – create a Sesh event from an `sdict`.
- `listSeshEvents` – list events with links to their RSVP messages.
- `deleteSeshEvent` – delete a Sesh event by Discord message ID or message link.
- `addSeshRSVP` – RSVP a user to an event.

Sesh posts and deletes the event messages. YAGPDB only calls the Sesh API.

## Layout

```text
custom_plugins/
  registry.go                     # calls sesh_functions.RegisterPlugin()
  naturaltime/
  sesh_functions/
    sesh.go
    sesh_test.go
    list.go
    list_test.go
    rsvp.go
    rsvp_test.go
    README.md
```

`cmd/yagpdb/custom_plugins.go` keeps calling `custom_plugins.RegisterPlugins()`.

## API credentials

Sesh API access requires Sesh Pro. Put the token in the YAGPDB process
environment (for Docker: `app.env`), one variable per guild:

```sh
SESH_API_TOKEN_123456789012345678='sesh_g123456789012345678_your_secret_token'
```

`SESH_API_TOKEN` is accepted as a fallback for a single-guild deployment. In
both cases the token's embedded guild ID must match the current guild, so one
server can never use another server's token. A guild-specific variable is never
overridden by the fallback.

Custom-command authors only see a generic "Sesh is not configured for this
server" error. The exact variable name and the reason are written to the bot's
log. Tokens and request bodies are never logged or put in error messages.
Never put tokens in templates or custom commands.

## Let certain custom commands be triggered by Sesh messages

Any custom command with `{{/* watchSesh */}}` on its own line will trigger on messages made from the Sesh bot.     
*Will not work when Sesh uses a webhook to post (by design).*

Add Sesh's bot ID to the process environment (`app.env` for Docker):

```sh
SESH_BOT_ID='123456'
```

## Request budget and error behaviour

- **50 Sesh requests per minute per guild** (creates, deletes, list pages and RSVPs together),
  enforced in memory by the bot process before anything is sent. Sesh's own
  write limit is 60 per minute; this stays below it. Rejected calls tell the
  author how many seconds to wait. Calls that fail validation do not use budget.
- Each custom-command execution also counts against YAGPDB's generic API-call
  budget (the same one `parseNaturalTime` uses).
- If Sesh answers HTTP 429 the error includes the wait time from
  `Retry-After` / `X-RateLimit-Reset`.
- Requests time out after 10 seconds. YAGPDB gives templates no cancellable
  context, so the timeout is the only bound on a call.
- Creates are never retried. After a timeout or network error the message says
  the event may still have been created; check the channel before running the
  command again.
- Redirects are not followed, and request and response sizes are limited.
- Failures are logged with the guild ID and operation.

## `createSeshEvent`

Takes one `sdict` and returns Sesh's `data` object as an sdict (numbers are
integers, nested objects are sdicts, arrays are cslices). `.id` is the Discord
message ID of the event. Errors abort the template.

```gotemplate
{{ $event := createSeshEvent (sdict
    "name" "Friday Game Night"
    "start_time" (parseNaturalTime "Friday at 8PM EST")
    "channel_id" .Channel.ID
    "duration" 7200
) }}
{{ $event.id }}
```

Required: `name` (max 256 characters), `start_time` (ISO-8601 string or
`time.Time`), `channel_id`.

Other fields follow Sesh's `POST /api/v1/events` schema and keep its names:
`description`, `end_time`, `image_url`, `color`, `location`, `timezone`, `rrule`,
`repeat_timezone`, `exdates`, `rdates`, `allow_maintain_repeat_rsvp`,
`on_create_mentions`, `on_start_mentions`, `rsvp_options`, `hide_attendees`,
`eligible_role_ids`, `attendee_role_data`, `thread_settings`, `forum_tag_ids`.
Unknown fields are rejected, so typos are reported instead of ignored.

### Discord IDs: integers or strings

Sesh wants IDs as strings, but YAGPDB values such as `.Channel.ID` and `.User.ID`
are integers. Both work: IDs are converted to strings for `channel_id`,
`eligible_role_ids`, `forum_tag_ids`, `on_create_mentions` / `on_start_mentions`
(`user_ids`, `role_ids`), `attendee_role_data.role_ids`, notification mention IDs,
`desired_channel_id` and `native_event_data.location.value` (voice/stage).
Values must be digits only. A float is rejected because floats cannot hold a
Discord ID exactly.

### Durations are seconds

Pass seconds; the plugin converts to milliseconds (rounded to the nearest ms).
A `time.Duration` such as `(toDuration "2h")` is also accepted.

- `duration` – seconds, must be greater than zero. Sent as the API's `duration`
  field in milliseconds. If `end_time` is also given, Sesh uses `end_time`.
- `rsvp_lock_before` – seconds, `0` locks at the start time. Sent as
  `rsvp_lock_before_ms`. Passing `rsvp_lock_before_ms` yourself is an error.

### Custom notifications

`custom_notifications` is a cslice of up to **5** sdicts, sent to Sesh as
`server_reminders`. Passing `server_reminders` directly is an error (it would
bypass these checks).

| Field                 | Notes                                                         |
| --------------------- | ------------------------------------------------------------- |
| `fire_before`         | Required. Seconds before the start; sent as `fire_before_ms`. |
| `message_title`       | Optional string, max 256 characters.                          |
| `message_description` | Optional string, max 2000 characters (Discord Markdown).      |
| `user_mention_ids`    | Optional cslice of IDs.                                       |
| `role_mention_ids`    | Optional cslice of IDs.                                       |
| `desired_channel_id`  | Optional ID; omit to use the event's channel.                 |

At least one of title or description must be non-empty. Sesh's manual also says
two notifications cannot fire in the same channel at the same time; Sesh enforces
that, so it is not pre-checked here.

```gotemplate
"custom_notifications" (cslice
    (sdict
        "fire_before" 3600
        "message_title" "$EventName starts in one hour"
        "message_description" "When: $DT_Weekday, $DT_DateLong at $DT_Time $DT_TimezoneShort"
        "role_mention_ids" (cslice 111111111111111111)
        "desired_channel_id" 222222222222222222
    )
)
```

### Sesh placeholders

To use a Sesh placeholder, write `$SeshPlaceholderName` literally inside a
quoted string. YAGPDB does not expand `$` inside strings, so the text reaches
Sesh unchanged, and Sesh fills it in when it delivers the message.

```gotemplate
"message_title" "$EventName starts soon"
{{ print "$EventName starts at $DT_Time" }}
```

Keep the quotes: an unquoted `$EventName` is read as a YAGPDB variable.

| Placeholder         | Source                           |
| ------------------- | -------------------------------- |
| `$EventName`        | confirmed                        |
| `$EventRSVPCounts`  | confirmed (Sesh Aug 2025 update) |
| `$DT_Weekday`       | confirmed                        |
| `$DT_DateLong`      | confirmed                        |
| `$DT_Time`          | confirmed                        |
| `$DT_TimezoneShort` | confirmed                        |
| `$TS_Duration`      | confirmed                        |
| `$DT_TimeRelative`  | supplied by the plugin owner     |
| `$DT_DayNum`        | **unconfirmed**                  |
| `$DT_MonthName`     | **unconfirmed**                  |

"Confirmed" means seen in Sesh's own material. The full table on
<https://sesh.fyi/manual/placeholders/> is rendered client-side and could not be
fetched, so this list may be incomplete.

Sesh supports placeholders in **notifications**, **event thread titles**
(`thread_settings.name`) and **native-event descriptions**
(`native_event_data.custom_description`).

### Native Discord scheduled events

`mirror_to_native_event` (boolean, default `false`) controls mirroring. When
`false` or omitted, `native_event_data` is not sent, even if a template has it.
When `true`, `native_event_data` is required and validated:

```gotemplate
"mirror_to_native_event" true
"native_event_data" (sdict
    "location" (sdict "type" "voice_channel" "value" .Channel.ID)
    "custom_description" "Join the voice channel for this event."
    "image_url" "https://example.com/event-banner.png"
)
```

- `location.type` (required): `event_link`, `voice_channel`, `stage_channel` or
  `elsewhere`.
- `location.value`: a channel ID for `voice_channel` / `stage_channel`
  (required), location text for `elsewhere` (required), optional for `event_link`.
- `custom_description`: max 1000 characters. `image_url`: absolute http(s) URL.
- Other keys are rejected.

## `listSeshEvents`

Returns a cslice of event sdicts, earliest first. With no argument it returns
only upcoming events.

```gotemplate
{{ range listSeshEvents }}
[{{ .title }}]({{ .link }}) <t:{{ .start_time.Unix }}:F>
{{ end }}
{{ $past := listSeshEvents (sdict "status" "completed" "channel_id" .Channel.ID "title_regex" "(?i)game") }}
```

| Filter                        | Meaning                                             |
| ----------------------------- | --------------------------------------------------- |
| `status`                      | `upcoming` (default), `completed` (ended) or `all`. |
| `channel_id`                  | Only events posted in this channel.                 |
| `title_regex`                 | Same regex syntax as `reFind`; matches anywhere.    |
| `start_after`, `start_before` | A `time.Time` or RFC 3339 string.                   |

Each event has Sesh's fields plus `title` and `link`. `start_time` and
`end_time` are `time.Time` values. Events in progress appear only with `all`.
Web-only events are left out because they have no message to link to. Every 100
events costs one request; more than 1,000 matching the dates is an error.

## `addSeshRSVP`

Takes an event (message ID or link), a user ID and the emoji of one of the
event's RSVP options:

```gotemplate
{{ $rsvp := addSeshRSVP $event.id .User.ID "✅" }}
```

Returns Sesh's `data` sdict, including `option_name` and `already_rsvped`.
Assign it to a variable, or the sdict is printed in the response. The emoji must
match an option on that event; with custom `rsvp_options`, use one of those.
API failures abort the template.

## `deleteSeshEvent`

Takes a Discord message ID (string or integer) or a message link:

```gotemplate
{{ $ok := deleteSeshEvent $event.id }}
{{ $ok := deleteSeshEvent "https://discord.com/channels/GUILD_ID/CHANNEL_ID/MESSAGE_ID" }}
```

Returns `true` on a 2xx response; API failures abort the template. For a link,
the host must be a Discord domain, the path must be exactly
`/channels/GUILD/CHANNEL/MESSAGE`, and the guild must match the current guild;
only the message ID is sent. A bare ID is scoped to the server by the guild's
API token.

## Limitations

- The 50-per-minute budget is per bot process. If you run several YAGPDB
  processes, each has its own counter; Sesh's own limit still applies.
- Not pre-validated locally (Sesh checks them): `color`, `location` length,
  `start_time` being in the future, and the `rsvp_options` limits.
# Sesh custom-command functions for YAGPDB

Two YAGPDB template functions:

- `createSeshEvent` – create a Sesh event from an `sdict`, optionally on top of a
  per-server JSON template.
- `deleteSeshEvent` – delete a Sesh event by Discord message ID or message link.

Sesh posts and deletes the event messages. YAGPDB only calls the Sesh API.

## Layout

```text
custom_plugins/
  registry.go                     # calls sesh_functions.RegisterPlugin()
  naturaltime/
  sesh_functions/
    sesh.go
    sesh_test.go
    README.md
    templates/
      README.md
      SERVER_ID_HERE_weeklyGameNight.json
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

## Request budget and error behaviour

- **50 Sesh requests per minute per guild** (creates and deletes together),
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
- Redirects are not followed, and request/response/template sizes are limited.
- Failures are logged with the guild ID, operation and template name.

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
        "message_title" (print seshEventName " starts in one hour")
        "message_description" (print "When: " seshDT_Weekday ", " seshDT_DateLong " at " seshDT_Time " " seshDT_TimezoneShort)
        "role_mention_ids" (cslice 111111111111111111)
        "desired_channel_id" 222222222222222222
    )
)
```

### Sesh placeholders

Sesh expands `$`-placeholders when it delivers the message. YAGPDB uses `$` for
its own variables, so use these functions; each returns the literal Sesh token
(YAGPDB does not re-parse returned strings).

| Function               | Emits               | Source                           |
| ---------------------- | ------------------- | -------------------------------- |
| `seshEventName`        | `$EventName`        | confirmed                        |
| `seshEventRSVPCounts`  | `$EventRSVPCounts`  | confirmed (Sesh Aug 2025 update) |
| `seshDT_Weekday`       | `$DT_Weekday`       | confirmed                        |
| `seshDT_DateLong`      | `$DT_DateLong`      | confirmed                        |
| `seshDT_Time`          | `$DT_Time`          | confirmed                        |
| `seshDT_TimezoneShort` | `$DT_TimezoneShort` | confirmed                        |
| `seshTS_Duration`      | `$TS_Duration`      | confirmed                        |
| `seshDT_TimeRelative`  | `$DT_TimeRelative`  | supplied by the plugin owner     |
| `seshDT_DayNum`        | `$DT_DayNum`        | **unconfirmed**                  |
| `seshDT_MonthName`     | `$DT_MonthName`     | **unconfirmed**                  |

"Confirmed" means seen in Sesh's own material. The full table on
<https://sesh.fyi/manual/placeholders/> is rendered client-side and could not be
fetched, so this list may be incomplete. Check the page, and for anything not
listed use `seshPlaceholder "Name"` (returns `$Name`; no code change needed).

Sesh supports placeholders in **notifications**, **event thread titles**
(`thread_settings.name`) and **native-event descriptions**
(`native_event_data.custom_description`). In JSON templates write the `$` tokens
directly as plain strings.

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

## Server templates

See `templates/README.md`. Each template is its own file named
`<guildID>_<name>.json` (for example `123456789012345678_weeklyGameNight.json`),
and all files live together in the templates folder. Template names use
camelCase: letters and digits only, starting with a lowercase letter, 1-64
characters.

Select one with `"template" "weeklyGameNight"`; template values are defaults and
command values override them (nested objects merge, slices are replaced).

### Where templates live

Resolution order: `SESH_TEMPLATES_DIR`, else `custom_plugins/sesh_functions/templates`
relative to the working directory, else the same path next to the executable.
Templates are read on every call, so edits apply without a restart.

**Docker:** the image copies the repository's templates into
`/app/custom_plugins/sesh_functions/templates` (the container's working
directory), so the default works. To edit without rebuilding, mount a host
folder over it:

```yaml
services:
  bot:
    volumes:
      - ./sesh_templates:/app/custom_plugins/sesh_functions/templates
    # or: mount anywhere and set SESH_TEMPLATES_DIR=/data/sesh_templates in app.env
```

If the directory is missing, authors get "templates are not available on this
bot host" and the log names the directory that was checked.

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
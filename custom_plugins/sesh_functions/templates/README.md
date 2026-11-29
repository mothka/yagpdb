# Per-server Sesh event templates

Create one folder per Discord server, named with its numeric guild ID:

```text
templates/
  123456789012345678/
    weekly_game_night.json
    movie_night.json
  987654321098765432/
    community_meeting.json
```

This archive includes `SERVER_ID_HERE/weekly_game_night.json` as an example.
Rename `SERVER_ID_HERE` to the real Discord server (guild) ID before using it.

Call a template by its filename, without `.json`:

```gotemplate
{{ $event := createSeshEvent (sdict
    "template" "weekly_game_night"
    "name" "Friday Game Night"
    "start_time" (parseNaturalTime "Friday at 8PM")
    "channel_id" "123456789012345678"
) }}
```

The selected file is read from `templates/<current guild ID>/<template name>.json`.
Values in the custom-command sdict override values from the JSON template.
Nested objects (for example `native_event_data`) are merged recursively; arrays
are replaced by the command value. Template names may contain letters, numbers,
underscores, and hyphens, and may not contain path separators.

The default template directory is relative to YAGPDB's working directory:
`custom_plugins/sesh_functions/templates`. Set `SESH_TEMPLATES_DIR` to an
absolute or relative directory to override it.

## Command-facing options

- `duration`: seconds, converted to Sesh API milliseconds. Example: `7200` is
  two hours.
- `rsvp_lock_before`: seconds before the event start to lock RSVP changes.
  The helper converts this to Sesh's API-only `rsvp_lock_before_ms` field.
  Example: `3600` locks RSVPs one hour before the event.
- `custom_notifications`: up to five notification objects. Each uses
  `fire_before` in seconds, plus `message_title`, `message_description`,
  `user_mention_ids`, `role_mention_ids`, and `desired_channel_id`. The helper
  converts each `fire_before` to the API's `fire_before_ms` and sends them as
  `server_reminders`.
- `mirror_to_native_event`: boolean. Defaults to `false`. When `true`, the
  `native_event_data` sdict is required and is forwarded to Sesh. When `false`,
  `native_event_data` is omitted.
- `template`: optional template filename without `.json`; this is a local
  YAGPDB template selector and is not sent to Sesh.

## Notification object example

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

The Sesh API allows up to five server reminders. A notification must have a
non-empty title or description. Sesh's manual also documents the configured
channel, timing, message, and mention behavior.

### Placeholders in custom-command notifications

Use the registered `sesh`-prefixed template functions in notification text.
For example, `seshEventName` emits the literal `$EventName`, and
`seshDT_Time` emits `$DT_Time`. `seshPlaceholder "EventName"` can emit any
placeholder token by name. Sesh expands these tokens when it sends the
notification. JSON templates can contain literal `$EventName`-style strings.

## Native Discord scheduled event example

```gotemplate
"mirror_to_native_event" true
"native_event_data" (sdict
    "location" (sdict "type" "voice_channel" "value" "333333333333333333")
    "custom_description" "Join the voice channel for this event."
    "image_url" "https://example.com/event-banner.png"
)
```

Supported location types from the API are `event_link`, `voice_channel`,
`stage_channel`, and `elsewhere`. `value` is required for voice/stage channels
and custom text for `elsewhere`.

## Deleting an event

`deleteSeshEvent` accepts either the Discord event message ID or its message
link. Example:

```gotemplate
{{ $deleted := deleteSeshEvent "1234567890123456789" }}
{{/* Or: deleteSeshEvent "https://discord.com/channels/GUILD/CHANNEL/MESSAGE" */}}
```

When a link is supplied, its guild ID must match the current custom-command
guild. A bare message ID is also valid; the server-scoped API token determines
which guild Sesh acts on.

## API token configuration

Configure one token per guild where possible:

```sh
SESH_API_TOKEN_123456789012345678='sesh_g123456789012345678_your_secret_token'
```

`SESH_API_TOKEN` is accepted as a fallback for a single-guild deployment. The
token's embedded guild ID is checked against the current guild. Keep API tokens
out of templates and custom-command source.

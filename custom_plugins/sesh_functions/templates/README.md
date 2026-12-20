# Per-server Sesh event templates

One file per template, all in the same folder. Each file name starts with the
Discord server's numeric guild ID, then `_`, then the template name:

```text
templates/
  123456789012345678_weeklyGameNight.json
  123456789012345678_movieNight.json
  987654321098765432_communityMeeting.json
```

`guildID_weeklyGameNight.json` is an example. Replace `guildID` in
the file name with your guild ID before using it.

Select a template by its name, which is the file name without the guild ID
prefix and without `.json`:

```gotemplate
{{ $event := createSeshEvent (sdict
    "template" "weeklyGameNight"
    "name" "Friday Game Night"
    "start_time" (parseNaturalTime "Friday at 8PM EST")
    "channel_id" .Channel.ID
) }}
```

The file is read from `<templates root>/<current guild ID>_<name>.json`, so a
server can only ever load its own templates. Template names use camelCase:
1-64 letters and digits, starting with a lowercase letter (`weeklyGameNight`,
not `weekly_game_night`). Underscores and hyphens are not allowed, which keeps
the guild ID prefix unambiguous. Template files are limited to 256 KiB.

Template values are defaults; command values override them. Nested objects
(for example `native_event_data`) merge recursively; arrays (for example
`custom_notifications`) are replaced as a whole. A command can set
`"mirror_to_native_event" false` to switch off mirroring a template enables.

## Where the templates root is

1. `SESH_TEMPLATES_DIR`, if set.
2. `custom_plugins/sesh_functions/templates` relative to the working directory.
3. The same path relative to the executable.

In the Docker image the templates are copied to
`/app/custom_plugins/sesh_functions/templates`. To change them without
rebuilding, bind-mount a host folder there (or set `SESH_TEMPLATES_DIR`). Files
are re-read on every call; no restart is needed.

## Same options as the command

Use the same keys as in `createSeshEvent`, in the same units (seconds, not
milliseconds):

- `duration`, `rsvp_lock_before`: seconds.
- `custom_notifications`: up to 5, each with `fire_before` (seconds),
  `message_title` (max 256), `message_description` (max 2000), `user_mention_ids`,
  `role_mention_ids`, `desired_channel_id`.
- `mirror_to_native_event` and `native_event_data` (`location.type` is one of
  `event_link`, `voice_channel`, `stage_channel`, `elsewhere`).
- `template` itself is local to YAGPDB and is never sent to Sesh.

Discord IDs in JSON should be strings (`"123456789012345678"`). JSON numbers
beyond 2^53 lose precision in many tools, so avoid them.

Write Sesh placeholders directly in JSON strings (`"$EventName starts soon"`);
templates are plain JSON, not YAGPDB templates. Placeholders work in
notification text, `thread_settings.name` and `native_event_data.custom_description`.
Never put API tokens in these files.

## Errors you may see

- `Sesh template "x" was not found for this server`: no `<guild ID>_x.json` file.
- `Sesh templates are not available on this bot host`: the templates root does
  not exist; the bot log shows which path was checked.
- `invalid Sesh template name "x"`: the name is not camelCase (see above).
- `... must contain a JSON object`: the file is not valid JSON.
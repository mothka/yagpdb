# Difference from main YAGPDB

Notice: All additions were essentially vibe-coded. But I use these for my own discord servers so they at least work (for me).

## `custom_changes/` folder
Details changes that are in the core.

  - Changes premium execCC stack depth from 2 to 5
  - Changes how many commands can trigger on one message for premium servers from 5 to 10

## `custom_plugins/` folder

### `naturaltime` folder

**Adds a new function: `parseNaturalTime`**

Provide an english "natural" time and date like "tomorrow at 3pm pst". This will convert it into `time.Time` in custom commands.    
Uses [when](https://github.com/olebedev/when) (included with base YAGPDB) with some customizations and a custom timezones.json list of accepted timezone abbreviations.     
Automatically assumes date should be in the future when it's ambiguous (which will [hopefully will be official soon](https://github.com/olebedev/when/issues/29)).

syntax: `{{$time := parseNaturalTime "3 dec at 4pm utc-5"}}`

Accepts:    
- UTC and GMT offsets
- PT, ET, CT, and MT which automatically respect daylight savings time
- 4 digit years
- unix timestamps and discord timestamp format (<t:12345>)

### `sesh_functions` folder

**Integrates custom commands with the [Sesh API](https://sesh.fyi/manual/#api_and_webhooks)**

  - Create, list, edit, and delete events
  - RSVP users
  - Supports multiple servers

https://sesh.fyi is an event bot for discord with lifetime premium plans for purchase. The "Pro" tier includes access to the Sesh API.    
If you have a Sesh API key, you can now use YAGPDB's custom commands to make events with Sesh. This plugin supports multiple servers and API keys.

**How to make sesh events with custom commands:** [Read this](https://github.com/mothka/yagpdb/tree/custom/custom_plugins/sesh_functions).

### `sesh_watch` folder

**Allows Sesh to trigger certain custom commands.**

Add `SESH_BOT_ID` to app.env. Any custom command with `{{/* watchSesh */}}` on its own line will trigger on messages made from the Sesh bot.     
*Will not trigger when Sesh uses a webhook to post (by design).*

Also adds `.SeshUser` user object for use in custom commands, like how `.BotUser` works for YAGPDB.

----

# YAGPDB - Yet Another General Purpose Discord Bot

YAGPDB is a multifunctional, modular Discord bot. It is modular in the sense that for most things plugins exist -- However, some plugins may depend on other plugins.

## Plugins

* YouTube Feed
* Stream Announcements
* Server Stats
* Soundboard
* Reputation
* Reminders
* Reddit Feed
* Notifications
* Moderation
* Logs
* Custom Commands
* And More!

## Useful Links

* [Homepage](https://yagpdb.xyz)
* [Support Server](https://discord.gg/4udtcA5)
* [Help Center](https://help.yagpdb.xyz)

## Selfhosting

There are two ways of selfhosting this bot: [standalone](#Hosting-Standalone), or [dockerized](#Hosting-Dockerized).

### General Bot Setup

Directions on creating an app and getting credentials may be found
[here](https://github.com/reactiflux/discord-irc/wiki/Creating-a-discord-bot-&-getting-a-token).

YAGPDB does not require you to authorize the bot: all of that will be handled
via the Control Panel.

In addition, you will need to add the following urls to the bot's "REDIRECT URI(S)" configuration:

* <https://YourHostNameHere/confirm_login>
* <https://YourHostNameHere/manage>

### HTTPS Options

YAGPDB supports two main HTTPS setups:

#### 1. **YAGPDB Handles HTTPS (Built-in)**

Let YAGPDB serve HTTPS directly (no reverse proxy):

- Just run with https (Default is true; you may specify this flag explicitly if desired):
  ```bash
  ./yagpdb --https=true
  ```
- All HTTPS traffic is handled by YAGPDB.

#### 2. **Reverse Proxy Handles HTTPS (Recommended for Production)**

Put YAGPDB behind a reverse proxy (like Nginx, Caddy, etc.):

- Disable YAGPDB's built-in HTTPS server:
  - `--https=false`: YAGPDB uses plain HTTP internally.
  - `--extHttps=true`: Tell YAGPDB that HTTPS is handled externally.
  ```bash
  ./yagpdb --https=false --extHttps=true
  ```
- Your proxy handles HTTPS, YAGPDB talks HTTP.

### Hosting Dockerized

If you have docker-compose installed, that might be the fastest route of getting the bot up and running:

```shell
git clone https://github.com/botlabs-gg/yagpdb
cp yagpdb/yagpdb_docker/{app.example.env,app.env}
cp yagpdb/yagpdb_docker/{db.example.env,db.env}
```

Edit both env files accordingly. Make sure ports 80 and 443 are accessible on your network and that you have a proper image in `docker-compose.yml`:

```shell
docker-compose -f yagpdb/yagpdb_docker/docker-compose.yml up
```

Alternatively, you can run the bot behind a proxy:

```shell
docker network create proxy-tier
docker-compose -p proxy yagpdb/yagpdb_docker/docker-compose.proxy.yml up
docker-compose -f yagpdb/yagpdb_docker/docker-compose.proxied.yml up
```

During development, use the `docker-compose.dev.yml` file:

```shell
docker-compose -f yagpdb/yagpdb_docker/docker-compose.dev.yml up
```

### Hosting Standalone

#### Requirements

* Golang 1.23 or above
* PostgreSQL 9.6 or later
* Redis version 5.x or later

#### Setting Up

Configure Redis and Postgres with your desired settings.

In postgres, create a new user `yagpdb` and database `yagpdb` and grant that user access to that database.

Set up the environment variables with the credentials from the [general setup](#General-Bot-Setup). See the [sample env file](cmd/yagpdb/sampleenvfile) for a list of all environment variables.

Afterwards, run the build script located at `/cmd/yagpdb/build.sh` and  start the bot using `./yagpdb`:

```shell
git clone https://github.com/botlabs-gg/yagpdb
cd yagpdb/cmd/yagpdb
sh build.sh
./yagpdb -all
```

See `./yagpdb -help` for all usable run flags. The webserver listens by default on ports 5000 (HTTP) and 5001 (HTTPS).

## Databases

YAGPDB uses Redis for light data and caching, and postgresql for most configurations and heavy data, such as logs.

### Updating

Updating with v1 and higher should migrate schemas automatically, but you should always make backups.

Breaking changes can be found in breaking_changes.md, which should always be consulted before updating.

## Contributing

Please view the [contributing guidelines](CONTRIBUTING.md) before submitting any contributions.

See bot/plugin for info about bot plugins, web/plugin for web plugins and feeds/plugin for feeds if you wanna make a new fully fledged plugin.

Expect web, bot and feed instances to be run separately.

For basic utility/fun commands, you can just jam them in stdcommands. Use the existing commands there as an example of how to add one.

Please check CONTRIBUTING.md for further details.

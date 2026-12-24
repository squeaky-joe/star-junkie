# Star Junkies Bot

Custom Discord bot for the Star Junkies Star Citizen org. Slash commands and components only, SQLite storage, pure Go (no CGO).

## Setup

1. Create an application at <https://discord.com/developers/applications>, add a **Bot**, copy the token.
2. Copy `.env.example` to `.env` and set `DISCORD_TOKEN` (and `GUILD_ID` while developing).
3. Invite the bot with scopes **`bot`** and **`applications.commands`** and these permissions:
   Manage Roles, Manage Channels, Manage Server, Manage Events, Manage Messages, Kick Members, Ban Members, Moderate Members, Move Members, View Audit Log, View Channels, Send Messages, Embed Links, Read Message History.
   (The easy route is Administrator.)
4. In **Server Settings → Roles**, drag the bot's role to the **top**. It can only create and order roles below its own.
5. Run it:
   - Local: `go run ./cmd/bot`
   - Docker: `docker compose up -d --build` (DB lives in the `botdata` volume)
6. In Discord, run `/setup dry-run:true` to preview, then `/setup`. Re-running is safe; existing things are skipped.
7. Run `/rolepanel` to post the ping-role buttons in #get-roles. Optional: `/config welcome-channel` (defaults to #general-chat).

8. Set your default event time zone: `/config timezone America/New_York` (otherwise UTC). Then `/event create title date time` (e.g. `2026-12-05` `20:00` or `8pm`). Events show in everyone's local time; Star Junkies and staff can create them. Add `repeat` (weekly, biweekly, monthly) to make a series; the next occurrence is posted automatically once the current one starts, and `/event cancel` stops the series. Members RSVP with the Going / Maybe / Can't buttons (live counts and names), and RSVPed members are pinged before the start (default 60 and 10 minutes, then at the start). Staff tune this with `/event config reminders:60,10 announce-channel:#channel`. `/event edit` and `/event cancel` are for the host or a Co-Pilot.

9. Moderation (Co-Pilot+): `/warn`, `/timeout`, `/kick`, `/ban`, `/modlog`. Everything is logged to #server-logs. `/antispam` shows or tunes the filter (defaults: 5 identical messages in 15s, or 10+ mentions in one message; staff exempt; every removal is logged, and it does nothing if #server-logs doesn't exist).

10. Fun: `/lfc` (crew call with Join/Leave buttons), `/wiki` (ship, item, weapon, armor, food, commodity, blueprint, mission, location, planet, system, lore, manufacturer, plus `search`, all with autocomplete from the Star Citizen Wiki API; with `SHIP_API_URL=off` only `ship` remains, served from `ships.json`), `/roll`, `/coinflip`, `/verse-fortune`, `/history`, `/charter`, `/manifesto`, `/rules`.

11. Music: `/play` (name or link), `/skip`, `/pause`, `/stop`, `/queue`. You have to be in a voice channel to use them, and anyone can. Music plays through a [Lavalink](https://lavalink.dev) server, which both compose files already include (a `lavalink` service the bot reaches at `lavalink:2333`), with the YouTube plugin loaded from environment variables. The bot needs **Connect** and **Speak** in voice channels (the channels `/setup` makes already grant this). Set `LAVALINK_PASSWORD` in `.env` to change the default password. Running the bot outside Docker: start any Lavalink v4 node with the [YouTube plugin](https://github.com/lavalink-devs/youtube-source) and set `LAVALINK_ADDRESS=host:port` and `LAVALINK_PASSWORD` (and `LAVALINK_SECURE=true` for TLS). With no `LAVALINK_ADDRESS` the music commands simply don't exist. If Lavalink is still starting the bot keeps retrying every 10 seconds, and `/play` says the music server isn't connected until it is.

12. Activity and ranks: the bot counts each member's voice time, message totals (never the text) and event attendance (RSVP "going" on events that have started). `/activity me`, `/activity leaderboard`, and for staff `/rank suggest` (members meeting the thresholds for their next rank; suggestions only, it never changes roles) and `/activity config` (thresholds, window, excluded channels, exclude staff). The AFK channel never counts.

13. Hangar: `/hangar add <ship> [quantity] [nickname]`, `/hangar remove`, `/hangar list [member]` track the ships each member owns (ship names autocomplete from the wiki ship list). `/fleet` shows the org's combined fleet (paginated) and `/who-owns <ship>` lists the members who own one. `/fleetboard set <channel>` (Manage Server) posts the org fleet as one message that the bot keeps up to date: it edits it every 10 minutes and within a few seconds of any hangar change, and reposts it if someone deletes it. `/fleetboard refresh` updates it now and `/fleetboard off` removes it.

14. Ops planner (Star Junkies and staff): `/ops create <title> [date] [time]` posts an op to #event-calendar, `/ops ship-add` adds a ship (autocompleted) with seats by role (pilot, co-pilot, gunner, engineer, medic, marine, other), and members claim or release seats from the menus under the post. The host or a Co-Pilot can `/ops ship-remove`, `/ops close` (lock signups) or `/ops cancel`.

15. News feed: `/news channel` (Manage Server) picks where Star Citizen news is posted, `/news latest`, `/news status`, `/news toggle <source>`. By default the bot polls the RSI platform status feed every 15 minutes (`NEWS_INTERVAL`). RSI has no comm-link RSS feed, so to follow news or patch notes set `NEWS_SOURCES="key|Name|url;..."` to any RSS/Atom feed you trust (`off` disables polling). It never reposts an item, and a source being down is just logged.

Ship data for `/wiki ship` comes from the [Star Citizen Wiki API](https://api.star-citizen.wiki/developers) (credited in each embed). The bot downloads the full list every 12 hours (about 15 MB, ~15 seconds), keeps it in memory and saves it to `content/ships.json`, so commands never hit the API and a restart within 12 hours loads from the file instead of downloading again. If the API is down, the last saved list keeps working. Don't hand-edit `ships.json`; the bot overwrites it. Set `SHIP_API_URL=off` to stop updating it and use the file as-is. The content folder must be writable by the bot for the cache to save (if it isn't, you get a log warning and the bot still works).

Edit `content/history.md`, `charter.md`, `manifesto.md` and `rules.md` any time; the bot re-reads them on every use, no restart.

To change the `#welcome` message later, edit `internal/features/setup/layout.go` and run `/welcome post` (Manage Server). It edits the existing post in place (or posts it if it's missing) and adopts the one `/setup` made, so you never need to delete the channel. Add `channel:` to put it somewhere else.

Enable **Community** in Server Settings first if you want the 🎙️ Town Hall stage channel; otherwise it's skipped (re-run `/setup` after enabling).

## Intents

| Intent | Needed for | Portal toggle |
| --- | --- | --- |
| Guilds | everything (on now) | none |
| Server Members | join/leave, auto-Guest, role-change logs | **Privileged**, enable it |
| Message Content | anti-spam, message edit/delete logs | **Privileged**, enable it |
| Guild Moderation (bans) | ban logs | none |
| Guild Voice States | music: finding the voice channel the caller is in; temp voice: join/leave detection; activity: voice time tracking | none |

## Layout

```
cmd/bot            entrypoint
internal/bot       session + wiring
internal/commands  command registry, reply helpers, org colors
internal/config    env/.env loading
internal/db        SQLite + embedded migrations (internal/db/migrations/*.sql)
internal/features  one package per feature (setup, ...)
```

The whole server layout (roles, categories, channels, welcome/rules text) is data in `internal/features/setup/layout.go`. Edit it there.

## Quick start from the published image

No Go, no build. Create the bot in the Discord developer portal first (steps 1-4 under Setup, including the two privileged intents), then:

```
curl -O https://raw.githubusercontent.com/squeaky-joe/star-junkie/main/docker-compose.ghcr.yml
mkdir -p lavalink && curl -o lavalink/application.yml https://raw.githubusercontent.com/squeaky-joe/star-junkie/main/lavalink/application.yml
echo "DISCORD_TOKEN=your-token-here" > .env
docker compose -f docker-compose.ghcr.yml up -d
docker compose -f docker-compose.ghcr.yml logs -f
```

Defaults: the latest release, global slash commands (set `GUILD_ID` in `.env` for instant commands in one server), and the database in a Docker volume. The history, charter, manifesto and rules text ships inside the image; see the comment in the compose file to customize them.

## Published image

GitHub Actions (`.github/workflows/docker.yml`) publishes `ghcr.io/squeaky-joe/star-junkie` with these tags:

| Tag | When | Use it for |
|---|---|---|
| `latest` | every release | the newest release |
| `2026.11.3`, `2026.11`, `2026` | every release, from the git tag `2026.11.3` | pinning (`2026.11` follows the month's newest revision) |

Only tagged releases build an image; ordinary pushes to `main` don't.

Releases are versioned `year.month.revision`: `2026.11.1` is the first release of November 2026, then `2026.11.2`, and the revision restarts at 1 each month. **Don't zero-pad the month** (`2026.1.1`, not `2026.01.1`), because the tag tooling only accepts SemVer-shaped numbers.

To cut a release: `git tag 2026.11.1 && git push origin 2026.11.1`. To run the image without building, replace `build: .` in `docker-compose.yml` with `image: ghcr.io/squeaky-joe/star-junkie:2026.11` (or `:latest`). The package is private until you make it public (repo → Packages → Package settings → Change visibility).

## Dev

```
go vet ./... && go build ./... && go test ./...
```

## License

[MIT](LICENSE). Ship data comes from the community-run [Star Citizen Wiki API](https://api.star-citizen.wiki/developers) (please keep the credit and non-commercial use it asks for).

This is an unofficial fan project, not affiliated with or endorsed by Cloud Imperium Games. Star Citizen® and related names are trademarks of Cloud Imperium Rights LLC.

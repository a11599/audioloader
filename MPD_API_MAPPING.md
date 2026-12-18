# Audioloader API reference

The Svelte client calls the Go server over HTTP/JSON. Shared request and data
handling lives in `svelte-frontend/src/lib/stores/`; MPD commands run in `server/`.

## 1. Backend API endpoints

### 1.1 Conventions

- Endpoints use GET unless stated otherwise. Build frontend URLs with `apiUrl()`
  from `config.js`, which encodes query values with `URLSearchParams`.
- `mpd_server=host:port` selects the MPD connection. A host without a port uses
  6600; IPv6 addresses use brackets. With no override, the server uses
  `AL_MPD_HOST` and `AL_MPD_PORT`. The compatibility parameter `mpd_port` selects
  a port on the configured host.
- Per-user data uses `client_id` (UI default `guest`), matching
  `^[A-Za-z0-9_.-]+$`. Files live at `AL_CLIENT_DB/<client_id>.<type>.json`.
  Missing data produces empty lists; data read failures are logged by the server.
- MPD numeric values often arrive as strings. Frontend stores normalize values
  before presentation. HTTP errors carry diagnostic text; callers must check
  `response.ok` before decoding successful payloads.

### 1.2 Endpoint summary

Common `mpd_server` and `client_id` parameters are omitted from this table.
User-specific lists and mutations need `client_id`.

| Endpoint | Parameters | Result / purpose |
|---|---|---|
| `/currentsong` | optional `source` | Immediate playback snapshot (§2.3). |
| `/poll_currentsong` | optional `source` | Long poll for playback changes. |
| `/ls` | `directory` (`.` for root) | Folder entries and track metadata (§2.2). |
| `/search` | `pattern` | Library search in the same tree format. |
| `/cover` | `directory`, optional `response_type=redirect` | Folder artwork, served directly by default. |
| `/favourites`, `/history`, `/randomset` | — | Saved directory lists (§2.2). |
| `/generate_randomset` | optional `set_filter` | Generate a new random set; returns `{result: "ok"}` on success. |
| `/add_favourite`, `/remove_favourite` | `directory` | Update favourites. |
| `/remove_history` | `directory`, or `url` and `stationuuid` | Remove a folder or radio history entry. |
| `/addplay` | `directory`, `file`, or `url` with station metadata | Folder, single-file, or radio playback (§3). |
| `/play_file` | `file` | Replace queue with parent folder and play the selected track. |
| `/queue_add` | `directory` | Append a folder without starting playback. |
| `/queue` | — | Ordered queue and current entry ID. |
| `/queue_play`, `/queue_remove` | `id` | Play or delete a queue entry. |
| `/queue_clear` | — | Keep only the playing entry; empty the queue when stopped. |
| `/play`, `/pause`, `/playpause`, `/next`, `/prev`, `/stop` | optional `source=mpd\|spotify` | Transport controls (§2.3, §2.5). |
| `/seek` | `position`, `source`, optional `track_id`, `file` | Seek in seconds, with optional track identity guards. |
| `/volume` | `value=0..100`, optional `source` | Set mixer volume. |
| `/search_radio` | `pattern` | Radio Browser search as `{tree: RadioStation[]}`. |
| `/radio_history` | — | Saved station details and recent station IDs (§2.4). |
| `/toggleoutput` | `output` | Toggle an MPD output. |
| `/snapcastclients` | — | Snapcast client list. |
| `/togglesnapcastclient` | `id`, `muted=true\|false` | Set the client's target mute state. |
| `/listfiles`, `/lsinfo`, `/status`, `/count` | endpoint-specific | Additional MPD queries. |
| `/debug/mpd_metrics` | — | MPD connection metrics. |

`POST /power` accepts JSON `{"action":"off"}` or `{"action":"reboot"}`.
It interrupts any startup cue, pauses local Soloist playback or the configured
MPD server (stops HTTP/HTTPS radio streams), then queues a poweroff or reboot of
the Audioloader host using `sudo -n systemctl --no-block`. Queues are preserved;
paused tracks are not rewound. Success is HTTP 202; invalid requests return 400,
other methods 405, non-JSON bodies 415, cross-origin browser requests 403, and
power command failures 503. Playback preparation failures are logged and do not
cancel the power action. It does not target the UI-selected MPD server.

The server embeds its frontend files and serves them at `/static/`; `/` redirects
to the UI. Rebuild the Go binary after rebuilding frontend assets.

## 2. Configuration and payloads

`AL_STARTUP_SOUND` optionally specifies a local audio file, with home and
environment-variable expansion. It is disabled when empty. Once per Linux boot,
Audioloader plays it through a temporary MPD partition after HTTP/MPD readiness,
preserving the default partition's queue and playback state. It requires local
MPD, yields to playback commands and Spotify takeover, and restores borrowed
outputs after completion or on recovery. See [startup sound](README.md#optional-startup-sound).

### 2.1 Configuration

`config.js` fetches `app-config.json` relative to Vite's `BASE_URL` before views
mount. `servicesBasePath` is `""` for same-origin production or
`"http://localhost:3400"` for the development backend. The Go server generates
`/static/app-config.json` at runtime with `appName` from `AL_APP_NAME` (default
`audioloader`) and a same-origin API path. It disables caching of this response.
Other frontend assets remain embedded; host-side config files are not read.

Runtime settings are stored in localStorage: `mpd_server` (default
`localhost:6600`), `client_id` (`guest`), `last_directory` (`.`), `list_from`
(60), and `log`. Theme, layout and navigation
preferences have their own stores. `apiUrl()` adds `mpd_server` unless
`withPort` is false, and adds `client_id` when `withClient` is true.

### 2.2 Album / directory data

`/ls` and `/search` return `{tree: [...]}`. Each entry contains either:

- `directory`: full library-relative path, with `count` containing `playhours`,
  `playtime` (seconds), and `songs` as strings.
- `file`: full track path, with optional lowercase metadata such as `title`,
  `track`, `duration`, `artist`, and `album`.

`/favourites`, `/history`, and `/randomset` return directory entries in a `tree`
array, with an `info` object. Missing MPD directories are skipped. The server
stores folder history oldest first, keeping the last 50, and returns it newest
first for display. Random sets contain 12 folders.

Client files contain the corresponding `history`, `randomset`, or `favourites`
path array. Radio files contain the fields in §2.4. The frontend converts folder
entries to `{name, playhours, playtime, songs}`, with numeric counts, and derives
heart flags from a shared favourites set.

`/queue` returns `{queue: [...], current_id}`. Entries have `id`, `pos`, `file`,
`title`, `artist`, `album`, and `duration`. Actions use the queue entry ID rather
than its position. Radio entries keep the station's display name as `title`.

Folder art uses `/cover?directory=...`. The server caches resolved filenames in
memory, keyed by MPD host, port and directory: up to 4096 entries, 15 minutes
for found covers and one minute for missing covers. Concurrent lookups share
work; errors are not cached. Actual image files come from the music library,
with an embedded fallback when no cover exists. A restart empties this cache.

### 2.3 Playback state (`/currentsong`, `/poll_currentsong`)

Playback is one flat object combining MPD song tags and status with computed
fields. Raw song tags include `file`, `Title`, `Artist`, `Album`, `Track`, `Id`,
and `Pos`. Status includes `state` (`play`, `pause`, or `stop`), `elapsed`,
`duration`, `volume`, `consume`, and playlist fields. Computed fields include
`play`, `pause`, `stop`, `active`, `title`, `display_title`, `display_title_top`,
and `next_state` (`play` or `pause`, omitted when stopped).

Additional fields include `outputs`, optional
`snapcast_clients` (`id`, `name`, `connected`, `muted`), and source-specific
`source`, `albumart`, `volume_fixed`, `radio_name`, and `radio_song`.
A missing or negative MPD volume means no mixer; the UI hides its volume control.

The frontend takes an initial snapshot, then long-polls for MPD idle or Spotify
changes. MPD polls wait up to 60 seconds; Spotify has a 15-second heartbeat.
The store increments elapsed time locally each second, refreshes after commands,
and retries failures with 1/2/4/8-second backoff. Focus and watchdog checks
recover stale polling. Network loss closes the player dialog.

For local playback, Stop preserves the queue and selected track. Play after Stop
restarts that track from the beginning; Play after Pause resumes it.
`/playpause` also starts playback when stopped. Playback actions disable MPD
consume mode so completed and manually skipped tracks remain in the queue.
Previous restarts the current track when elapsed time is greater than five
seconds. At five seconds or less it goes back, if a previous track exists.
The first track in the local queue always restarts, regardless of elapsed time.
Stopped local and Spotify tracks retain their display metadata and artwork. The
now-playing bar shows `Stopped` in place of elapsed time and duration.

Spotify playback reports `volume_fixed: true` and `volume: 100` when the Soloist
launcher has enabled fixed output through the ALSA shim. The frontend hides its
volume control in this mode. Spotify `/volume` requests return HTTP 409 with an
instruction to use the amplifier; MPD mixer controls keep their normal behavior.

The now-playing seekbar previews the pointer position while dragging and sends
one `/seek` request on mouse/touch release. Captured pointers may leave the bar;
canceling the gesture or changing the track/source discards the preview. Keyboard
arrows preview five-second steps, Home/End preview the start/end, and key release
commits. Stopped tracks and streams without a known duration cannot be seeked.

`GET /seek?position=<seconds>&source=mpd|spotify` seeks the current playing or
paused track without changing the queue or playback state. Positions must be
finite and non-negative and are clamped to the duration. Optional `track_id`
(MPD queue ID or Spotify URI) and `file` guard against seeking a changed track;
stale requests return HTTP 409. Spotify receives integer milliseconds.

### 2.4 Radio

`/search_radio` returns `{tree: [...]}` with station fields `name`, `favicon`,
`bitrate`, `stationuuid`, and `url`.

`/radio_history` returns `radio_history` (station UUIDs, oldest first, maximum
12) and `stations` (UUID-to-station-detail map). A missing file returns an empty
list payload. The Radio view resolves the UUIDs and displays newest first.

### 2.5 Optional Spotify Soloist source

When `AL_SOLOIST_URL` is configured, `/currentsong` and `/poll_currentsong` add
`source: "mpd" | "spotify"`. A selected local Spotify session supplies the usual
playback fields (`state`, `active`, `Title`, `Artist`, `Album`, `display_title`,
`display_title_top`, `elapsed`, `duration`, `volume`, `next_state`) plus
`albumart` and a Spotify URI in `file`. Its outputs list is empty. Spotify
snapshots do not require a live MPD connection, and Spotify events wake polling.

The transport endpoints and `/volume` accept `source=spotify` or `source=mpd`.
Omitting it follows the selected source for backwards compatibility. Explicit
Spotify commands never fall back to MPD if the session has ended. `/next` and
`/prev` map to Soloist's `skip_next` and `skip_prev`, except Previous seeks to zero
after more than five seconds of the current track; `/stop` pauses Spotify, seeks
to the start of the track, and releases ALSA. Command rejections return HTTP 502, and bad volume values return
400. Controls are scoped to the configured default MPD host/port, including
loopback aliases; unrelated MPD servers retain their existing behavior.

`/addplay` and `/queue_play` always start MPD and yield local Spotify first.
Spotify takeover stops MPD without clearing its queue and temporarily disables
its enabled ALSA outputs, releasing the sound card even with `always_on "yes"`. Local
playback restores those outputs after Soloist releases ALSA. See [SOLOIST.md](SOLOIST.md)
for setup, the API key file, ALSA handoff, and source lifecycle details.

## 3. Client navigation and playback actions

Folders, Random, Favorites, History, Queue, and Radio are separate views.
Hash URLs identify the view, folder and search. New navigation adds browser
history entries and scrolls to the top; search edits replace the current entry.
Back restores the previous entry's scroll position after loading; Forward starts
at the top. The root folder breadcrumb is labelled Music.

Library and radio search require three characters, debounce for 300 ms, and
cancel superseded requests. Folder listings hide dot-prefixed directories and
tracks inside them. Grid and list share case-insensitive sorting and uppercase
initial groups. Favourites load before history so heart flags are ready.

A folder cover with less than two hours of music opens play confirmation;
otherwise it opens the folder. The entire bottom section opens subfolders when
available, with hover styling only for navigable folders. Folder Play confirms
queue replacement; the adjacent + action appends without confirmation.

### 3.1 Radio presentation

The now-playing bar shows the station name, then a distinct broadcast song title,
then the URL. The station favicon matches its card, with the same fallback icon.
Radio has one Stop/Play control on desktop and mobile; previous, next and the
separate stop button are hidden. Local and Spotify playback keep previous and
next visible on mobile, hiding the separate stop button instead.

### `/addplay?file=<library path>` (single track)

Appends one library file to the queue and calls play. No loading sound is added and no history entry is written. The path must be relative to the library: absolute paths, `..` segments and URL schemes get HTTP 400; a file MPD does not know gets 404. Used by the `+` button next to tracks in the Folders view.

### `/addplay?directory=<library folder>` (confirmed folder playback)

Replaces the entire queue, including the current track, with the folder contents
and starts playback. No loading sound is added. A failed clear or add returns an
error without issuing play. The frontend calls this after the user confirms Yes.

### `/addplay?url=<stream URL>&stationuuid=<station UUID>` (radio playback)

Replaces the current queue with the selected radio stream and starts it
immediately. A failed clear or add returns an error without issuing play.
Station details and recent history are recorded for `client_id`. Radio cards
in search results and recent stations call this directly without confirmation.
The selected display name is added as MPD `Name` and `Title` tags. Labels are
also saved in `AL_CLIENT_DB/radio-names.json`, per MPD server and stream URL,
so broadcast metadata updates do not replace them in Audioloader. `/queue`
returns this name as `title`; playback state includes `radio_name`, with
`display_title` set to the station name and `display_title_top` to its URL.
Saved station records include the card's `favicon`; playback exposes it as
`albumart`. A distinct broadcast `Title` is returned as `radio_song` and shown
on the second player-bar row. Empty titles and titles matching the station's
display name are omitted. The URL uses the third row's position styling.
Missing or failed artwork
uses the same radio icon as station cards. Older saved name-only records remain
readable and gain artwork when the station is played again from its card.
Radio playback has a single Stop/Play transport button, visible on desktop and
mobile. While active, it sends `/stop` instead of `/pause`; once stopped, it sends
`/play` to reconnect. Previous, Next, and the separate Stop button are hidden.

### `/play_file?file=<library path>` (track click)

Validates that the track exists, replaces the queue with its parent folder's
contents, and starts the selected track by its new queue ID. Used by track rows
in the folder browser. The separate `+` button keeps using additive
`/addplay?file=`. Invalid or missing tracks leave the queue untouched.

### `/queue_add?directory=<library folder>` (folder +)

Appends the folder's tracks to the existing MPD queue without starting or changing
playback, clearing the queue, or yielding Spotify. Available between Favorite and
Play on folder covers and in the folder list layout.

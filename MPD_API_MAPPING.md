# Audioloader API reference

## Conventions

- GET unless stated otherwise. URL-encode query values; errors return diagnostic text rather than success JSON.
- `mpd_server=host:port` selects MPD. A host without a port uses 6600; bracket IPv6 addresses. Without an override, use `AL_MPD_HOST:AL_MPD_PORT`. Legacy `mpd_port` overrides only the configured port.
- User-specific endpoints require `client_id` matching `^[A-Za-z0-9_.-]+$` (UI default `guest`). Missing saved data returns empty lists.
- MPD numeric values often arrive as strings. `source=mpd|spotify` selects transport explicitly; omission follows the selected source. Explicit Spotify requests never fall back to MPD.

## Endpoints

Common `mpd_server` and `client_id` parameters are omitted below.

| Endpoint | Parameters | Result / purpose |
|---|---|---|
| `/static/app-config.json` | — | `{servicesBasePath, appName}`; same-origin production API path and configured app name. Response is not cached. |
| `/currentsong` | optional `source` | Immediate playback snapshot. |
| `/poll_currentsong` | optional `source` | Long poll for playback changes; MPD waits up to 60s, Spotify heartbeat 15s. |
| `/ls` | `directory` (`.` for root) | Folder entries and track metadata. |
| `/search` | `pattern` | Library search in the same tree format. |
| `/library_refresh` | GET for status; POST JSON `directory`, `mode` | Start/poll MPD library refresh; see below. |
| `/cover` | `directory`, optional `response_type=redirect` | Folder artwork, served directly by default; fallback when missing. |
| `/favourites`, `/history`, `/randomset` | — | Saved directory lists. |
| `/generate_randomset` | optional `set_filter` | Generate 12-folder random set; `{result: "ok"}` on success. |
| `/add_favourite`, `/remove_favourite` | `directory` | Update favourites. |
| `/remove_history` | `directory`, or `url` and `stationuuid` | Remove folder or radio history entry. |
| `/addplay` | `directory`, `file`, or `url` with station metadata | Folder, single-file, or radio playback; see below. |
| `/play_file` | `file` | Replace queue with parent folder and play selected track. |
| `/queue_add` | `directory` | Append folder without starting playback or yielding Spotify. |
| `/queue` | — | `{queue: [...], current_id}`. |
| `/queue_play`, `/queue_remove` | `id` | Play or delete a queue entry by ID. |
| `/queue_clear` | — | Keep only the playing entry; empty queue when stopped. |
| `/play`, `/pause`, `/playpause`, `/next`, `/prev`, `/stop` | optional `source` | Transport controls; see below. |
| `/seek` | `position`, `source`, optional `track_id`, `file` | Seek in seconds, with optional track identity guards. |
| `/volume` | `value=0..100`, optional `source` | Set mixer volume. |
| `/search_radio` | `pattern` | Radio Browser search as `{tree: RadioStation[]}`. |
| `/radio_history` | — | Saved station details and recent station IDs. |
| `/toggleoutput` | `output` | Toggle an MPD output. |
| `/snapcastclients` | — | Snapcast client list. |
| `/togglesnapcastclient` | `id`, `muted=true\|false` | Set client mute state. |
| `/listfiles`, `/lsinfo`, `/status`, `/count` | endpoint-specific | Additional MPD queries. |
| `/debug/mpd_metrics` | — | MPD connection metrics. |
| `POST /power` | JSON `{"action":"off"}` or `{"action":"reboot"}` | Request app-host shutdown/reboot; see below. |

## Payloads

### Directory lists and queue

`/ls` and `/search` return `{tree: [...]}`. Each entry contains either:

- `directory`: full library-relative path; `count` has string `playhours`, `playtime` (seconds), and `songs`.
- `file`: full track path; optional lowercase `title`, `track`, `duration`, `artist`, `album` metadata.

`/favourites`, `/history`, `/randomset` return directory entries in `tree`, plus an `info` object. Missing MPD directories are omitted. History is newest first, maximum 50 folders.

Queue entries contain `id`, `pos`, `file`, `title`, `artist`, `album`, `duration`; radio `title` is the station display name. Queue actions use IDs rather than positions.

### Playback snapshot

`/currentsong` and `/poll_currentsong` combine MPD tags/status with computed fields:

- Raw tags: `file`, `Title`, `Artist`, `Album`, `Track`, `Id`, `Pos`.
- Status: `state` (`play|pause|stop`), `elapsed`, `duration`, `volume`, `consume`, playlist fields.
- Computed: `play`, `pause`, `stop`, `active`, `title`, `display_title`, `display_title_top`, `next_state` (`play|pause`, omitted when stopped).
- Additional: `outputs`; optional `snapcast_clients` (`id`, `name`, `connected`, `muted`); source-specific `source`, `albumart`, `volume_fixed`, `radio_name`, `radio_song`.

Missing/negative MPD volume indicates no mixer. Stopped local/Spotify snapshots retain metadata/artwork.

When `AL_SOLOIST_URL` is configured, `source` is `mpd|spotify`. Selected local Spotify supplies the usual playback fields, artwork in `albumart`, Spotify URI in `file`, and an empty outputs list. Spotify snapshots do not require live MPD. Fixed Spotify output reports `volume_fixed: true` and `volume: 100`.

### Radio

`/search_radio` returns station fields `name`, `favicon`, `bitrate`, `stationuuid`, `url` in `tree`.

`/radio_history` returns `radio_history` (station UUIDs, oldest first, maximum 12) and `stations` (UUID-to-station-detail map); missing data returns an empty list payload.

Radio snapshots expose stable `radio_name`, station name in `display_title`, URL in `display_title_top`, station favicon in `albumart`, and a distinct broadcast `Title` as `radio_song`. Empty song titles and titles equal to the station name are omitted.

## Playback mutations

- `/addplay?file=<library path>` appends one file and starts it; no folder-history entry. Absolute paths, `..` segments and URL schemes return 400; unknown files return 404.
- `/addplay?directory=<library folder>` replaces the entire queue and starts the folder. Failed clear/add returns an error without issuing play.
- `/addplay?url=<stream URL>&stationuuid=<UUID>&name=<display name>&favicon=<image URL>` replaces the queue with the stream and starts immediately. Station metadata/history is saved for `client_id`; display name is retained independently of broadcast tags. Failed clear/add does not issue play.
- `/play_file?file=<library path>` validates the track, replaces queue with its parent folder, and starts that track by its new ID. Invalid/missing tracks leave the queue untouched.
- `/queue_add?directory=<library folder>` appends tracks without clearing the queue, changing playback, or yielding Spotify.

Local Stop preserves queue/selection; Play after Stop restarts that track, Play after Pause resumes. `/playpause` also starts a stopped track. Playback actions disable consume mode, retaining completed/skipped tracks. Previous restarts above five seconds; otherwise goes back if possible. The first local track always restarts.

`/seek` accepts finite nonnegative seconds, clamped to duration, for playing/paused tracks without changing queue/state. `track_id` (MPD ID or Spotify URI) and `file` optionally guard identity; stale requests return 409. Spotify receives integer milliseconds. Stopped tracks and streams without known duration cannot be seeked.

Spotify controls apply only to the configured default MPD host/port (including loopback aliases). Next/Previous map to `skip_next`/`skip_prev`, except Previous seeks to zero above five seconds. Stop pauses and rewinds (also releases hardware in direct ALSA mode); Pause retains position. Rejections return 502, invalid volume 400, fixed-output volume changes 409. Starting MPD yields local Spotify; Spotify takeover preserves the MPD queue.

## Library refresh

`POST /library_refresh?mpd_server=<host:port>` requires JSON `{"directory":"Artist/Album","mode":"update"}`. `update` scans new/modified media; `rescan` also rereads unchanged media. Empty directory, `.` or `/` targets the whole library. Other paths must be library-relative, without traversal, URL schemes, NUL or line breaks.

Returns 202 with `{running: true, job_id: <positive integer>}`. `GET /library_refresh` polls the selected MPD directly, returning `{running, job_id}`; idle means `false` and `0`. Before reporting completion of a started or observed scan, the server invalidates cached folder-art lookups for that MPD server (including cached misses). No percentage is available. Scan commands run in MPD's background without changing playback or the queue. An existing scan returns 409; invalid input 400, unsupported method 405, non-JSON POST 415, MPD failures 502.

## Host power

`POST /power` requires `application/json`, exactly one object with `action` equal to `off` or `reboot`, and same-origin browser requests. Targets the app host/configured default MPD, not the UI-selected server.

Before the power command, interrupt any startup cue and attempt to pause local Soloist or local tracks; stop HTTP/HTTPS radio streams. Preserve queues and do not rewind paused tracks. Preparation failures are logged and **do not cancel shutdown/reboot**.

Returns 202 on accepted power command; 400 for invalid requests, 405 for other methods, 415 for non-JSON, 403 for cross-origin browser requests, 503 for power-command failure.

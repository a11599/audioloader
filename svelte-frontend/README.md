# audioloader – Svelte frontend

Svelte 5 + Vite + Tailwind 3 single-page web UI for **audioloader**, the thin Go
proxy in front of an [MPD](https://www.musicpd.org) server (see `../README.md`).
The UI talks to the audioloader Go backend over HTTP/JSON; MPD commands are
handled by the server.

- Plain JavaScript (no TypeScript), `jsconfig.json` has `checkJs` enabled.
- No router, no SvelteKit, no UI framework; navigation is a Svelte store.
- All runtime state lives in Svelte stores (`src/lib/stores`).
- Backend contract: **`../MPD_API_MAPPING.md`** (endpoint list, payload shapes,
  playback behaviour). Read it before changing any fetch code.

## Quick start

```bash
npm ci
npm run dev        # Vite dev server on http://localhost:5173, base '/'
npm run build      # production bundle into ./dist (base '/static/')
npm run preview
./build.sh         # build + copy into ../server/static for Go embedding
```

For `npm run dev` you need a running audioloader backend. `public/app-config.json`
points at `http://localhost:3400` (see "Configuration"). The backend must allow
cross-origin requests from the dev server, or use a Vite proxy / same-origin setup.
(Verify CORS handling in `../server/server.go` if dev requests fail.)

## Deployment model

- The Go server embeds `server/static/` and serves it from memory at **`/static/`**.
  Production builds use `base: '/static/'`. No web files are read from disk at runtime.
  The server generates `app-config.json` from its environment.
- `build.sh` builds the frontend, replaces `server/static/` with the bundle, and writes
  a same-origin `app-config.json`. Rebuild the Go binary to apply frontend changes.
- `public/assets/vinyl.webp` is the source for the embedded cover fallback.
  Actual music folder artwork is still read from the configured music library.
- `dist/` and `node_modules/` are git-ignored.

## Configuration

Navigation uses hash URLs such as `/static/#/folders?dir=Artist%2FAlbum`.
View changes, folder cards, and breadcrumbs add browser history entries; Back
and Forward restore the view, folder, and library search. Search typing updates
the current entry so it does not fill the history with individual keystrokes.
New navigation and browser Forward start at the top of the content area. Back
restores the position saved when leaving that history entry, after its content
finishes loading. User interaction cancels a pending scroll restoration.
Reloading or opening a navigation URL restores that location. URLs without a
route retain the saved starting view and folder. No server rewrite is required.

Two layers, both in `src/lib/stores/config.js`:

1. **`app-config.json`** (fetched at boot from `BASE_URL`, `no-store`):
   `servicesBasePath` – backend base URL, `""` = same origin;
   `appName` – display name, default `audioloader`. In production, the server
   supplies the name from `AL_APP_NAME` at runtime; a host-side `app-config.json`
   does not override it. App boot retries
   with 1,2,4,8 s backoff until it loads; views mount only once `config.loaded`.
2. **localStorage** runtime settings: `mpd_server` (default `localhost:6600`), `client_id`
   (default `guest`; the "user" owning favourites/history/random set), `list_from`,
   `last_directory`, `log`, plus UI prefs
   (theme, grid/list view mode, known users list).

`apiUrl(endpoint, params, {withClient, withPort})` builds every backend URL
(adds `mpd_server` unless `withPort` is false; `client_id` when `withClient`; all values URL-encoded).
**Always use it; never hand-build URLs.**

## Source layout

```
src/
  main.js                 mounts App, imports app.css + theme store
  App.svelte              responsive shell, boot (loadConfig -> startPolling), view switch
  app.css                 Tailwind layers + CSS variables for themes
  lib/
    stores/
      config.js           app-config + localStorage settings, apiUrl()
      mpd.js              playback state: snapshot (/currentsong) + long poll
                          (/poll_currentsong), 1 s local elapsed ticker, backoff,
                          transport commands, output + snapcast toggles
      content.js          folders/search/favourites/history/random/radio/queue API calls
      nav.js              `views` list + `currentView` store (default: history)
      ui.js, theme.js     grid/list preference; system/light/dark theme (data-theme on <html>)
    views/                one component per area: Folders, Random, Favorites, History,
                          Queue, Radio
    components/layout/    Sidebar (desktop), BottomNav (mobile), PlayerBar, UserSwitcher,
                          SnapcastMenu, ConnectionBanner
    components/ui/        MediaItem/MediaCollection (albums), StreamItem/StreamCollection
                          (radio), PlayVerification (confirm popup),
                          FavouriteButton, AddToQueueButton, ViewToggle, EmptyState, LoadingSkeleton
    actions/focusTrap.js  a11y action for modals
public/                   favicon, vinyl icons, dev app-config.json
```

## Key behaviours / gotchas

- **Playback state** is a *long poll* (server returns on the next MPD idle event or after 60 s);
  `POLL_MIN_DELTA` is 1 s between poll starts (anti hot-loop only), watchdog
  re-poll after 60 s, refresh on window focus if older than 30 s. Errors show the
  `ConnectionBanner` and trigger backoff + quick snapshot probes.
  MPD returns numbers as strings; `mpd.js::normalise` converts them.
- **Play button semantics:** the player bar sends `currentsong.next_state` (`play`/`pause`) as the command.
- **Play album** (`/addplay`) *clears the queue and plays*, after a confirm popup.
  Consume mode is disabled, so completed and skipped tracks remain in the queue.
  It also records history. Queue view can add single files, play/remove/clear entries.
- **Multi-user** is just `client_id`; `{#key $config.client_id}` in `App.svelte` remounts views on switch.
- The playback payload includes MPD outputs and optional Snapcast clients.
  The player dialog exposes Snapcast mute controls.
- Styling: Tailwind with semantic colour tokens (`surface-*`, `ink`, `accent-*`, `danger`, `warn`)
  backed by CSS variables so themes work. Use these, not raw colours. Mobile first;
  `md:` switches from BottomNav to Sidebar.

## Conventions for contributors (human or AI)

- Svelte 5 (`mount`, runes allowed) with classic `svelte/store` stores for shared state.
- Keep API knowledge in the stores, views stay presentational.
- Update `../MPD_API_MAPPING.md` if you change/consume an endpoint differently.
- `npm test` checks navigation with Node's built-in test runner; `npm run build`
  validates the production Svelte bundle. No linter is configured.

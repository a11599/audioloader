# Introduction

This is a heavily customized version of [Audioloader](https://github.com/krisek/audioloader) for my own needs that I uploaded in case someone else needs something similar.

> 🤖 Codex (GPT-6.1 Sol Medium) was used for all modifications of these customizations.

## Requirements

- Headless audio player controlled via web UI.
- Folder-based, album-oriented bit-perfect offline local audio playback. Works best when folders are arranged in an Artist → Album → Tracks scheme.
- Playback from internet radio.
- Lossless spotify connect target.
- Fixed 100% volume (designed for DAC/amplifier usage with external physical volume control).
- Lightweight, targeted for minimal Debian installation.

## Changes from Audioloader (16ca1eb)

### UI enhancements/changes

- Working browser navigation (forward/back buttons).
- Larger cards on mobile (scale down to 2 column layout).
- Larger click target for folder content drilldown.
- Seekable progress bar in local/Spotify playback.
- Folder/Spotify/Radio cover art/logo displayed in now playing bar with Spotify icon overlaying the cover when played through Spotify connect.
- Now playing bar keeps displaying the last played track even after playback stopped and has a fixed height so it won't change its dimensions regardless of content.
- Root folder is called `Music` instead of `.` to make it easier to click/tap on.
- Customizable app name on web UI.
- Folder name expansion (`~` works in environment variable-supplied paths).
- Mobile view hides the stop button instead of the previous track button.
- Previous track button goes to the start of the current track if position is within 5 seconds, otherwise it goes back to the previous track in the queue.
- Radio display name preserved throughout the queue and the now playing bar.
- Hidden folders (starting with `.`) hidden from folders view.

### Revamped queue handling

- Playing a folder will replace the queue with the tracks in the folder. Folders can still be added to the queue  with a dedicated action button.
- Playing a track from a folder will update the queue to include the entire folder and start playback from the selected track.
- Tracks played remain in the queue (previous/next track buttons work as expected).
- Stop does not clear the queue. Play resumes from the start of the last played track.
- Playing a radio channel clears the queue and starts the radio right away. Only play/stop control is available in radio mode.

### Spotify Soloist integration

- Auto-recovery (restart) on login failure when started up without active internet connection.
- Soloist client auto-update.
- Volume normalization and volume control disabled.

### Fixes, changes, removals

- Properly escape search for radio (fix spaces and other special characters).
- Power off / reboot from web UI in user selection dialog.
- Bandcamp/YouTube integration, Gnome shell extension, Android app removed from the source tree as they are not used and tested/maintained with these changes.
- All web UI frontend files packaged inside the server executable and served from memory.
- Replaced cover image filename Redis cache integration with a simple in memory cache within the server itself.
- Removed leftover/dead code and unused dependencies.

# Audioloader

Audioloader is a web based [Music Player Deamon](http://www.musicpd.org) (MPD) client with special focus on playing music organized in folders.

![Screenshot](screenshot.png)

The software has two components: a Go backend in `server/` and a responsive web user interface written in Svelte in `svelte-frontend/`.

The Go application is very thin, it does almost nothing but proxying requests towards the MPD server from the web client.

The application features multiple ways of selecting music from MPD and other sources (these are the six views of the web UI, see [Use](#use)):

1. selecting folders from a browser
2. creating a random set of folders to choose music from (useful for large music libraries)
3. marking folders as favorite
4. selecting folders from the history
5. managing the play queue
6. select radio station from the [radio-browser.info](http://radio-browser.info) community radio database

You can also search in the MPD database from the search bar of the folders view.

Running the Go application and serving the frontend on the same machine as MPD is the most straightforward option, though the setup isn't tied to a single host—you can just as easily run audioloader on a separate system. Any output method MPD supports will work. A common setup is installing everything on a Raspberry Pi or home server and configuring MPD with an HTTP stream output, letting you listen from any device.

If your MPD server has multiple outputs configured, you can toggle them directly from the app.

If you're using a Snapcast server (a great option for multi-room audio with MPD), the application will automatically query its clients so you can mute or unmute them right from the interface.

> ⚠️ I use audioloader as a standalone local player, the streaming/multiroom solution above has not been tested or verified in this fork. It may be broken or not well integrated with the changes.

# Installation

Binary packages are not provided, you need to compile and deploy manually. Use a Linux host for compilation and deployment.

1. Setup the development environment: Have `go`, `node`, `npm` and `git` installed. You may need some additional packages, although those should mostly be installed by Linux distributions by default. If you want to change functionality, you will also need `gcc` for some tests.

2. Setup the target environment and make sure ALSA outputs audio through the targeted device at the desired sample rates reliably. This app was developed for Debian 13 targets. It may work with other Linux flavors, but you might need to adjust the deployment scripts.

3. Create a user for the app (for example `music`). Setup [passwordless login](https://wiki.debian.org/Setup%20SSH%20Passwordless%20Login).

    The app needs passwordless `sudo` for deployment if you want the web UI to run on a privileged port (below 1024) and for the power off/reboot features. If you don't intend to use any of these, you can omit this step.

    For full functionality, add the following to `sudoers`:

    ```
    music ALL=(root) NOPASSWD: /usr/bin/systemctl --no-block poweroff
    music ALL=(root) NOPASSWD: /usr/bin/systemctl --no-block reboot
    music ALL=(root) NOPASSWD: /usr/sbin/setcap ^cap_net_bind_service=[+]ep /home/music/[.]local/share/audioloader/[.]incoming[.][A-Za-z0-9]+/audioloader$
    ```

    Replace `music` with the actual username. If you run into issues and want an agent to help with troubleshooting, it may be useful to grant total passwordless `sudo`.

    The app runs as a user service. To enable headless operation, enable user linger for this user:

    ```bash
    sudo loginctl enable-linger "$USER"
    ```

4. For a local all-in system install MPD on the target. Make sure MPD scanned your library and you can play tracks via MPD (use `mpc` for testing).

5. Download the Git repository and unpack it.

6. Create your local configuration.

    Copy the sample config file:

    ```bash
    cp deploy.local.env.example deploy.local.env
    ```

    Edit to match your target:

    ```ini
    DEPLOY_USER=music
    DEPLOY_HOST=audio-server
    DEPLOY_ALSA_CARD=CARD=plughw:AudioCard,DEV=0
    ```

    Replace `DEPLOY_USER` with the username created for the app, `DEPLOY_HOST` with the hostname, IP or SSH alias of the target. If you want to use Spotify connect, update `DEPLOY_ALSA_CARD` with the card and device ID of the audio device for the playback. Use `aplay -L` to list ALSA audio devices. Spotify outputs floating point samples, if the device does not support this format directly, use a device with the `plughw:` prefix to enable sample format conversion.

7. Compile and deploy the app to the target.

    Without Spotify connect integration:

    ```bash
    ./scripts/deploy.sh
    ```

    With Spotify connect integration:

    ```bash
    ./scripts/deploy-soloist.sh
    ```

    The deployment script checks the target architecture and compiles the appropriate binaries.

8. Set environment variables

    For audioloader, update `~/.local/share/audioloader/audioloader.env`:

    |Name|Default|Description|
    |----|-------|-----------|
    |`AL_CLIENT_DB`|`~/.config/audioloader/db`|Path to the app database.|
    |`AL_LIBRARY_PATH`|`~/Music`|Path to the audio library. Used for cover image lookup.|
    |`AL_MPD_HOST`|`localhost`|Hostname of the MPD server.|
    |`AL_MPD_PORT`|`6600`|Port of the MPD server.|
    |`AL_LISTENING_PORT`|`3400`|Port on which the audioloader web UI will be listening. For privileged ports (below 1024) the user must be given passwordless `sudo` so it can enable it for the compiled binary.|
    |`AL_LOG_LEVEL`|`info`|Audioloader log level. Possible values (in decreasing verbosity) are `debug`, `info`, `warn` and `error`.|
    |`AL_SNAPCAST_HOST`||URL of the snapcast server to get the list of clients.|
    |`AL_APP_NAME`|`audioloader`|App name displayed in the top left corner of the web UI. Use it to display something meaningful such as `Living room`.|
    |`AL_SOLOIST_URL`||Soloist websocket API address. Set by `./scripts/deploy-soloist.sh`.|
    |`AL_SOLOIST_YIELD_PATH`||Path of the yield file for ALSA audio. Set by `./scripts/deploy-soloist.sh`.|

    For simple use, set `AL_LIBRARY_PATH` if your library is outside `~/Music`. The server creates the client database directory automatically.

    Filesystem settings support a leading `~/`, which expands to the service user's home directory, including when values come from a systemd environment file.

    For Spotify connect, update `~/.local/share/audioloader/soloist/soloist.env`:

    |Name|Default|Description|
    |----|-------|-----------|
    |`SOLOIST_DEVICE_NAME`|<hostname>|The device will appear with this name in Spotify's devices menu. Set it to something meaningful such as `Living room`.|
    |`SOLOIST_API_KEY`||Your [Spotify Soloist API key](https://developer.spotify.com/dashboard/soloist).|
    |`SOLOIST_CACHE_MB`|`1024`|Maximum amount of cached data used by Soloist in MiB.|
    |`SOLOIST_FIXED_VOLUME`|`false`|Set to `true` to lock Spotify volume to 100%.|
    |`SOLOIST_INITIAL_VOLUME`|`50`|Initial volume of Spotify audio. Valid values are 0-100.|
    |`SOLOIST_ALSA_DEVICE`||ALSA device used for Spotify output. Set by `./scripts/deploy-soloist.sh`.|

    You need at least provide your API key in `SOLOIST_API_KEY`. Once you have set it, run `./scripts/deploy-soloist.sh` again to enable Soloist services.

9. Run audioloader

    The web UI, icons, and fallback artwork are embedded in the Go binary and served from memory at `/static/`. No separate web server is needed, but you can put one (nginx, Caddy) in front of it for HTTPS. When ran over HTTPS, the UI is installable as a PWA.

    Choose the MPD server in the web UI settings if you want to use something else than the default.

## systemd control

The deployment scripts install the following systemd units as user units:

- `audioloader.service`: The audioloader server. Starts automatically after each boot when network and mpd are up.
- `soloist.service`: The Spotify Soloist service acting as a Spotify connect target. Starts automatically after each boot when network and audioloader are up.
- `soloist-update.service`: Automatic update for Soloist client. Clients stop working after 90 days. This service fetches the new binary from Spotify if `soloist.service` exists due to client expiration.
- `soloist-login-check.timer`, `soloist-login-check.service`: Checks whether Soloist login has failed (most probably due to Internet connection being down). If it did, it restarts `soloist.service`.

## Updating a target

After making changes, run `./scripts/deploy.sh` or `./scripts/deploy-soloist.sh` (if the change affected Soloist integration) again.

Each deployment stages the new build, stops the service, and replaces the `current/` application directory. Only the current build is kept; settings and client data remain outside it. A failed startup returns an error and shows service logs. There is no retained release to roll back to.

You can also just create a build without deployment by using the `--build-only` argument. In this case, you also need to specify the target architecture with the `--arch <architecture>` argument. Supported architectures are `amd64`, `arm64` and `armhf`. The archive is written to `dist/audioloader-linux-<architecture>.tar.gz`.

After updating audioloader environment variables, restart it:

```bash
systemctl --user restart audioloader
```

Same for soloist environment variables: 

```bash
systemctl --user restart soloist.service
```

## Spotify Connect (optional)

See [SOLOIST.md](SOLOIST.md) for a Soloist Connect endpoint using a private Pulse-to-ALSA shim without a PulseAudio or PipeWire server. Audioloader switches between MPD and Spotify, displays Spotify track information, and forwards transport and volume controls to the selected source. A personal Soloist API key is required to activate it.

## You've been warned

No responsibility on my side for any damage. The application is intended to be used in friendly or appropriately protected network environment.

# Use

Open `http://<hostname>:3400` after starting the audioloader. Replace the port number with the one configured by `AL_LISTENING_PORT` (or omit it of you set it 80).

On a wide screen there is a sidebar with the six views, on a phone they are in a bottom bar. The player bar shows the currently playing song with the media controls, a volume control (only for Spotify if fixed volume is not enabled) and, if you have them, your Snapcast clients.

## The six views

- **Folders**: the directory browser, it speaks for itself. Folders with few sub-directories are shown with cover art, large ones as a list.
- **Random**: 12 random albums from your MPD database, important if you have a large library and you just want to listen to something. The set is persistent, but only one exists at the same time for a client; the refresh button generates a new one and the old one is lost.
- **Favorites**: the folders you marked as favorite, as many as you want.
- **History**: the last 50 loaded folders (this is the default view).
- **Queue**: what is waiting to be played. You can append tracks or folders using their `+` actions, and remove entries. Playing a folder or radio station replaces the queue. Completed and skipped tracks remain in the queue.
- **Radio**: search and load radio stations from the [radio-browser.info](http://radio-browser.info) community radio database. Clicking a station starts it immediately and replaces the queue, without a confirmation popup. The queue uses the selected station name; the now-playing bar shows that name first, the current song second when broadcast metadata is available, and the stream URL in the smaller third-row style. It uses the same station logo as the radio card. Recently played stations appear in the history.

## Settings

The user button opens the settings dialog. Everything here is stored on the device, except the user's favorites, history and random set, which are stored on the server.

- **User**: your id (the `client_id`). It identifies your history / random album selection and favorites on the server, so that you can use the application from several devices — and have separate lists for everybody in the family. You can pick an existing user or create a new one.
- **MPD server** (`host:port`): which MPD server this device talks to, default `localhost:6600`. (Tip: if you have a family, you can set up separate MPD server for everybody — it's not complicated.) Changing it reloads the views.
- **Theme**: system, light or dark.
- **Power**: Off or Reboot for the computer running Audioloader. These request `systemctl poweroff` or `reboot` through non-interactive sudo. The service user needs permission for those commands.

# Local development

> If for some reason you want to change this the old way instead of using a coding agent.

Run these commands from the repository root to build and start the backend with its embedded UI:

```bash
./svelte-frontend/build.sh  # installs frontend dependencies if needed
go -C server build -o ../audioloader .
AL_LISTENING_PORT=3400 ./audioloader
```

Open `http://localhost:3400/static/`. The backend runs in the foreground and logs to the terminal. It reads environment variables, not `.env` files; export any settings you need before starting it. MPD defaults to `localhost:6600`; select a reachable MPD server in the UI. Folder artwork requires the music library to be accessible to the backend at `AL_LIBRARY_PATH` (default `~/Music`). Client data defaults to `~/.config/audioloader/db`.

For live frontend development, leave the backend running and open a second terminal:

```bash
cd svelte-frontend
npm ci
npm run dev
```

Open `http://localhost:5173`. Vite reloads frontend changes automatically and uses the backend at `http://localhost:3400`, as configured in `svelte-frontend/public/app-config.json`. Test the power buttons through the embedded UI on port 3400: those endpoints require the same origin.

To refresh the embedded UI, stop the backend, rerun `./svelte-frontend/build.sh` from the repository root, rebuild the Go binary, and restart it. Backend code changes also require rebuilding and restarting.

Run checks from the repository root:

```bash
go -C server test ./...
npm test --prefix svelte-frontend
node --test scripts/*.test.mjs
```

The script tests use isolated fixtures and mocked host commands; they do not contact the deployment target or control real services. For Go race detection, use `go -C server test -race ./...` with a C compiler installed.

See [frontend development](svelte-frontend/README.md) and the [backend API reference](MPD_API_MAPPING.md). For a deployed systemd service, inspect logs with `journalctl --user -u audioloader.service --since "10 minutes ago"`.

# Support

There is no support provided for this fork of audioloader. If you find a bug, feel free to submit a PR via GitHub.

# About

The original audioloader application was created by Kristof Imre Szabo.
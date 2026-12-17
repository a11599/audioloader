# Spotify Connect through Soloist

The optional integration runs Spotify's Soloist daemon with the MIT-licensed
Pulse-to-ALSA shim from [alsa_soloist_connect](https://github.com/foonerd/alsa_soloist_connect).
There is no PulseAudio or PipeWire server. Soloist loads a private `libpulse.so.0`
with `LD_PRELOAD`; decoded audio goes to the configured ALSA device. The shim is
not installed over the system Pulse library.

## Install on the target host

Set `DEPLOY_USER`, `DEPLOY_HOST`, and `DEPLOY_ALSA_CARD` in `deploy.local.env` (see
[Installation](README.md#Installation)). Use the
target's complete ALSA device string, for example
`DEPLOY_ALSA_CARD=plughw:CARD=AudioCard,DEV=1` or `DEPLOY_ALSA_CARD=plughw:0,1`.
Deployment copies it unchanged, including the prefix and optional subdevice.
Use `plughw:` for sample-format conversion when the hardware does not accept floating point sample format.
Then run:

```bash
./scripts/deploy-soloist.sh
```

Deployment generates
`SOLOIST_ALSA_DEVICE=<DEPLOY_ALSA_CARD>` and applies it to new and existing
installations, preserving the API key and other Soloist settings.

Before any build or deployment, the script checks the target's Debian userspace
architecture over SSH. Soloist supports `amd64`, `arm64`, and `armhf`; other
architectures are rejected before building or changing the target. Detection
uses `dpkg --print-architecture`, so 32-bit ARM userspace on a 64-bit kernel gets
the ARM32 executable and ARMHF shim.

This builds and deploys Audioloader, downloads the matching Linux Soloist
binary directly from Spotify, verifies and installs shim release `0.2.13`, and
installs a systemd user service. It installs no operating-system packages.
`--build-only --arch arm64` (or `amd64` / `armhf`) builds the app and setup archives
without SSH or runtime downloads. The architecture must be specified explicitly.
Ordinary `./scripts/deploy.sh` updates the app while preserving the Soloist runtime.

The host is expected to have Debian 13, glibc 2.41, `libasound2t64`, `libatomic1`, and
a sound device. No glibc sideload or ELF patch is needed. The installer
checks the downloaded binary's runtime libraries before replacing a running
daemon and stops if a dependency is missing. It never installs dependencies.

## Add your own API key

Generate a personal key through Spotify's
[Soloist setup instructions](https://developer.spotify.com/documentation/soloist).
Edit this private file on `<hostname>`:

```text
~/.local/share/audioloader/soloist/soloist.env
```

Set `SOLOIST_API_KEY` to your key. The file is created with mode 0600; credentials
are never included in the repository or deployment archives. The new service
remains disabled until a key is provided. Then run deployment again:

```bash
./scripts/deploy-soloist.sh
```

To customize the name displayed in Spotify Connect, set this in the host's
`soloist.env`:

```ini
SOLOIST_DEVICE_NAME="Living Room"
```

Apply the change on the host with `systemctl --user restart soloist.service`.
Names containing spaces are supported, and updates preserve your configured name.
Fresh deployments initialize the name from `DEPLOY_HOST` in `deploy.local.env`.
If the setting is missing or empty, the launcher uses the system hostname.
Build-only archives leave the name empty so they work on any host.

Open Spotify on the same local network and choose your configured Connect device
name (`<hostname>` by default). Successful pairing stores the session in
`soloist/data/`. The private
environment file also controls the device name, ALSA device, initial volume, and
cache limit. Deployment selects the ALSA output using `DEPLOY_ALSA_CARD`.
Build-only archives leave the output blank; the launcher uses ALSA's `default`
device when `SOLOIST_ALSA_DEVICE` is missing or empty. Set that variable on the
host before activating a build-only installation if needed. The shim applies
Spotify's software volume unless fixed output is enabled. Use `plughw` for
Soloist so ALSA can convert floating-point samples if the sound card doesn't support it.
MPD can use `hw:<device-selector>` with `always_on "yes"` and
`close_on_pause "no"`,
the plugin will still be able to take over the sound device.

Loudness normalization is disabled. Before every Soloist start, the launcher
sets `audio.normalize_v2=false` in `data/settings/prefs` and each existing user
directory's `prefs` file, preserving unrelated settings and private file modes.
This preference workaround is described in
[Soloist issue #14](https://github.com/spotify/soloist/issues/14); the installed
binary has no normalization command-line option. A Soloist restart applies it.

### Amplifier volume control

Set `SOLOIST_FIXED_VOLUME=true` in the host's private `soloist.env`, then restart
`soloist.service`. New configuration templates enable this mode. Existing files
without the setting retain software volume control.

The launcher sets `APULSE_EXTERNAL_VOLUME=1` and zero output trim in the ALSA
shim, and starts Soloist with volume 100 regardless of `SOLOIST_INITIAL_VOLUME`.
Audio is sent at full level for adjustment on the playback device. Spotify's volume
slider can still move, but it does not attenuate the output. Audioloader displays
the effective level as 100, hides its volume control for Spotify, and rejects
Spotify volume-change requests. MPD volume controls are unaffected.

The launcher publishes the applied mode in `soloist/fixed-volume`, beside
`alsa.yield`. Audioloader reads this marker without accessing the private key.
Set `SOLOIST_FIXED_VOLUME=false` and restart Soloist to restore software volume
control; the launcher removes the marker and uses `SOLOIST_INITIAL_VOLUME` again.

## Playback and controls

Audioloader maintains a WebSocket connection to `ws://127.0.0.1:9878`. The port
stays on loopback; web clients use Audioloader's existing HTTP endpoints.

- When this Connect endpoint starts playing or buffering, Audioloader stops MPD
  without clearing its queue, temporarily disables its enabled ALSA outputs to
  release the sound card, and removes the ALSA yield file.
- Starting a folder, radio stream, queued track, or explicit MPD playback from
  Audioloader pauses local Spotify playback, creates `soloist/alsa.yield`, and
  waits for the shim to release ALSA, and restores MPD's previously enabled ALSA
  outputs before starting MPD. Originally disabled and non-ALSA outputs are
  preserved. Output names are saved in `soloist/mpd-outputs.json` so restoration
  survives an app restart or changed MPD output IDs.
- The now-playing bar shows Spotify's title, artists, album, artwork, elapsed
  time, and volume. Play, Pause, Previous, Next, and volume act on Spotify while
  it is selected. Stop pauses Spotify, seeks to the beginning, and releases ALSA;
  Soloist has no stop API. Pause retains the current position.
- Playback updates wake the HTTP long poll even though they are not MPD events.
  No browser needs to be open for Spotify to stop local playback.
- If Spotify transfers to another device, local controls never pause that other
  device. Requests for other MPD hosts or ports continue to control those MPD
  servers independently.

The installer adds `AL_SOLOIST_URL` and `AL_SOLOIST_YIELD_PATH` to the host's
`audioloader.env`. For manual configuration, the yield path must match
`APULSE_YIELD_PATH` used by the Soloist launcher. An absolute path is recommended;
Audioloader also expands a leading `~/` to the service user's home directory.
The integration operates on
`AL_MPD_HOST:AL_MPD_PORT`; localhost, IPv4 loopback, and IPv6 loopback aliases
are treated as the same local host. An empty `AL_SOLOIST_URL` disables it.

## Updates and stored files

`soloist-login-check.timer` checks login every 30 seconds. If the current daemon
logged a failed saved-session restoration and still reports `logged in: no`
after a 90-second startup grace period, it restarts Soloist to retry. An offline
boot therefore retries roughly every 90–120 seconds until login succeeds.
Healthy playback, first-time pairing, intentional logout without a failed login,
and manually stopped services are left alone. Checks share the runtime lock with
deployment and binary updates. Inspect recovery with
`journalctl --user -u soloist-login-check.service`.

Spotify builds expire after 90 days and exit with status 10. systemd then starts
`soloist-update.service`, which checks that this really was an expiry, downloads
the latest official binary, validates its archive, runtime libraries, and
`--version`, and atomically replaces the executable before starting Soloist again.
The updater retries failed downloads or validation every five minutes. It rejects
an unchanged expired binary to avoid a restart loop if the CDN still serves it.
Other failures, missing keys, normal shutdowns, and manual stops do not download
updates. No periodic download runs while Soloist is healthy.

Updates preserve the key, custom device name, ALSA configuration, device identity,
stored session, cache, and pinned shim. Only the current binary is retained.
The updater detects Debian's userspace architecture each time before downloading
the matching official build; unsupported architectures never trigger a download.
Manual deployment uses the same runtime lock to avoid concurrent replacement and
cancels a pending automatic updater.

Inspect automatic updates with `journalctl --user -u soloist-update.service`.
To cancel a failed update's pending retry, run
`systemctl --user stop soloist-update.service` on the host. A later expiry failure
will trigger it again.

```text
~/.local/share/audioloader/soloist/
  soloist.env       private configuration
  data/             Spotify session and device identity
  cache/            downloaded audio cache
  alsa.yield        handoff signal while MPD owns local playback
  mpd-outputs.json  enabled ALSA outputs reserved during Spotify playback
  current/
    soloist         official binary, downloaded on the host
    run-soloist.sh   launcher
    update-soloist.sh expiry-triggered binary updater
    platform.sh     shared architecture and download mapping
    check-soloist-login.sh failed session login recovery
    shim/           libpulse.so.0, LICENSE, and SOURCE_REVISION
```

The per-architecture shim SHA-256 pins are recorded in
[`scripts/platform.sh`](scripts/platform.sh), from upstream's
[`shim-v0.2.13` release](https://github.com/foonerd/alsa_soloist_connect/releases/tag/shim-v0.2.13).
The distribution retains its MIT
license and source revision. Soloist itself is never redistributed with our
source or release artifacts; the installer uses Spotify's official download.

## Verification

```bash
go -C server test -race ./...
npm --prefix svelte-frontend test
node scripts/install-soloist.test.mjs
node scripts/update-soloist.test.mjs
node scripts/check-soloist-login.test.mjs
./scripts/deploy-soloist.sh --build-only --arch arm64
```

Backend tests emulate Soloist's WebSocket API and MPD, including source handoff,
queue preservation, transport commands, rejected commands, metadata, inactive
Connect devices, and event-driven polling. Installer tests use local fixtures
and mocked downloads/services. Actual Spotify pairing and audible ALSA playback
require the operator's key and a post-installation check on the host.

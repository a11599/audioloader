# Spotify Connect through Soloist

Optional Spotify Connect playback through the official Soloist daemon. Uses PulseAudio (including PipeWire-Pulse) when available; otherwise uses the MIT [Pulse-to-ALSA shim](https://github.com/foonerd/alsa_soloist_connect). Implementation details: [STATUS.md](STATUS.md#soloist-implementation); HTTP controls: [API reference](MPD_API_MAPPING.md).

## Installation

Target requirements: Debian 13, MPD, glibc 2.41, `libasound2t64`, `libatomic1`, working ALSA output. Soloist supports Debian `amd64`, `arm64`, `armhf`; deployment detects userspace architecture before building. Missing runtime libraries abort installation; scripts never install OS packages.

Set private target values in ignored `deploy.local.env` (see [README](README.md#installation)):

```ini
DEPLOY_USER=music
DEPLOY_HOST=audio-server
DEPLOY_ALSA_CARD=plughw:CARD=AudioCard,DEV=0
```

When playing directly through ALSA, use the complete ALSA device string; it is copied unchanged. Prefer `plughw:` when hardware needs conversion from floating-point samples. Then run:

```bash
./scripts/deploy-soloist.sh
```

This builds/deploys Audioloader, downloads the matching official Soloist binary and pinned shim, and installs user systemd services. App-only `./scripts/deploy.sh` preserves Soloist. Offline packaging: `./scripts/deploy-soloist.sh --build-only --arch arm64` (also `amd64` or `armhf`); target-specific values remain blank.

## Private configuration

Generate a key using [Spotify's Soloist instructions](https://developer.spotify.com/documentation/soloist). Edit `~/.local/share/audioloader/soloist/soloist.env` on the target and set `SOLOIST_API_KEY`, then rerun deployment to activate. Until a key exists, the service stays disabled. The file is mode 0600; keys are excluded from source/archives.

| Setting | Behavior |
|---|---|
| `SOLOIST_API_KEY` | Required personal Soloist API key. |
| `SOLOIST_DEVICE_NAME` | Connect name; quote spaces. Fresh deploys use `DEPLOY_HOST`; blank uses hostname. |
| `SOLOIST_ALSA_DEVICE` | Complete PCM string from `DEPLOY_ALSA_CARD`; blank uses ALSA default. Set explicitly for build-only installs. |
| `SOLOIST_FIXED_VOLUME` | New configs default to `true`: full-level output controlled by the amplifier. Spotify's slider may move but has no effect; Audioloader hides its Spotify volume control. Set `false` for software volume. |
| `SOLOIST_INITIAL_VOLUME` | Initial software volume when fixed output is disabled. |
| `SOLOIST_CACHE_MB` | Soloist audio cache size limit in MB; template default 1024. |

Apply edits with `systemctl --user restart soloist.service`. Updates preserve the key and custom settings; deployment reapplies `DEPLOY_ALSA_CARD`. Loudness normalization is disabled on every start. MPD volume controls are unaffected by Soloist fixed output.

The installer configures Audioloader's `AL_SOLOIST_URL` and `AL_SOLOIST_YIELD_PATH`. Empty `AL_SOLOIST_URL` disables integration. For manual setup, use the loopback WebSocket API (`ws://127.0.0.1:9878`) and match the yield path to the launcher's `APULSE_YIELD_PATH`; `~/` is supported. Do not expose the WebSocket port to clients.

## Audio backend

`AL_AUDIO_BACKEND` in `audioloader.env` applies to both services: `auto` (default) probes `pactl info`, `pulse` requires a reachable server, `alsa` forces the original direct shim. Selection happens on service startup; after changing the setting or server availability, restart Audioloader and Soloist together. Runtime server failure does not seamlessly migrate a playing stream. `SOLOIST_ALSA_DEVICE` remains the direct fallback device.

In PipeWire mode, the supplied fixed-volume rule keeps marked Soloist streams at unity even if Spotify's slider moves. Audioloader also restores reported native-Pulse volume to 100. Plain PulseAudio lacks that PipeWire gain clamp; it relies on Audioloader's volume correction. Normalization remains disabled.

## Playback

Select the configured Connect device from Spotify on the same LAN. Audioloader stops MPD for Spotify takeover and pauses local Spotify for MPD playback, preserving the queue. With Pulse, the server owns the DAC continuously; direct ALSA uses the existing yield/restore handoff. MPD's direct output may use `always_on "yes"` and `close_on_pause "no"`.

The player bar shows Spotify metadata/artwork and transport controls. Pause retains position; Stop pauses and rewinds, also releasing ALSA in direct mode. Playback transferred to another Spotify device is left alone. MPD servers other than the configured default remain independent.

## Recovery and maintenance

- Failed saved-session login after offline startup is retried automatically, approximately every 90–120s. Healthy playback, first-time pairing, intentional logout and manual stops are left alone.
- Expired binaries trigger automatic download, validation, replacement and service restart; failed updates retry every five minutes. Healthy playback does not trigger periodic downloads. Settings, session/device identity, cache and pinned shim are preserved; only the current binary is retained.
- Logs: `journalctl --user -u soloist.service`, `-u soloist-login-check.service`, or `-u soloist-update.service`.
- Cancel pending update retries with `systemctl --user stop soloist-update.service`; a later expiry can trigger updates again.
- Runtime files live under `~/.local/share/audioloader/soloist/`: private `soloist.env`, persistent `data/` and `cache/`, generated handoff/state files, and `current/` binaries/scripts/shim. Retain `data/` to preserve pairing/device identity.
- Real Spotify pairing and audible ALSA playback require a configured key and an operator check; mock-test coverage and implementation invariants are recorded in [STATUS.md](STATUS.md).

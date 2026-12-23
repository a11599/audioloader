#!/usr/bin/env bash
# systemd supplies the private EnvironmentFile. Never source it or log its key.
set -euo pipefail
umask 077
ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
if [[ -z ${SOLOIST_API_KEY:-} ]]; then
  echo "Set SOLOIST_API_KEY in $ROOT/soloist.env before starting Soloist." >&2
  exit 78
fi
mkdir -p "$ROOT/data" "$ROOT/cache"
BACKEND=${AL_AUDIO_BACKEND:-auto}
case "$BACKEND" in
  auto|pulse)
    if command -v pactl >/dev/null && timeout 2 pactl info >/dev/null 2>&1; then
      BACKEND=pulse
    elif [[ $BACKEND == pulse ]]; then
      echo 'AL_AUDIO_BACKEND=pulse but no PulseAudio server is reachable.' >&2
      exit 78
    else
      BACKEND=alsa
    fi
    ;;
  alsa) ;;
  *) echo 'AL_AUDIO_BACKEND must be auto, pulse or alsa.' >&2; exit 78 ;;
esac
printf '%s\n' "$BACKEND" > "$ROOT/audio-backend.next"
mv -f -- "$ROOT/audio-backend.next" "$ROOT/audio-backend"
# Keep one operator setting in soloist.env. Publish the applied mode beside the
# yield file so Audioloader can discover it without reading the private key file.
SHIM_VOLUME_ENV=()
INITIAL_VOLUME=${SOLOIST_INITIAL_VOLUME:-50}
case "${SOLOIST_FIXED_VOLUME:-false}" in
  true|yes|1)
    SHIM_VOLUME_ENV=(APULSE_EXTERNAL_VOLUME=1 APULSE_OUTPUT_TRIM_DB=0)
    INITIAL_VOLUME=100
    printf '100\n' > "$ROOT/fixed-volume"
    echo 'Soloist output fixed at full level; use the amplifier volume control.' >&2
    ;;
  false|no|0)
    rm -f -- "$ROOT/fixed-volume"
    ;;
  *)
    echo 'SOLOIST_FIXED_VOLUME must be true or false.' >&2
    exit 78
    ;;
esac
# Soloist reads normalization from its Spotify preferences at startup, with
# per-user values overriding the global value. Preserve all unrelated settings.
PREFS_NEXT=
trap 'if [[ -n $PREFS_NEXT ]]; then rm -f -- "$PREFS_NEXT"; fi' EXIT
disable_normalization() {
  local prefs=$1
  mkdir -p -- "$(dirname -- "$prefs")"
  PREFS_NEXT=$(mktemp "$prefs.XXXXXXXX")
  if [[ -f $prefs ]]; then
    awk '!/^[[:space:]]*audio[.]normalize_v2[[:space:]]*=/' "$prefs" > "$PREFS_NEXT"
  fi
  printf 'audio.normalize_v2=false\n' >> "$PREFS_NEXT"
  mv -f -- "$PREFS_NEXT" "$prefs"
  PREFS_NEXT=
}
disable_normalization "$ROOT/data/settings/prefs"
shopt -s nullglob
for user_dir in "$ROOT/data/settings/Users/"*; do
  [[ -d $user_dir ]] || continue
  disable_normalization "$user_dir/prefs"
done
shopt -u nullglob
trap - EXIT
echo "Soloist loudness normalization disabled." >&2
ARGS=(
  --device-name "${SOLOIST_DEVICE_NAME:-$(hostname)}"
  --data-dir "$ROOT/data"
  --cache-dir "$ROOT/cache"
  --ws 127.0.0.1:9878
  --initial-volume "$INITIAL_VOLUME"
  --cache-size "${SOLOIST_CACHE_MB:-1024}"
)
if [[ $BACKEND == pulse ]]; then
  # Store the key through stdin, never in the native player's argv/environment.
  printf '%s\n' "$SOLOIST_API_KEY" | env -u SOLOIST_API_KEY \
    "$ROOT/current/soloist" setup-api-key --data-dir "$ROOT/data" >/dev/null
  FIXED=false
  [[ $INITIAL_VOLUME == 100 && -f $ROOT/fixed-volume ]] && FIXED=true
  echo 'Soloist audio backend: PulseAudio (including PipeWire-Pulse).' >&2
  # Keep the native player on the probed Pulse server rather than independently
  # choosing a PipeWire graph. No ALSA shim or hardware yield is needed here.
  exec env -u SOLOIST_API_KEY -u LD_PRELOAD -u LD_LIBRARY_PATH \
    -u APULSE_EXTERNAL_VOLUME -u APULSE_PLAYBACK_DEVICE -u APULSE_YIELD_PATH \
    PIPEWIRE_RUNTIME_DIR="$ROOT/pulse-only" \
    PULSE_PROP="${PULSE_PROP:+$PULSE_PROP }audioloader.fixed-volume=$FIXED" \
    "$ROOT/current/soloist" "${ARGS[@]}"
fi
ARGS+=(--api-key "$SOLOIST_API_KEY")
echo 'Soloist audio backend: direct ALSA shim.' >&2
unset PULSE_SERVER PIPEWIRE_RUNTIME_DIR
# Loading the shim from process startup also lets its constructor scrub the
# API-key argument. The key is removed from the daemon's inherited environment.
exec env -u SOLOIST_API_KEY -u APULSE_EXTERNAL_VOLUME \
  "${SHIM_VOLUME_ENV[@]}" \
  LD_PRELOAD="$ROOT/current/shim/libpulse.so.0" \
  LD_LIBRARY_PATH="$ROOT/current/shim" \
  APULSE_PLAYBACK_DEVICE="${SOLOIST_ALSA_DEVICE:-default}" \
  APULSE_YIELD_PATH="$ROOT/alsa.yield" \
  APULSE_MAX_TLENGTH_MS=500 \
  "$ROOT/current/soloist" "${ARGS[@]}"

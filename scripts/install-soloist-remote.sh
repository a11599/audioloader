#!/usr/bin/env bash
# This optional installer downloads upstream runtimes, never OS packages.
set -euo pipefail
umask 077
DEPLOY_USER=${1:?Pass the target username from deploy.local.env}
EXPECTED_ARCH=${2:?Pass the detected Debian architecture}
INSTALL="$HOME/.local/share/audioloader"
ROOT="$INSTALL/soloist"
if [[ $(id -un) != "$DEPLOY_USER" || $(dpkg --print-architecture) != "$EXPECTED_ARCH" ]]; then
  echo "This installer expects $DEPLOY_USER on Debian $EXPECTED_ARCH." >&2
  exit 1
fi
for command in wget tar sha256sum ldd systemctl flock cmp timeout journalctl; do
  if ! command -v "$command" > /dev/null; then
    echo "Missing $command. Ask the operator to install it before continuing." >&2
    exit 1
  fi
done
mkdir -p "$ROOT/data" "$ROOT/cache" "$HOME/.config/systemd/user"
chmod 700 "$ROOT" "$ROOT/data" "$ROOT/cache"
exec 9>"$ROOT/.runtime.lock"
flock -w 120 9
STAGING=$(mktemp -d "$ROOT/.staging.XXXXXXXX")
trap 'rm -rf -- "$STAGING"' EXIT
mkdir -p "$STAGING/setup" "$STAGING/download" "$STAGING/current/shim"
tar -xzf "$INSTALL/soloist-setup.tar.gz" -C "$STAGING/setup"
source "$STAGING/setup/platform.sh"
detect_platform
require_soloist_platform

# Soloist is downloaded directly from Spotify, never shipped in our artifacts.
wget -q --timeout=30 --tries=3 -O "$STAGING/download/soloist.tar.gz" \
  "https://soloist-builds.spotifycdn.com/soloist_release_$SOLOIST_ARCH.tar.gz"
tar -tzf "$STAGING/download/soloist.tar.gz" > /dev/null
mkdir "$STAGING/download/soloist"
tar -xzf "$STAGING/download/soloist.tar.gz" -C "$STAGING/download/soloist"
mapfile -t binaries < <(find "$STAGING/download/soloist" -type f -name soloist)
if (( ${#binaries[@]} != 1 )); then
  echo "Expected exactly one Soloist executable in the official archive." >&2
  exit 1
fi
install -m 755 "${binaries[0]}" "$STAGING/current/soloist"

# Published shim release, with a pinned digest for each supported architecture.
# MIT source: https://github.com/foonerd/alsa_soloist_connect/tree/shim-v0.2.13/shim
wget -q --timeout=30 --tries=3 -O "$STAGING/download/shim.tar.gz" \
  "https://github.com/foonerd/alsa_soloist_connect/releases/download/shim-v0.2.13/soloist-shim-0.2.13-$SHIM_ARCH.tar.gz"
printf '%s  %s\n' "$SHIM_SHA256" "$STAGING/download/shim.tar.gz" | sha256sum -c -
tar -xzf "$STAGING/download/shim.tar.gz" -C "$STAGING/current/shim"
install -m 755 "$STAGING/setup/run-soloist.sh" "$STAGING/current/run-soloist.sh"
install -m 755 "$STAGING/setup/update-soloist.sh" "$STAGING/current/update-soloist.sh"
install -m 644 "$STAGING/setup/platform.sh" "$STAGING/current/platform.sh"
install -m 755 "$STAGING/setup/check-soloist-login.sh" "$STAGING/current/check-soloist-login.sh"

# Check host compatibility before stopping either service. Debian 13 needs no
# private glibc, patchelf, PulseAudio, PipeWire, or Volumio components.
for binary in "$STAGING/current/soloist" "$STAGING/current/shim/libpulse.so.0"; do
  dependencies=$(ldd "$binary" 2>&1) || { echo "$dependencies" >&2; exit 1; }
  if [[ $dependencies == *'not found'* ]]; then
    echo "$dependencies" >&2
    echo "A runtime library is missing. Ask the operator to install it." >&2
    exit 1
  fi
done
"$STAGING/current/soloist" --version
if [[ ! -f $ROOT/soloist.env ]]; then
  install -m 600 "$STAGING/setup/soloist.env" "$ROOT/soloist.env"
else
  # Apply the deployment card while retaining credentials and other settings.
  # Build-only archives leave this blank and preserve the existing output.
  ALSA_DEVICE=$(sed -n 's/^SOLOIST_ALSA_DEVICE=//p' "$STAGING/setup/soloist.env")
  if [[ -n $ALSA_DEVICE ]]; then
    awk '!/^[[:space:]]*SOLOIST_ALSA_DEVICE[[:space:]]*=/' "$ROOT/soloist.env" > "$STAGING/soloist.env"
    printf 'SOLOIST_ALSA_DEVICE=%s\n' "$ALSA_DEVICE" >> "$STAGING/soloist.env"
    install -m 600 "$STAGING/soloist.env" "$ROOT/soloist.env"
  fi
fi
install -m 644 "$STAGING/setup/soloist.service" "$HOME/.config/systemd/user/soloist.service"
install -m 644 "$STAGING/setup/soloist-update.service" "$HOME/.config/systemd/user/soloist-update.service"
install -m 644 "$STAGING/setup/soloist-login-check.service" "$HOME/.config/systemd/user/soloist-login-check.service"
install -m 644 "$STAGING/setup/soloist-login-check.timer" "$HOME/.config/systemd/user/soloist-login-check.timer"
systemctl --user daemon-reload
systemctl --user stop soloist-update.service
systemctl --user stop soloist.service
rm -rf -- "$ROOT/current"
mv -- "$STAGING/current" "$ROOT/current"
rm -f -- "$ROOT/.restart-pending"

# Configure only the local integration; preserve the app's unrelated settings.
awk '!/^[[:space:]]*AL_SOLOIST_(URL|YIELD_PATH)[[:space:]]*=/' "$INSTALL/audioloader.env" > "$STAGING/audioloader.env"
printf 'AL_SOLOIST_URL=ws://127.0.0.1:9878\nAL_SOLOIST_YIELD_PATH=%s/alsa.yield\n' "$ROOT" >> "$STAGING/audioloader.env"
install -m 600 "$STAGING/audioloader.env" "$INSTALL/audioloader.env"
systemctl --user restart audioloader.service
rm -f -- "$INSTALL/soloist-setup.tar.gz"

if grep -q '^SOLOIST_API_KEY=.' "$ROOT/soloist.env"; then
  systemctl --user enable --now soloist.service
  systemctl --user enable --now soloist-login-check.timer
  for attempt in {1..20}; do
    if systemctl --user is-active --quiet soloist.service && "$ROOT/current/soloist" ctl status --ws 127.0.0.1:9878; then
      echo "Soloist Connect endpoint is ready. Select your configured device name in Spotify."
      exit 0
    fi
    sleep 1
  done
  journalctl --user -u soloist.service -n 40 --no-pager >&2
  exit 1
else
  systemctl --user disable soloist.service
  systemctl --user disable --now soloist-login-check.timer
  echo "Soloist and the ALSA shim are installed, but not activated."
  echo "Add your key to $ROOT/soloist.env (mode 600), then run:"
  echo "systemctl --user enable --now soloist.service"
fi

#!/usr/bin/env bash
# OnFailure runs this for all failures; only an expired build warrants a download.
set -euo pipefail
umask 077
ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
source "$ROOT/current/platform.sh"

expired() {
  local state result status
  state=$(systemctl --user show soloist.service -p ActiveState --value) || exit 1
  result=$(systemctl --user show soloist.service -p Result --value) || exit 1
  status=$(systemctl --user show soloist.service -p ExecMainStatus --value) || exit 1
  [[ $state == failed && $result == exit-code && $status == 10 ]]
}

if ! expired; then
  echo "Soloist did not fail with expiry status 10; no automatic update needed."
  exit 0
fi
detect_platform
require_soloist_platform

# Share a lock with manual installations so they cannot replace current together.
exec 9>"$ROOT/.runtime.lock"
flock -w 120 9
if ! expired; then exit 0; fi
invocation=$(systemctl --user show soloist.service -p InvocationID --value)
if [[ -z $invocation ]]; then echo "Could not identify Soloist's failed invocation." >&2; exit 1; fi
# If starting the already installed update failed, retry the start rather than
# download it again. Tie this marker to the failure so a future expiry is fresh.
if [[ -f $ROOT/.restart-pending && $(< "$ROOT/.restart-pending") == "$invocation" ]]; then
  systemctl --user start --no-block soloist.service
  rm -f -- "$ROOT/.restart-pending"
  exit 0
fi
STAGING=$(mktemp -d "$ROOT/.update.XXXXXXXX")
trap 'rm -rf -- "$STAGING"' EXIT
echo "Soloist expired; downloading the latest official $TARGET_ARCH build."
wget -q --timeout=30 --tries=3 -O "$STAGING/soloist.tar.gz" \
  "https://soloist-builds.spotifycdn.com/soloist_release_$SOLOIST_ARCH.tar.gz"
tar -tzf "$STAGING/soloist.tar.gz" > /dev/null
mkdir "$STAGING/unpacked"
tar -xzf "$STAGING/soloist.tar.gz" -C "$STAGING/unpacked"
mapfile -t binaries < <(find "$STAGING/unpacked" -type f -name soloist)
if (( ${#binaries[@]} != 1 )); then
  echo "Expected exactly one Soloist executable in the official archive." >&2
  exit 1
fi
install -m 755 "${binaries[0]}" "$STAGING/soloist"
dependencies=$(ldd "$STAGING/soloist" 2>&1) || { echo "$dependencies" >&2; exit 1; }
if [[ $dependencies == *'not found'* ]]; then
  echo "$dependencies" >&2
  echo "The new Soloist build needs a missing library; the old binary is unchanged." >&2
  exit 1
fi
"$STAGING/soloist" --version
if cmp -s "$STAGING/soloist" "$ROOT/current/soloist"; then
  echo "Spotify still serves the expired binary; leaving it unchanged until the next retry." >&2
  exit 1
fi

# The operator may have restarted or replaced Soloist during the download.
if ! expired; then
  echo "Soloist is no longer waiting for an expiry update; discarding the download."
  exit 0
fi
invocation=$(systemctl --user show soloist.service -p InvocationID --value)
if [[ -z $invocation ]]; then exit 1; fi
mv -fT -- "$STAGING/soloist" "$ROOT/current/soloist"
printf '%s\n' "$invocation" > "$ROOT/.restart-pending"
echo "Soloist binary updated; starting the service with its existing settings and session."
# Do not wait on the unit that triggered this OnFailure job: its ordering may
# require this oneshot to finish first. systemd handles the queued start.
systemctl --user start --no-block soloist.service
rm -f -- "$ROOT/.restart-pending"

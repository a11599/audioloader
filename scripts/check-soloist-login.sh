#!/usr/bin/env bash
# Recover a failed saved-session login even when the daemon has not exited.
set -euo pipefail
umask 077
ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
exec 9>"$ROOT/.runtime.lock"
# An installer or expiry updater owns the runtime while replacing it.
flock -n 9 || exit 0

service_state() {
  systemctl --user show soloist.service \
    --property=ActiveState --property=InvocationID --property=ActiveEnterTimestampMonotonic
}
snapshot=$(service_state)
active= invocation= started=
while IFS='=' read -r property value; do
  case "$property" in
    ActiveState) active=$value ;;
    InvocationID) invocation=$value ;;
    ActiveEnterTimestampMonotonic) started=$value ;;
  esac
done <<< "$snapshot"
[[ $active == active && $invocation =~ ^[[:xdigit:]]{32}$ && $started =~ ^[0-9]+$ ]] || exit 0

# Use monotonic time so clock corrections and offline boots do not affect grace.
now=$(awk '{printf "%.0f", $1 * 1000000}' /proc/uptime)
(( now - started >= 90000000 )) || exit 0
status=$(timeout 5 "$ROOT/current/soloist" ctl status --ws 127.0.0.1:9878 2>/dev/null) || true
grep -Eq '^[[:space:]]*logged in: no[[:space:]]*$' <<< "$status" || exit 0

# Restrict evidence to this process invocation. An unpaired device or an
# intentional logout must not become a restart loop. Never print journal data:
# older daemon versions may include private information there.
events=$(journalctl --user -q -u soloist.service \
  "_SYSTEMD_INVOCATION_ID=$invocation" --no-pager -o cat \
  --grep='restoring session|login failed:') || exit 0
grep -Fq 'restoring session' <<< "$events" || exit 0
grep -Fq 'login failed:' <<< "$events" || exit 0

# Recheck after CLI/journal queries in case the user stopped/restarted Soloist.
[[ $(service_state) == "$snapshot" ]] || exit 0
echo 'Soloist saved-session login failed; restarting to retry login.'
systemctl --user try-restart --no-block soloist.service

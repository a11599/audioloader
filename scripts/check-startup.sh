#!/usr/bin/env bash
# systemd runs this with the same EnvironmentFile as the application.
set -euo pipefail

PORT=${AL_LISTENING_PORT-3400}
if [[ ! $PORT =~ ^[0-9]{1,5}$ ]] || (( 10#$PORT < 1 || 10#$PORT > 65535 )); then
  echo "Invalid AL_LISTENING_PORT: $PORT" >&2
  exit 1
fi

for attempt in {1..20}; do
  if timeout 3 bash -c '
    exec 3<>/dev/tcp/127.0.0.1/"$1"
    printf "GET /static/ HTTP/1.0\r\nHost: localhost\r\n\r\n" >&3
    IFS= read -r response <&3
    [[ $response == HTTP/*\ 200\ * ]]
  ' bash "$PORT" 2>/dev/null; then
    echo "Audioloader passed its HTTP startup check on port $PORT."
    exit 0
  fi
  sleep 1
done

echo "Audioloader did not pass the HTTP startup check on port $PORT." >&2
exit 1

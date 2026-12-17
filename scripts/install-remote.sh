#!/usr/bin/env bash
# Run by deploy.sh on the target host, after the release archive has arrived.
set -euo pipefail

DEPLOY_USER=${1:?Pass the target username from deploy.local.env}
EXPECTED_ARCH=${2:?Pass the detected Debian architecture}
INSTALL="$HOME/.local/share/audioloader"
if [[ $(id -un) != "$DEPLOY_USER" || $(dpkg --print-architecture) != "$EXPECTED_ARCH" ]]; then
  echo "This installer expects $DEPLOY_USER on Debian $EXPECTED_ARCH." >&2
  exit 1
fi
if [[ $(loginctl show-user "$DEPLOY_USER" -p Linger --value) != yes ]]; then
  echo "Enable persistent user services first: sudo loginctl enable-linger $DEPLOY_USER" >&2
  exit 1
fi
systemctl --user show-environment > /dev/null
SETCAP=$(command -v setcap || true)
if [[ -z $SETCAP && -x /usr/sbin/setcap ]]; then
  SETCAP=/usr/sbin/setcap
fi
if [[ -z $SETCAP ]]; then
  printf '\033[1;33mWARNING: setcap is unavailable; the app will not be able to bind to ports below 1024. Install libcap2-bin to enable low ports.\033[0m\n' >&2
fi
mkdir -p "$INSTALL" "$HOME/.config/systemd/user"
STAGING=$(mktemp -d "$INSTALL/.incoming.XXXXXXXX")
trap 'rm -rf -- "$STAGING"' EXIT
tar -xzf "$INSTALL/incoming.tar.gz" -C "$STAGING"
chmod 755 "$STAGING/audioloader"
# A user service cannot grant itself this capability. Apply it to each new
# binary with the host's passwordless sudo; the app still runs as the target user.
if [[ -n $SETCAP ]] && ! sudo -n "$SETCAP" cap_net_bind_service=+ep "$STAGING/audioloader"; then
  printf '\033[1;33mWARNING: could not grant low-port permission; the app will not be able to bind to ports below 1024. Check sudo/setcap permissions to enable low ports.\033[0m\n' >&2
fi

# Preserve operator settings and data, including the configured listening port.
if [[ ! -f $INSTALL/audioloader.env ]]; then
  install -m 600 "$STAGING/audioloader.env" "$INSTALL/audioloader.env"
fi
install -m 644 "$STAGING/audioloader.service" "$HOME/.config/systemd/user/audioloader.service"

systemctl --user daemon-reload
systemctl --user enable audioloader.service
# Stop before replacing the application. Remove both the previous real directory
# and the old symlink/releases layout, keeping settings and db outside current.
systemctl --user stop audioloader.service
rm -rf -- "$INSTALL/current" "$INSTALL/releases"
rm -f -- "$INSTALL/current.next"
mv -- "$STAGING" "$INSTALL/current"
rm -f -- "$INSTALL/incoming.tar.gz"
# ExecStartPost checks HTTP using systemd's service environment. Restart waits for
# that check, so no inspection of the application's protected /proc files is needed.
if ! systemctl --user restart audioloader.service || ! systemctl --user is-active --quiet audioloader.service; then
  journalctl --user -u audioloader.service -n 40 --no-pager >&2
  exit 1
fi
echo "Audioloader started and passed its HTTP startup check."
echo "Settings: $INSTALL/audioloader.env"
echo "Application: $INSTALL/current"

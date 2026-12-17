#!/usr/bin/env bash
# Deploy Audioloader plus the optional Spotify Connect runtime to the configured host.
set -euo pipefail
ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"
if [[ ${1:-} == --help || ${1:-} == -h ]]; then
  echo "Usage: ./scripts/deploy-soloist.sh [--build-only --arch <Debian architecture>]"
  echo "Deploy to DEPLOY_HOST after detecting its architecture over SSH."
  echo "Build-only mode requires an explicit architecture and never contacts the host."
  exit 0
fi
source "$ROOT/scripts/deploy-config.sh"
parse_deploy_args "$@"
if [[ $BUILD_ONLY == false ]]; then
  load_soloist_deploy_config
fi
select_deploy_platform
require_soloist_platform

./scripts/deploy.sh "${@}"
STAGING=$(mktemp -d "$ROOT/dist/soloist-setup.XXXXXXXX")
trap 'rm -rf -- "$STAGING"' EXIT
cp deploy/soloist/soloist.env deploy/soloist/soloist.service deploy/soloist/soloist-update.service "$STAGING/"
if [[ $BUILD_ONLY == false ]]; then
  # Initialize the Connect name and apply the configured ALSA card.
  write_soloist_env "$STAGING/soloist.env"
fi
cp deploy/soloist/soloist-login-check.service deploy/soloist/soloist-login-check.timer "$STAGING/"
install -m 755 scripts/run-soloist.sh "$STAGING/run-soloist.sh"
install -m 644 scripts/platform.sh "$STAGING/platform.sh"
install -m 755 scripts/update-soloist.sh "$STAGING/update-soloist.sh"
install -m 755 scripts/check-soloist-login.sh "$STAGING/check-soloist-login.sh"
ARCHIVE="$ROOT/dist/soloist-setup.tar.gz"
tar -czf "$ARCHIVE" -C "$STAGING" .
if [[ $BUILD_ONLY == true ]]; then
  echo "Built $ARCHIVE (runtime downloads happen on the host)."
  exit 0
fi
SSH_OPTIONS=(-o BatchMode=yes -o ConnectTimeout=10)
scp "${SSH_OPTIONS[@]}" "$ARCHIVE" "$DEPLOY_USER@$DEPLOY_SCP_HOST:.local/share/audioloader/soloist-setup.tar.gz"
ssh "${SSH_OPTIONS[@]}" -l "$DEPLOY_USER" "$DEPLOY_HOST" "bash -s -- '$DEPLOY_USER' '$TARGET_ARCH'" < scripts/install-soloist-remote.sh

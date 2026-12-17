#!/usr/bin/env bash
# Build on the development machine; deploy to the configured Debian host.
set -euo pipefail

ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"

if [[ ${1:-} == --help || ${1:-} == -h ]]; then
  echo "Usage: ./scripts/deploy.sh [--build-only --arch <Debian architecture>]"
  echo "Deploy to DEPLOY_HOST after detecting its architecture over SSH."
  echo "Build-only mode requires an explicit architecture and never contacts the host."
  exit 0
fi
source "$ROOT/scripts/deploy-config.sh"
parse_deploy_args "$@"
if [[ $BUILD_ONLY == false ]]; then
  load_deploy_config
fi
select_deploy_platform

# Keep generated files and dependency caches inside the checkout.
export GOCACHE="$ROOT/.cache/go-build"
export GOMODCACHE="$ROOT/.cache/go-mod"
export GOPATH="$ROOT/.cache/go"
export GOTMPDIR="$ROOT/.cache/go-tmp"
export npm_config_cache="$ROOT/.cache/npm"
mkdir -p "$GOTMPDIR" "$ROOT/dist"

echo "Building Svelte frontend..."
(
  cd svelte-frontend
  npm ci --no-audit --no-fund
  ./build.sh
)

STAGING=$(mktemp -d "$ROOT/dist/package.XXXXXXXX")
trap 'rm -rf -- "$STAGING"' EXIT
echo "Building Linux $TARGET_ARCH backend..."
CGO_ENABLED=0 GOOS=linux GOARCH="$TARGET_GOARCH" GOARM="$TARGET_GOARM" go -C "$ROOT/server" build -trimpath -o "$STAGING/audioloader" .
cp deploy/audioloader.env "$STAGING/audioloader.env"
cp deploy/audioloader.service "$STAGING/audioloader.service"
install -m 755 scripts/check-startup.sh "$STAGING/check-startup.sh"
ARCHIVE="$ROOT/dist/audioloader-linux-$TARGET_ARCH.tar.gz"
tar -czf "$ARCHIVE" -C "$STAGING" .
echo "Built $ARCHIVE"

if [[ $BUILD_ONLY == true ]]; then
  exit 0
fi

ssh "${SSH_OPTIONS[@]}" -l "$DEPLOY_USER" "$DEPLOY_HOST" 'mkdir -p "$HOME/.local/share/audioloader"'
scp "${SSH_OPTIONS[@]}" "$ARCHIVE" "$DEPLOY_USER@$DEPLOY_SCP_HOST:.local/share/audioloader/incoming.tar.gz"
ssh "${SSH_OPTIONS[@]}" -l "$DEPLOY_USER" "$DEPLOY_HOST" "bash -s -- '$DEPLOY_USER' '$TARGET_ARCH'" < scripts/install-remote.sh

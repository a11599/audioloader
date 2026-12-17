#!/usr/bin/env bash
# Shared local deployment settings. Source after setting ROOT to the checkout.
parse_deploy_args() {
  BUILD_ONLY=false
  REQUESTED_ARCH=
  while (( $# )); do
    case "$1" in
      --build-only) BUILD_ONLY=true; shift ;;
      --arch)
        if (( $# < 2 )); then echo "--arch requires a Debian architecture." >&2; return 2; fi
        REQUESTED_ARCH=$2; shift 2 ;;
      *) echo "Unknown argument: $1; see --help." >&2; return 2 ;;
    esac
  done
  if [[ $BUILD_ONLY == true && -z $REQUESTED_ARCH ]]; then
    echo "Build-only mode requires --arch <Debian architecture>, e.g. --build-only --arch arm64." >&2
    return 2
  fi
  if [[ $BUILD_ONLY == false && -n $REQUESTED_ARCH ]]; then
    echo "--arch is only for --build-only; deployments detect the target architecture over SSH." >&2
    return 2
  fi
}

select_deploy_platform() {
  source "$ROOT/scripts/platform.sh"
  SSH_OPTIONS=(-o BatchMode=yes -o ConnectTimeout=10)
  if [[ $BUILD_ONLY == true ]]; then
    select_platform "$REQUESTED_ARCH"
  else
    local architecture
    architecture=$(ssh "${SSH_OPTIONS[@]}" -l "$DEPLOY_USER" "$DEPLOY_HOST" \
      "test \"\$(id -un)\" = '$DEPLOY_USER' && systemctl --user show-environment >/dev/null && dpkg --print-architecture") || return 1
    select_platform "$architecture"
  fi
}

load_deploy_config() {
  if [[ ! -f $ROOT/deploy.local.env ]]; then
    echo "Missing deploy.local.env. Copy deploy.local.env.example and set DEPLOY_USER and DEPLOY_HOST." >&2
    return 1
  fi
  DEPLOY_USER=
  DEPLOY_HOST=
  DEPLOY_ALSA_CARD=
  source "$ROOT/deploy.local.env"
  if [[ ! $DEPLOY_USER =~ ^[a-z_][a-z0-9_-]*\$?$ ]]; then
    echo "deploy.local.env must define DEPLOY_USER as a valid Linux username." >&2
    return 1
  fi
  if [[ ! $DEPLOY_HOST =~ ^[a-zA-Z0-9][a-zA-Z0-9._-]*$ && ! $DEPLOY_HOST =~ ^[0-9a-fA-F:]+:[0-9a-fA-F:]*$ ]]; then
    echo "deploy.local.env must define DEPLOY_HOST as an SSH hostname, alias, or IP address (without a username or port)." >&2
    return 1
  fi
  DEPLOY_SCP_HOST=$DEPLOY_HOST
  if [[ $DEPLOY_HOST == *:* ]]; then
    DEPLOY_SCP_HOST="[$DEPLOY_HOST]"
  fi
}

load_soloist_deploy_config() {
  load_deploy_config
  if [[ ! $DEPLOY_ALSA_CARD =~ ^[a-zA-Z0-9_][a-zA-Z0-9_:,=.-]*$ ]]; then
    echo "deploy.local.env must define DEPLOY_ALSA_CARD as a complete ALSA device string, such as plughw:CARD=AudioCard,DEV=0." >&2
    return 1
  fi
}

write_soloist_env() {
  sed '/^SOLOIST_DEVICE_NAME=/d; /^SOLOIST_ALSA_DEVICE=/d' "$ROOT/deploy/soloist/soloist.env" > "$1"
  printf 'SOLOIST_DEVICE_NAME=%s\nSOLOIST_ALSA_DEVICE=%s\n' \
    "$DEPLOY_HOST" "$DEPLOY_ALSA_CARD" >> "$1"
}

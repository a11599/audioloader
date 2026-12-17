#!/usr/bin/env bash
# Debian userspace architecture, Go cross-compilation, and pinned Soloist assets.
select_platform() {
  TARGET_ARCH=$1
  TARGET_GOARM=
  SOLOIST_ARCH=
  SHIM_ARCH=
  SHIM_SHA256=
  case "$TARGET_ARCH" in
    amd64)
      TARGET_GOARCH=amd64
      SOLOIST_ARCH=x86_64
      SHIM_ARCH=amd64
      SHIM_SHA256=4f9182f18ead4c61c1f8af524924a0aa4252d225a801bdd8c95faa81f9f8a15e
      ;;
    arm64)
      TARGET_GOARCH=arm64
      SOLOIST_ARCH=arm64
      SHIM_ARCH=arm64
      SHIM_SHA256=08e6fe299597392d19ccec9b49e83e3a22bf9022293ae41a3981d04815ebbed1
      ;;
    armhf)
      TARGET_GOARCH=arm; TARGET_GOARM=7
      SOLOIST_ARCH=arm32
      SHIM_ARCH=armhf
      SHIM_SHA256=c24f3851a097892fddb18171ae7c3201925e339d0827fb45589a02c33944d554
      ;;
    armel) TARGET_GOARCH=arm; TARGET_GOARM=5 ;;
    i386) TARGET_GOARCH=386 ;;
    ppc64el) TARGET_GOARCH=ppc64le ;;
    riscv64|s390x|loong64) TARGET_GOARCH=$TARGET_ARCH ;;
    mips64el) TARGET_GOARCH=mips64le ;;
    *) echo "Unsupported Debian architecture: $TARGET_ARCH" >&2; return 1 ;;
  esac
}

detect_platform() {
  local architecture
  architecture=$(dpkg --print-architecture) || return 1
  select_platform "$architecture"
}

require_soloist_platform() {
  if [[ -z $SOLOIST_ARCH ]]; then
    echo "Soloist and its ALSA shim are unavailable for Debian $TARGET_ARCH (supported: amd64, arm64, armhf)." >&2
    return 1
  fi
}

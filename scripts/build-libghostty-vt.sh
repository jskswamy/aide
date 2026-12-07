#!/usr/bin/env bash
set -euo pipefail

GHOSTTY_COMMIT="74d1983f27eb004ef442c8353bd703eba19c93b6"
GHOSTTY_SHA256="6e4c62593405c7fa53096c3ccba39b140cfe6d615ee59f01a7e09737da211fcd"
REQUIRED_ZIG_VERSION="0.17.1"

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CACHE_DIR="${ROOT_DIR}/.cache"
SRC_DIR="${CACHE_DIR}/ghostty-src-${GHOSTTY_COMMIT}"
OUT_BASE="${CACHE_DIR}/libghostty-vt"

usage() {
  cat <<EOF
Usage: $(basename "$0") [--target=<goos>/<goarch> | --target <goos>/<goarch> | <goos> <goarch> | --all]

Builds static libghostty-vt (${GHOSTTY_COMMIT}) into .cache/libghostty-vt/<goos>-<goarch>.
Set FORCE=1 to rebuild even when cached artifacts already exist.
Set ALLOW_ZIG_VERSION_MISMATCH=1 to bypass the Zig ${REQUIRED_ZIG_VERSION} version check.
EOF
}

if [ "$#" -eq 1 ] && { [ "$1" = "-h" ] || [ "$1" = "--help" ]; }; then
  usage
  exit 0
fi

require_zig() {
  if ! command -v zig >/dev/null 2>&1; then
    if command -v nix >/dev/null 2>&1 && [ -z "${IN_NIX_SHELL:-}" ] && [ -z "${NIX_BUILD_TOP:-}" ]; then
      exec nix --extra-experimental-features 'nix-command flakes' develop "$ROOT_DIR" --command "$0" "$@"
    fi
    echo "error: zig ${REQUIRED_ZIG_VERSION} not found on PATH (and nix devshell fallback unavailable)." >&2
    echo "Install Zig ${REQUIRED_ZIG_VERSION} or run inside 'nix develop'." >&2
    exit 1
  fi

  if [ "${ALLOW_ZIG_VERSION_MISMATCH:-0}" != "1" ]; then
    local zig_ver
    zig_ver="$(zig version 2>/dev/null || true)"
    if [ "${zig_ver}" != "${REQUIRED_ZIG_VERSION}" ]; then
      if command -v nix >/dev/null 2>&1 && [ -z "${IN_NIX_SHELL:-}" ] && [ -z "${NIX_BUILD_TOP:-}" ]; then
        exec nix --extra-experimental-features 'nix-command flakes' develop "$ROOT_DIR" --command "$0" "$@"
      fi
      echo "error: zig ${REQUIRED_ZIG_VERSION} required, found '${zig_ver:-unknown}' (set ALLOW_ZIG_VERSION_MISMATCH=1 to override or run inside 'nix develop')." >&2
      exit 1
    fi
  fi
}

require_zig "$@"

zig_target_for() {
  local goos="$1"
  local goarch="$2"
  case "${goos}/${goarch}" in
    darwin/arm64) echo "aarch64-macos" ;;
    darwin/amd64) echo "x86_64-macos" ;;
    linux/amd64)  echo "x86_64-linux-musl" ;;
    linux/arm64)  echo "aarch64-linux-musl" ;;
    *)
      echo "error: unsupported target ${goos}/${goarch} (supported: darwin/arm64, darwin/amd64, linux/amd64, linux/arm64)" >&2
      return 1
      ;;
  esac
}

verify_sha256() {
  local file="$1"
  local expected="$2"
  local actual=""
  if command -v sha256sum >/dev/null 2>&1; then
    actual="$(sha256sum "${file}" | awk '{print $1}')"
  elif command -v shasum >/dev/null 2>&1; then
    actual="$(shasum -a 256 "${file}" | awk '{print $1}')"
  else
    echo "error: neither sha256sum nor shasum found to verify tarball checksum" >&2
    return 1
  fi
  if [ "${actual}" != "${expected}" ]; then
    echo "error: SHA-256 mismatch for ${file}: got ${actual}, expected ${expected}" >&2
    return 1
  fi
}

ensure_source() {
  if [ -f "${SRC_DIR}/build.zig" ]; then
    return 0
  fi
  mkdir -p "${CACHE_DIR}"
  local tarball="${CACHE_DIR}/ghostty-${GHOSTTY_COMMIT}.tar.gz.tmp.$$"
  local tmpdir="${CACHE_DIR}/ghostty-src-${GHOSTTY_COMMIT}.tmp.$$"
  trap 'rm -rf "${tarball:-}" "${tmpdir:-}"' RETURN

  local url="https://github.com/ghostty-org/ghostty/archive/${GHOSTTY_COMMIT}.tar.gz"
  echo "Fetching Ghostty source (${GHOSTTY_COMMIT})..."
  if ! curl -sSfL -o "${tarball}" "${url}"; then
    rm -f "${tarball}"
    return 1
  fi
  if ! verify_sha256 "${tarball}" "${GHOSTTY_SHA256}"; then
    rm -f "${tarball}"
    return 1
  fi
  mkdir -p "${tmpdir}"
  if ! tar -xzf "${tarball}" -C "${tmpdir}" --strip-components=1; then
    rm -rf "${tarball}" "${tmpdir}"
    return 1
  fi
  rm -rf "${SRC_DIR}"
  mv "${tmpdir}" "${SRC_DIR}"
  rm -f "${tarball}"
  trap - RETURN
}

build_target() {
  local goos="$1"
  local goarch="$2"
  local zig_target
  zig_target="$(zig_target_for "${goos}" "${goarch}")"

  local prefix="${OUT_BASE}/${goos}-${goarch}"
  local lib_file="${prefix}/lib/libghostty-vt.a"
  local hdr_file="${prefix}/include/ghostty/vt.h"
  local pc_file="${prefix}/lib/pkgconfig/libghostty-vt-static.pc"

  if [ "${FORCE:-0}" != "1" ] && [ -f "${lib_file}" ] && [ -f "${hdr_file}" ] && [ -f "${pc_file}" ]; then
    echo "libghostty-vt (${goos}/${goarch}) cached at ${prefix}"
    return 0
  fi

  ensure_source
  mkdir -p "${prefix}"

  echo "Building libghostty-vt for ${goos}/${goarch} (${zig_target})..."
  (
    if [ "$(uname -s)" = "Darwin" ]; then
      unset SDKROOT DEVELOPER_DIR
      export PATH="/usr/bin:${PATH}"
    fi
    cd "${SRC_DIR}"
    GIT_CEILING_DIRECTORIES="${CACHE_DIR}" zig build \
      -Demit-lib-vt \
      -Demit-xcframework=false \
      -Doptimize=ReleaseFast \
      -Dtarget="${zig_target}" \
      --prefix "${prefix}"
  )

  if [ ! -f "${lib_file}" ] || [ ! -f "${hdr_file}" ] || [ ! -f "${pc_file}" ]; then
    echo "error: expected libghostty-vt artifacts missing in ${prefix}" >&2
    exit 1
  fi
}

targets=()
if [ "$#" -eq 0 ]; then
  targets+=("$(go env GOOS)/$(go env GOARCH)")
elif [ "$#" -eq 1 ]; then
  case "$1" in
    -h|--help)
      usage
      exit 0
      ;;
    --all)
      targets+=("darwin/arm64" "darwin/amd64" "linux/amd64" "linux/arm64")
      ;;
    --target=*)
      target_val="${1#--target=}"
      if [ -z "${target_val}" ]; then
        echo "error: --target= requires <goos>/<goarch>" >&2
        exit 1
      fi
      targets+=("${target_val}")
      ;;
    --target)
      echo "error: --target requires <goos>/<goarch>" >&2
      exit 1
      ;;
    *)
      targets+=("$1")
      ;;
  esac
elif [ "$#" -eq 2 ]; then
  if [ "$1" = "--target" ]; then
    targets+=("$2")
  else
    targets+=("$1/$2")
  fi
else
  usage >&2
  exit 1
fi

for target in "${targets[@]}"; do
  goos="${target%%/*}"
  goarch="${target##*/}"
  if [ -z "${goos}" ] || [ -z "${goarch}" ] || [ "${goos}" = "${target}" ]; then
    echo "error: invalid target ${target}; expected <goos>/<goarch>" >&2
    exit 1
  fi
  build_target "${goos}" "${goarch}"
done

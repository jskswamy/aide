#!/bin/sh
# Scoped pkg-config fallback for libghostty-vt when pkg-config is not installed.
# Returns flags ONLY when a libghostty-vt* package is requested, avoiding
# global CGO_LDFLAGS that pollute unrelated CGo/race builds (e.g. linux/arm64).
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$script_dir/.." && pwd)

goos=${GOOS:-$(go env GOOS)}
goarch=${GOARCH:-$(go env GOARCH)}
prefix="${LIBGHOSTTY_PREFIX:-$repo_root/.cache/libghostty-vt/${goos}-${goarch}}"

want_cflags=0
want_libs=0
has_libghostty=0
skip_next=0

for arg in "$@"; do
  if [ "$skip_next" -eq 1 ]; then
    skip_next=0
    continue
  fi
  case "$arg" in
    --version)
      printf '0.29.2\n'
      exit 0
      ;;
    --atleast-pkgconfig-version)
      skip_next=1
      ;;
    --atleast-pkgconfig-version=*)
      ;;
    --cflags|--cflags-only-I|--cflags-only-other)
      want_cflags=1
      ;;
    --libs|--libs-only-L|--libs-only-l|--libs-only-other)
      want_libs=1
      ;;
    --static|--exists|--print-errors|--short-errors|--errors-to-stdout|--silence-errors|--)
      ;;
    libghostty-vt*)
      has_libghostty=1
      ;;
  esac
done

if [ "$has_libghostty" -eq 0 ]; then
  exit 1
fi

out=""
if [ "$want_cflags" -eq 1 ]; then
  out="-I${prefix}/include -DGHOSTTY_STATIC"
fi
if [ "$want_libs" -eq 1 ]; then
  if [ -n "$out" ]; then
    out="$out ${prefix}/lib/libghostty-vt.a"
  else
    out="${prefix}/lib/libghostty-vt.a"
  fi
fi

if [ -n "$out" ]; then
  printf '%s\n' "$out"
fi

#!/bin/sh
# Builds the dual-version aide website:
#   /       -> latest stable release tag (e.g. v3.9.3)
#   /beta/  -> current working tree (v4 beta)
#
# Both versions include the shared topbar version switcher so visitors can
# switch between Stable and v4 Beta on any page.
#
# Usage:
#   nix develop .#site --command ./scripts/build-site.sh [--out site/public] [--base-url https://getaide.dev/]
set -eu

OUT="site/public"
BASE_URL="https://getaide.dev/"
STABLE_REF=""
BETA_LABEL="v4 beta"

while [ $# -gt 0 ]; do
	case "$1" in
	--out)
		[ $# -ge 2 ] || { echo "build-site: missing value for --out" >&2; exit 2; }
		OUT="$2"
		shift 2
		;;
	--base-url)
		[ $# -ge 2 ] || { echo "build-site: missing value for --base-url" >&2; exit 2; }
		BASE_URL="$2"
		shift 2
		;;
	--stable-ref)
		[ $# -ge 2 ] || { echo "build-site: missing value for --stable-ref" >&2; exit 2; }
		STABLE_REF="$2"
		shift 2
		;;
	--beta-label)
		[ $# -ge 2 ] || { echo "build-site: missing value for --beta-label" >&2; exit 2; }
		BETA_LABEL="$2"
		shift 2
		;;
	*)
		echo "usage: $0 [--out DIR] [--base-url URL] [--stable-ref TAG] [--beta-label LABEL]" >&2
		exit 2
		;;
	esac
done

case "$BASE_URL" in
*/) ;;
*) BASE_URL="${BASE_URL}/" ;;
esac

if [ -z "$STABLE_REF" ]; then
	STABLE_REF=$(git tag --list 'v*' --sort=-v:refname | grep -v '-' | head -n 1 || true)
fi
if [ -z "$STABLE_REF" ]; then
	echo "build-site: no stable release tag found; building current tree only at $BASE_URL" >&2
	hugo --source site --minify --baseURL "$BASE_URL" --destination "$OUT"
	exit 0
fi

# Resolves a path (relative to $PWD) to a canonical physical path using pure
# POSIX shell. Handles symlinks, ".", "..", duplicate slashes, and paths whose
# leaf or intermediate directories do not yet exist.
canon_path() {
	_cp_in=$1
	[ -n "$_cp_in" ] || return 1
	case "$_cp_in" in
	/*)
		_cp_cur="/"
		_cp_rest="${_cp_in#/}"
		;;
	*)
		_cp_cur=$(pwd -P)
		_cp_rest="$_cp_in"
		;;
	esac
	_cp_old_ifs=$IFS
	IFS='/'
	set -f
	for _cp_seg in $_cp_rest; do
		case "$_cp_seg" in
		"" | ".") continue ;;
		"..")
			if [ "$_cp_cur" != "/" ]; then
				_cp_cur=$(dirname "$_cp_cur")
			fi
			;;
		*)
			if [ "$_cp_cur" = "/" ]; then
				_cp_next="/$_cp_seg"
			else
				_cp_next="$_cp_cur/$_cp_seg"
			fi
			if [ -d "$_cp_next" ]; then
				_cp_cur=$(cd "$_cp_next" 2>/dev/null && pwd -P) || _cp_cur="$_cp_next"
			else
				_cp_cur="$_cp_next"
			fi
			;;
		esac
	done
	set +f
	IFS=$_cp_old_ifs
	printf '%s\n' "$_cp_cur"
}

ROOT_DIR=$(pwd -P)
[ -n "$OUT" ] || { echo "build-site: --out must not be empty" >&2; exit 2; }
OUT_CANON=$(canon_path "$OUT") || { echo "build-site: could not resolve --out path: $OUT" >&2; exit 2; }
case "$OUT_CANON" in
"" | "/" | "$ROOT_DIR")
	echo "build-site: refusing to clean unsafe --out path: $OUT_CANON" >&2
	exit 2
	;;
esac
case "$ROOT_DIR" in
"$OUT_CANON"/*)
	echo "build-site: refusing to clean ancestor of repository root: $OUT_CANON" >&2
	exit 2
	;;
esac

TMP=$(mktemp -d "${TMPDIR:-/tmp}/aide-dual-site.XXXXXX")
trap 'rm -rf "$TMP"' EXIT

mkdir -p "$TMP/stable"
git archive "$STABLE_REF" | tar -x -C "$TMP/stable"

[ -d "$TMP/stable/site" ] || { echo "build-site: $STABLE_REF does not contain site/" >&2; exit 1; }

# Inject the shared topbar version switcher and beta-aware 404 layout into
# the temporary stable checkout so both Stable (/) and v4 Beta (/beta/) render
# the exact same switcher and 404 recovery links.
cp "$ROOT_DIR/site/layouts/partials/topbar.html" "$TMP/stable/site/layouts/partials/topbar.html"
cp "$ROOT_DIR/site/layouts/404.html" "$TMP/stable/site/layouts/404.html"
cat >>"$TMP/stable/site/assets/css/site.css" <<'EOF'

/* Injected by scripts/build-site.sh for dual-version topbar switching. */
header.top .ver-switch { display: inline-flex; align-items: center; border: 1px solid var(--line); border-radius: 4px; overflow: hidden; font-family: var(--label); font-size: 11.5px; }
header.top .ver-switch a { display: inline-flex; align-items: center; padding: 3px 9px; gap: 0; min-height: auto; color: var(--muted); text-decoration: none; }
header.top .ver-switch a:hover { color: var(--ink); }
header.top .ver-switch a + a { border-left: 1px solid var(--line); }
header.top .ver-switch a.on { color: var(--accent); background: color-mix(in srgb, var(--accent) 12%, transparent); }
@media (pointer: coarse) { header.top .ver-switch a { min-height: 36px; } }
EOF

mkdir -p "$OUT_CANON"
find "$OUT_CANON" -mindepth 1 -delete

echo "build-site: building Stable ($STABLE_REF) -> $OUT_CANON ($BASE_URL)"
HUGO_PARAMS_SITECHANNEL="stable" \
HUGO_PARAMS_STABLELABEL="$STABLE_REF" \
HUGO_PARAMS_BETALABEL="$BETA_LABEL" \
HUGO_PARAMS_STABLEURL="$BASE_URL" \
HUGO_PARAMS_BETAURL="${BASE_URL}beta/" \
	hugo --source "$TMP/stable/site" --minify --baseURL "$BASE_URL" --destination "$OUT_CANON"

echo "build-site: building Beta ($BETA_LABEL) -> $OUT_CANON/beta (${BASE_URL}beta/)"
HUGO_PARAMS_SITECHANNEL="beta" \
HUGO_PARAMS_STABLELABEL="$STABLE_REF" \
HUGO_PARAMS_BETALABEL="$BETA_LABEL" \
HUGO_PARAMS_STABLEURL="$BASE_URL" \
HUGO_PARAMS_BETAURL="${BASE_URL}beta/" \
	hugo --source "$ROOT_DIR/site" --minify --baseURL "${BASE_URL}beta/" --destination "$OUT_CANON/beta"

echo "build-site: done (Stable: $BASE_URL, Beta: ${BASE_URL}beta/)"

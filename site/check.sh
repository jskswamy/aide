#!/bin/sh
# Checks the built website. Run from the repository root after the build:
#
#   nix develop .#site --command hugo --source site --minify
#   nix develop .#site --command site/check.sh [built-dir]
#   nix develop .#site --command site/check.sh --dual site/public --base-url https://getaide.dev/
#
# The built directory defaults to site/public. The guides are mounted from
# docs/ one file at a time (see site/hugo.toml); no copy step is in use.
# check_base_paths runs hugo itself, so hugo must be on PATH.
#
# Each check is one function. To add a check, add a function and call it at
# the bottom. A check prints what is wrong and exits 1.
set -eu

MODE=standalone
OUT=site/public
BASE_URL=""
DOCS_DATA=site/data/docs.yaml
SCENES_DATA=site/data/scenes.yaml

fail() {
	echo "FAIL $1" >&2
	[ -z "${2:-}" ] || echo "$2" >&2
	exit 1
}

while [ $# -gt 0 ]; do
	case "$1" in
	--dual)
		[ $# -ge 2 ] || fail setup "missing value for --dual"
		MODE=dual
		OUT="$2"
		shift 2
		;;
	--base-url)
		[ $# -ge 2 ] || fail setup "missing value for --base-url"
		BASE_URL="$2"
		shift 2
		;;
	-*)
		fail setup "unknown flag: $1"
		;;
	*)
		OUT="$1"
		shift
		;;
	esac
done

BASE_ORIGIN=""
BASE_PATH="/"
if [ "$MODE" = dual ]; then
	[ -n "$BASE_URL" ] || fail setup "--dual requires --base-url <url>"
	case "$BASE_URL" in
	*/) ;;
	*) BASE_URL="${BASE_URL}/" ;;
	esac
	case "$BASE_URL" in
	*://*)
		_rest=${BASE_URL#*://}
		_scheme=${BASE_URL%%://*}
		case "$_rest" in
		*/*)
			_host=${_rest%%/*}
			BASE_PATH="/${_rest#*/}"
			;;
		*)
			_host=$_rest
			BASE_PATH="/"
			;;
		esac
		BASE_ORIGIN="${_scheme}://${_host}"
		;;
	/*)
		BASE_ORIGIN=""
		BASE_PATH="$BASE_URL"
		;;
	*)
		fail setup "--base-url must be an absolute URL or root-relative path: $BASE_URL"
		;;
	esac
fi

# File names listed in docs.yaml, in order.
listed_files() {
	sed -n 's/.*file: *\([^ ,}]*\.md\).*/\1/p' "$DOCS_DATA"
}

# Listed files that exist in docs/.
published_files() {
	listed_files | while read -r f; do
		[ ! -f "docs/$f" ] || echo "$f"
	done
}

# Values of every href and src attribute in the HTML under $1, one per line.
# The minifier drops the quotes around simple values, so both forms are read.
link_targets() {
	find "$1" -name '*.html' -exec cat {} + |
		grep -oE '(href|src)=("[^"]*"|[^" >]+)' |
		sed -e 's/^[a-z]*=//' -e 's/^"//' -e 's/"$//'
}

# Fails unless page $1 has an element with id $2.
has_id() {
	grep -qF -e "id=\"$2\"" -e "id=$2 " -e "id=$2>" "$1"
}

# The built docs pages are exactly the published guides, and nothing else
# under docs/ reached the build.
check_page_set() {
	want=$(published_files | sed 's/\.md$//' | sort)
	got=$(for p in "$OUT"/docs/*/index.html; do
		[ -f "$p" ] || continue
		basename "$(dirname "$p")"
	done | sort)
	if [ "$want" != "$got" ]; then
		fail check_page_set "pages in docs.yaml (and docs/) but not built, or built but not listed:
$(printf '%s\n' "$want" "$got" | sort | uniq -u)"
	fi
	stray=$(find "$OUT" | grep -E 'superpowers|designs|specs|sandbox-findings|profiles-verification|contexts|tui-design-system' || true)
	[ -z "$stray" ] || fail check_page_set "unpublished docs in the build:
$stray"
	echo "ok   check_page_set ($(printf '%s\n' "$got" | grep -c .) pages)"
}

# Prints every link from a published guide, or from the README, to a
# published guide whose page or fragment is missing from the build.
anchor_errors() {
	published=$(published_files)
	{
		for f in $published; do
			grep -oE '\]\([A-Za-z0-9_-]+\.md(#[^)]*)?\)' "docs/$f" | sed "s|^|docs/$f |" || true
		done
		grep -oE '\]\(docs/[A-Za-z0-9_-]+\.md(#[^)]*)?\)' README.md | sed -e 's|(docs/|(|' -e 's|^|README.md |' || true
	} | sort -u | while read -r src link; do
		target=${link#"]("}
		target=${target%")"}
		file=${target%%#*}
		frag=
		case $target in *'#'*) frag=${target#*#} ;; esac
		# Links to unpublished files go to GitHub; they are not checked here.
		printf '%s\n' "$published" | grep -qxF "$file" || continue
		page="$OUT/docs/${file%.md}/index.html"
		if [ ! -f "$page" ]; then
			echo "$src: $target: page not built"
		elif [ -n "$frag" ] && ! has_id "$page" "$frag"; then
			echo "$src: $target: no id \"$frag\" on the page"
		fi
	done
}

# Every link between published guides, and from the README to one, lands on
# a built page and, when it has a fragment, on an id that exists there. Every
# internal link with a #fragment in the built HTML also lands on an existing
# id on its target page. No built docs page links to a .md file, except on GitHub.
html_fragment_errors() {
	find "$OUT" -name '*.html' | sort | while read -r src_page; do
		src_dir=${src_page#"$OUT"}
		src_dir=${src_dir%index.html}
		grep -oE 'href=("[^"]*#[^"]*"|[^" >]*#[^" >]*)' "$src_page" |
			sed -e 's/^href=//' -e 's/^"//' -e 's/"$//' | sort -u | while read -r href; do
			case $href in
			http://* | https://* | //* | mailto:* | javascript:*) continue ;;
			'#'*)
				frag=${href#\#}
				[ -z "$frag" ] || has_id "$src_page" "$frag" ||
					echo "${src_page#"$OUT/"}: $href: no id \"$frag\" on the page"
				;;
			*)
				path=${href%%#*}
				frag=${href#*#}
				[ -z "$frag" ] && continue
				case $path in
				/*) rel=${path#/} ;;
				*) rel="${src_dir#/}$path" ;;
				esac
				case $rel in
				'' | */) target="$OUT/${rel}index.html" ;;
				*.html) target="$OUT/$rel" ;;
				*) target="$OUT/$rel/index.html" ;;
				esac
				if [ ! -f "$target" ]; then
					echo "${src_page#"$OUT/"}: $href: target page not built ($target)"
				elif ! has_id "$target" "$frag"; then
					echo "${src_page#"$OUT/"}: $href: no id \"$frag\" on ${target#"$OUT/"}"
				fi
				;;
			esac
		done
	done
}

check_anchors() {
	bad=$(anchor_errors)
	[ -z "$bad" ] || fail check_anchors "$bad"
	hbad=$(html_fragment_errors)
	[ -z "$hbad" ] || fail check_anchors "$hbad"
	raw=$(link_targets "$OUT/docs" | grep -E '\.md($|#)' | grep -v '^https://github\.com/' | sort -u || true)
	[ -z "$raw" ] || fail check_anchors "links to .md files left in the built docs pages:
$raw"
	echo "ok   check_anchors"
}

# Prints every local link target under $1 that is wrong for base path $2
# (/aide/ or /): one that leaves the base path, or whose file is missing.
base_path_errors() {
	link_targets "$1" | sort -u | while read -r t; do
		case $t in
		https://example.org/*) t=${t#https://example.org} ;;
		//*) continue ;;
		/*) ;;
		*) continue ;;
		esac
		case $t in
		"$2"*) ;;
		*)
			echo "$t: outside $2"
			continue
			;;
		esac
		p=${t#"$2"}
		p=${p%%#*}
		p=${p%%\?*}
		case $p in '' | */) p=${p}index.html ;; esac
		[ -f "$1/$p" ] || echo "$t: no file $p in the build"
	done
}

# The site works under /aide/ (GitHub Pages) and under / (a custom domain),
# driven by baseURL alone, and builds cleanly for both beta and stable channels.
check_base_paths() {
	tmp=$(mktemp -d "${TMPDIR:-/tmp}/aide-site.XXXXXX")
	for base in /aide/ /; do
		if ! hugo --source site --minify --quiet --baseURL "https://example.org$base" --destination "$tmp/out"; then
			rm -rf "$tmp"
			fail check_base_paths "build failed for base path $base"
		fi
		bad=$(base_path_errors "$tmp/out" "$base")
		rm -rf "$tmp/out"
		if [ -n "$bad" ]; then
			rm -rf "$tmp"
			fail check_base_paths "with base path $base:
$bad"
		fi
	done
	if ! HUGO_PARAMS_SITECHANNEL="stable" \
		hugo --source site --minify --quiet --baseURL "https://example.org/" --destination "$tmp/stable"; then
		rm -rf "$tmp"
		fail check_base_paths "build failed for siteChannel=stable"
	fi
	bad=$(base_path_errors "$tmp/stable" "/")
	rm -rf "$tmp"
	if [ -n "$bad" ]; then
		fail check_base_paths "with siteChannel=stable:
$bad"
	fi
	echo "ok   check_base_paths"
}

# The listed guides that exist in docs/, in docs.yaml order, as "file|title".
published_pages() {
	sed -n 's/.*file: *\([^ ,}]*\.md\), *title: *\(.*[^ ]\) *}.*/\1|\2/p' "$DOCS_DATA" |
		while IFS='|' read -r f t; do
			[ ! -f "docs/$f" ] || echo "$f|$t"
		done
}

# Every docs page has one <h1> (the guide's own heading), a browser title
# taken from docs.yaml, and a sidebar that lists the published guides in
# docs.yaml order. Nothing in the build names a font or script CDN.
check_titles() {
	want_nav=$(published_pages | cut -d'|' -f2)
	published_pages |
		while IFS='|' read -r f t; do
			page="$OUT/docs/${f%.md}/index.html"
			n=$(grep -oE '<h1[ >]' "$page" | wc -l | tr -d ' ')
			[ "$n" = 1 ] || fail check_titles "$page: $n <h1> elements, want 1"
			grep -qF "<title>$t · aide</title>" "$page" ||
				fail check_titles "$page: <title> is not \"$t · aide\""
			# The page is cut down to its sidebar, then to the link texts in it.
			got_nav=$(tr '\n' ' ' <"$page" |
				sed -e 's/.*<nav class="\{0,1\}sidebar[^>]*>//' -e 's/<\/nav>.*//' |
				grep -oE '<a [^>]*>[^<]*' | sed 's/.*>//' || true)
			[ "$got_nav" = "$want_nav" ] ||
				fail check_titles "$page: sidebar links differ from docs.yaml:
$got_nav"
		done || exit 1
	cdn=$(grep -rlE 'fonts\.googleapis|jsdelivr|cdn\.' "$OUT" || true)
	[ -z "$cdn" ] || fail check_titles "CDN references in the build:
$cdn"
	echo "ok   check_titles"
}

# Built page $1 with every script element removed, cut so that each
# terminal starts a line at its data-scene attribute.
page_text() {
	tr '\n' ' ' <"$1" |
		sed -e 's/<\/script>/\
/g' |
		sed -e 's/<script.*//' |
		tr -d '\n' |
		sed -e 's/data-scene=/\
data-scene=/g' -e 's/&#34;/"/g' -e 's/&quot;/"/g' -e "s/&#39;/'/g" -e 's/&#43;/+/g'
	echo
}

# The text of the last step of scene $1 in scenes.yaml, escaped as HTML text.
last_step_text() {
	awk -v id="$1" '/^[A-Za-z]/ { on = ($0 == id ":") } on && /^  - / { last = $0 } END { print last }' "$SCENES_DATA" |
		sed -e "s/^[^']*'//" -e "s/'[^']*\$//" -e "s/''/'/g" -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'
}

# A reader without JavaScript sees every scene: each terminal on the homepage
# or features page holds the last line of its scene outside any script element.
# The hero's "works with" list is the agents aide can launch, which are the
# entries in internal/harness/harness.go that have a Sandbox module.
check_final_frames() {
	[ -f "$OUT/index.html" ] || fail check_final_frames "$OUT/index.html is not built"
	[ -f "$OUT/features/index.html" ] || fail check_final_frames "$OUT/features/index.html is not built"
	home=$(page_text "$OUT/index.html")
	all_scenes=$(printf '%s\n%s\n' "$home" "$(page_text "$OUT/features/index.html")")
	for id in $(grep -oE '^[A-Za-z]+:' "$SCENES_DATA" | tr -d ':'); do
		frame=$(printf '%s\n' "$all_scenes" | grep -E "^data-scene=\"?$id[\" >]" || true)
		[ -n "$frame" ] || fail check_final_frames "no terminal with data-scene=\"$id\" on the homepage or features page"
		last=$(last_step_text "$id")
		[ -n "$last" ] || fail check_final_frames "scene $id has no steps in $SCENES_DATA"
		printf '%s\n' "$frame" | grep -qF -e "$last" ||
			fail check_final_frames "scene $id: its last line is not in the page outside a script element:
$last"
	done
	want=$(awk '/^[[:space:]]*Name:/ { n = $2 } /^[[:space:]]*Sandbox:/ { print n }' internal/harness/harness.go | tr -d '",' | sort -u)
	agents_div=$(printf '%s\n' "$home" | grep -oE '<div class="?agents"?>.*' | sed 's/<\/div>.*//' || true)
	[ -n "$agents_div" ] || fail check_final_frames "no <div class=\"agents\"> element found on the homepage"
	got=$(printf '%s\n' "$agents_div" | grep -oE '<b>[^<]*' | sed 's/<b>//' | sort -u || true)
	# The hero names some agents and counts the rest ("and N more").
	more=$(printf '%s\n' "$agents_div" | grep -oE 'and [0-9]+ more' | grep -oE '[0-9]+' || echo 0)
	got_count=$(printf '%s\n' "$got" | grep -c . || true)
	want_count=$(printf '%s\n' "$want" | grep -c . || true)
	extra=$(printf '%s\n' "$got" | grep -vxF -e "$want" || true)
	[ -z "$extra" ] || fail check_final_frames "the hero names agents that internal/harness/harness.go does not launch: $(printf '%s' "$extra" | tr '\n' ' ')"
	[ $(( got_count + more )) -eq "$want_count" ] ||
		fail check_final_frames "the hero agent count ($got_count named + $more more) differs from internal/harness/harness.go ($want_count launchable agents)"
	echo "ok   check_final_frames"
}

# Outputs every href value inside <nav class="ver-switch">...</nav> on page $1.
ver_switch_links() {
	tr '\n' ' ' <"$1" |
		awk '{
			s = $0
			while (match(s, /<nav[^>]*class="?ver-switch[" >]/)) {
				s = substr(s, RSTART)
				end = index(s, "</nav>")
				if (end == 0) { print s; break }
				print substr(s, 1, end + 5)
				s = substr(s, end + 6)
			}
		}' |
		grep -oE 'href=("[^"]*"|[^" >]+)' |
		sed -e 's/^href=//' -e 's/^"//' -e 's/"$//' || true
}

# Prints HTML of page $1 with every <nav class="ver-switch">...</nav> removed.
strip_ver_switch() {
	tr '\n' ' ' <"$1" |
		awk '{
			s = $0
			while (match(s, /<nav[^>]*class="?ver-switch[" >]/)) {
				printf "%s", substr(s, 1, RSTART - 1)
				s = substr(s, RSTART)
				end = index(s, "</nav>")
				if (end == 0) { s = ""; break }
				s = substr(s, end + 6)
			}
			print s
		}'
}

# Prints every href/src value from HTML read on stdin, one per line.
extract_targets() {
	grep -oE '(href|src)=("[^"]*"|[^" >]+)' |
		sed -e 's/^[a-z]*=//' -e 's/^"//' -e 's/"$//' || true
}

# Normalizes "." and ".." segments in a root-relative path.
normalize_path() {
	awk -v p="$1" 'BEGIN {
		lead = (substr(p, 1, 1) == "/") ? "/" : ""
		trail = (length(p) > 1 && substr(p, length(p), 1) == "/") ? "/" : ""
		n = split(p, a, "/")
		m = 0
		for (i = 1; i <= n; i++) {
			if (a[i] == "" || a[i] == ".") continue
			if (a[i] == "..") {
				if (m > 0) m--
				continue
			}
			out[++m] = a[i]
		}
		res = lead
		for (i = 1; i <= m; i++) {
			if (i > 1) res = res "/"
			res = res out[i]
		}
		if (m > 0 && trail == "/") res = res "/"
		print res
	}'
}

# Verifies required dual-version pages exist under both stable (/) and beta (/beta/).
check_dual_pages() {
	missing=""
	for p in index.html features/index.html 404.html beta/index.html beta/features/index.html beta/404.html; do
		[ -f "$OUT/$p" ] || missing="${missing}$p missing
"
	done
	for f in $(published_files); do
		slug=${f%.md}
		for prefix in "docs" "beta/docs"; do
			p="$prefix/$slug/index.html"
			[ -f "$OUT/$p" ] || missing="${missing}$p missing
"
		done
	done
	[ -z "$missing" ] || fail check_dual_pages "$missing"
	count=$(published_files | grep -c .)
	echo "ok   check_dual_pages (core + $count docs pages in stable and beta)"
}

# Verifies one local URL $2 referenced from page $1 (relative dir $3).
# If $4 is "beta-only", rejects links that escape ${BASE_PATH}beta/.
# Prints error lines to stdout.
check_one_dual_link() {
	_src_page=$1
	_raw=$2
	_src_rel_dir=$3
	_scope=$4
	case "$_raw" in
	"" | mailto:* | javascript:* | data:* | tel:* | //*) return 0 ;;
	'#'*)
		_frag=${_raw#\#}
		[ -z "$_frag" ] || has_id "$_src_page" "$_frag" ||
			echo "${_src_page#"$OUT/"}: $_raw: no id \"$_frag\" on the page"
		return 0
		;;
	esac
	_local=""
	case "$_raw" in
	http://* | https://*)
		if [ -n "$BASE_ORIGIN" ]; then
			case "$_raw" in
			"$BASE_ORIGIN") _local="/" ;;
			"$BASE_ORIGIN"/*) _local=${_raw#"$BASE_ORIGIN"} ;;
			*) return 0 ;;
			esac
		else
			return 0
		fi
		;;
	/*)
		_local=$_raw
		;;
	[a-zA-Z]*:*)
		return 0
		;;
	*)
		_local="${BASE_PATH}${_src_rel_dir}${_raw}"
		;;
	esac
	_frag=""
	case "$_local" in *'#'*) _frag=${_local#*#} ;; esac
	_no_frag=${_local%%#*}
	_path_only=${_no_frag%%\?*}
	_path_only=$(normalize_path "$_path_only")
	case "$_path_only" in
	"$BASE_PATH"*) ;;
	"${BASE_PATH%/}")
		if [ "$BASE_PATH" = "/" ]; then
			_path_only="/"
		else
			_path_only="$BASE_PATH"
		fi
		;;
	*)
		echo "${_src_page#"$OUT/"}: $_raw: outside base path $BASE_PATH"
		return 0
		;;
	esac
	if [ "$_scope" = beta-only ]; then
		case "$_path_only" in
		"${BASE_PATH}beta/"* | "${BASE_PATH}beta") ;;
		*)
			echo "${_src_page#"$OUT/"}: $_raw: beta link leaves ${BASE_PATH}beta/"
			return 0
			;;
		esac
	fi
	_rel=${_path_only#"$BASE_PATH"}
	case "$_rel" in
	"" | */) _target="$OUT/${_rel}index.html" ;;
	*)
		if [ -f "$OUT/$_rel" ]; then
			_target="$OUT/$_rel"
		else
			_target="$OUT/${_rel}/index.html"
		fi
		;;
	esac
	if [ ! -f "$_target" ]; then
		echo "${_src_page#"$OUT/"}: $_raw: missing file ${_target#"$OUT/"}"
	elif [ -n "$_frag" ] && ! has_id "$_target" "$_frag"; then
		echo "${_src_page#"$OUT/"}: $_raw: no id \"$_frag\" on ${_target#"$OUT/"}"
	fi
}

check_dual_links_all() {
	find "$OUT" -name '*.html' | sort | while read -r src_page; do
		rel_page=${src_page#"$OUT/"}
		case "$rel_page" in
		*/*) src_rel_dir="${rel_page%/*}/" ;;
		*) src_rel_dir="" ;;
		esac
		case "$rel_page" in
		beta/*) scope=beta-only ;;
		*) scope=any ;;
		esac
		# Check switcher links separately (allowed to cross between stable and beta).
		vlinks=$(ver_switch_links "$src_page")
		if [ -z "$vlinks" ]; then
			echo "$rel_page: missing .ver-switch links"
		else
			printf '%s\n' "$vlinks" | sort -u | while read -r href; do
				[ -n "$href" ] || continue
				check_one_dual_link "$src_page" "$href" "$src_rel_dir" any
			done
		fi
		# Check all remaining href/src targets on the page.
		strip_ver_switch "$src_page" | extract_targets | sort -u | while read -r target; do
			[ -n "$target" ] || continue
			check_one_dual_link "$src_page" "$target" "$src_rel_dir" "$scope"
		done
	done
}

# Verifies every local href/src and #fragment across the dual output resolves
# inside $OUT, every beta page keeps non-switcher links inside ${BASE_PATH}beta/,
# and every .ver-switch link in both stable and beta resolves to a built file.
check_dual_links() {
	errs=$(check_dual_links_all)
	[ -z "$errs" ] || fail check_dual_links "$errs"
	echo "ok   check_dual_links"
}

# Verifies the root 404.html carries the beta-aware recovery script.
check_dual_404() {
	[ -f "$OUT/404.html" ] || fail check_dual_404 "$OUT/404.html is not built"
	grep -qF 'new URL' "$OUT/404.html" ||
		fail check_dual_404 "$OUT/404.html is missing the beta-aware recovery script (new URL)"
	echo "ok   check_dual_404"
}

[ -d "$OUT" ] || fail setup "$OUT does not exist; build the site first"

if [ "$MODE" = dual ]; then
	check_dual_pages
	check_dual_links
	check_dual_404
else
	check_page_set
	check_anchors
	check_base_paths
	check_titles
	check_final_frames
fi

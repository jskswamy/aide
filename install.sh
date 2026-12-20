#!/bin/sh
set -e

# aide installer
# Usage:
#   curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | sh
#   curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | sudo INSTALL_DIR=/usr/local/bin sh
#   curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | VERSION=beta sh
#   curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | VERSION=v4.0.0-beta.1 sh

REPO="jskswamy/aide"
BINARY="aide"
INSTALL_DIR="${INSTALL_DIR:-./bin}"

log() { echo "aide-installer: $*"; }
fail() { echo "aide-installer: ERROR: $*" >&2; exit 1; }

# Detect OS
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$OS" in
    darwin|linux) ;;
    *) fail "unsupported OS: $OS (supported: macOS, Linux)" ;;
esac

# Detect architecture
ARCH=$(uname -m)
case "$ARCH" in
    x86_64)       ARCH="amd64" ;;
    arm64|aarch64) ARCH="arm64" ;;
    *) fail "unsupported architecture: $ARCH" ;;
esac

# Return the first non-draft prerelease tag_name from GitHub releases JSON on stdin.
parse_beta_tag() {
    if command -v jq >/dev/null 2>&1; then
        jq -r 'map(select((.draft | not) and .prerelease and ((.tag_name // "") != ""))) | .[0].tag_name // empty'
    elif command -v python3 >/dev/null 2>&1; then
        python3 -c 'import json,sys; print(next((r.get("tag_name","") for r in json.load(sys.stdin) if not r.get("draft") and r.get("prerelease") and r.get("tag_name")), ""))'
    else
        awk '
            function reset() { tag = ""; draft = 0; prerelease = 0 }
            function flush() {
                if (prerelease && !draft && tag != "") {
                    print tag
                    exit
                }
                reset()
            }
            BEGIN { depth = 0; in_str = 0; esc = 0; obj = ""; reset() }
            {
                line = $0
                n = length(line)
                for (i = 1; i <= n; i++) {
                    c = substr(line, i, 1)
                    if (in_str) {
                        if (esc) { esc = 0 }
                        else if (c == "\\") { esc = 1 }
                        else if (c == "\"") { in_str = 0 }
                        if (depth == 1) obj = obj c
                    } else {
                        if (c == "\"") {
                            in_str = 1
                            if (depth == 1) obj = obj c
                        } else if (c == "{") {
                            depth++
                            if (depth == 1) { obj = ""; reset() }
                        } else if (c == "}") {
                            if (depth == 1) {
                                if (match(obj, /"tag_name"[[:space:]]*:[[:space:]]*"[^"]*"/)) {
                                    t = substr(obj, RSTART, RLENGTH)
                                    sub(/.*"tag_name"[[:space:]]*:[[:space:]]*"/, "", t)
                                    sub(/".*/, "", t)
                                    tag = t
                                }
                                if (obj ~ /"draft"[[:space:]]*:[[:space:]]*true([^A-Za-z0-9_]|$)/) draft = 1
                                if (obj ~ /"prerelease"[[:space:]]*:[[:space:]]*true([^A-Za-z0-9_]|$)/) prerelease = 1
                                flush()
                            }
                            depth--
                        } else if (depth == 1) {
                            obj = obj c
                        }
                    }
                }
            }
        '
    fi
}

# Determine version
if [ -z "$VERSION" ]; then
    log "fetching latest version..."
    VERSION=$(curl -sSfL "https://api.github.com/repos/${REPO}/releases/latest" | grep '"tag_name"' | sed -E 's/.*"([^"]+)".*/\1/')
    if [ -z "$VERSION" ]; then
        fail "could not determine latest version"
    fi
elif [ "$VERSION" = "beta" ]; then
    log "fetching latest beta version..."
    VERSION=$(curl -sSfL "https://api.github.com/repos/${REPO}/releases" | parse_beta_tag)
    if [ -z "$VERSION" ]; then
        fail "could not find a beta pre-release"
    fi
fi
log "version: $VERSION"

# Download
ARCHIVE="aide_${VERSION#v}_${OS}_${ARCH}.tar.gz"
URL="https://github.com/${REPO}/releases/download/${VERSION}/${ARCHIVE}"
CHECKSUM_URL="https://github.com/${REPO}/releases/download/${VERSION}/sha256sums.txt"

TMPDIR=$(mktemp -d)
trap 'rm -rf "$TMPDIR"' EXIT

log "downloading $ARCHIVE..."
curl -sSfL -o "${TMPDIR}/${ARCHIVE}" "$URL" || fail "download failed: $URL"

# Verify checksum
log "verifying checksum..."
curl -sSfL -o "${TMPDIR}/sha256sums.txt" "$CHECKSUM_URL" || fail "checksum download failed"
EXPECTED=$(grep "$ARCHIVE" "${TMPDIR}/sha256sums.txt" | awk '{print $1}')
if [ -z "$EXPECTED" ]; then
    fail "archive not found in sha256sums.txt"
fi
# Linux ships sha256sum; macOS ships shasum
if command -v sha256sum >/dev/null 2>&1; then
    ACTUAL=$(sha256sum "${TMPDIR}/${ARCHIVE}" | awk '{print $1}')
else
    ACTUAL=$(shasum -a 256 "${TMPDIR}/${ARCHIVE}" | awk '{print $1}')
fi
if [ "$EXPECTED" != "$ACTUAL" ]; then
    fail "checksum mismatch: expected $EXPECTED, got $ACTUAL"
fi
log "checksum verified"

# Extract and install
mkdir -p "$INSTALL_DIR"
tar -xzf "${TMPDIR}/${ARCHIVE}" -C "$TMPDIR"
cp "${TMPDIR}/${BINARY}" "${INSTALL_DIR}/${BINARY}"
chmod +x "${INSTALL_DIR}/${BINARY}"

log "installed $BINARY $VERSION to ${INSTALL_DIR}/${BINARY}"

# Hint if not in PATH
case ":$PATH:" in
    *":${INSTALL_DIR}:"*) ;;
    *) log "NOTE: add ${INSTALL_DIR} to your PATH" ;;
esac

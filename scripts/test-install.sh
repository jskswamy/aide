#!/bin/sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/.." && pwd)

# shellcheck source=../install.sh
AIDE_INSTALL_SOURCE_ONLY=1 . "$REPO_ROOT/install.sh"

FAILURES=0
CHECKS=0

# Build list of available backends to test.
BACKENDS="awk"
if command -v jq >/dev/null 2>&1; then
    BACKENDS="jq $BACKENDS"
else
    echo "SKIP: jq not installed"
fi
if command -v python3 >/dev/null 2>&1; then
    BACKENDS="python3 $BACKENDS"
else
    echo "SKIP: python3 not installed"
fi
BACKENDS="$BACKENDS auto"

run_backend() {
    backend="$1"
    json="$2"
    case "$backend" in
        jq)      printf '%s' "$json" | parse_beta_tag_jq ;;
        python3) printf '%s' "$json" | parse_beta_tag_python3 ;;
        awk)     printf '%s' "$json" | parse_beta_tag_awk ;;
        auto)    printf '%s' "$json" | parse_beta_tag ;;
        *)       echo "ERROR: unknown backend: $backend" >&2; exit 2 ;;
    esac
}

assert_case() {
    name="$1"
    expected="$2"
    json="$3"

    for backend in $BACKENDS; do
        CHECKS=$((CHECKS + 1))
        actual=$(run_backend "$backend" "$json")
        if [ "$actual" != "$expected" ]; then
            echo "FAIL [$backend] $name: expected '$expected', got '$actual'" >&2
            FAILURES=$((FAILURES + 1))
        fi
    done
}

# 1. Standard beta prerelease after stable release
assert_case "standard beta after stable" "v4.0.0-beta.2" '[
  {"tag_name": "v3.9.3", "draft": false, "prerelease": false},
  {"tag_name": "v4.0.0-beta.2", "draft": false, "prerelease": true},
  {"tag_name": "v4.0.0-beta.1", "draft": false, "prerelease": true}
]'

# 2. Draft prerelease skipped before real beta prerelease
assert_case "skip draft prerelease" "v4.0.0-beta.1" '[
  {"tag_name": "v4.0.0-beta.2", "draft": true, "prerelease": true},
  {"tag_name": "v4.0.0-beta.1", "draft": false, "prerelease": true}
]'

# 3. "draft": true AFTER "prerelease": true in same object
assert_case "draft true after prerelease true" "v4.0.0-beta.1" '[
  {"tag_name": "v4.0.0-beta.2", "prerelease": true, "draft": true},
  {"tag_name": "v4.0.0-beta.1", "prerelease": true, "draft": false}
]'

# 4. "prerelease": true BEFORE "tag_name" in same object
assert_case "prerelease before tag_name" "v4.0.0-beta.3" '[
  {"prerelease": false, "draft": false, "tag_name": "v3.9.3"},
  {"prerelease": true, "draft": false, "tag_name": "v4.0.0-beta.3"}
]'

# 5. Draft leak across consecutive objects (object 1 draft, object 2 valid beta)
assert_case "no draft leak across objects" "v4.0.0-beta.1" '[
  {"tag_name": "v4.0.0-beta.2", "draft": true, "prerelease": true},
  {"tag_name": "v4.0.0-beta.1", "prerelease": true}
]'

# 6. Nested objects and escaped quotes/braces inside "body" strings
assert_case "nested objects and escaped body" "v4.0.0-beta.5" '[
  {
    "tag_name": "v3.9.9",
    "author": {"login": "bot", "draft": false, "prerelease": true},
    "body": "example {\"prerelease\": true, \"tag_name\": \"v9.9.9\" } end",
    "draft": false,
    "prerelease": false
  },
  {
    "tag_name": "v4.0.0-beta.5",
    "author": {"login": "bot", "draft": true},
    "body": "notes with \"draft\": true } inside quotes",
    "draft": false,
    "prerelease": true
  }
]'

# 7. Minified single-line JSON
assert_case "minified single-line JSON" "v4.0.0-beta.4" '[{"tag_name":"v3.9.3","draft":false,"prerelease":false},{"tag_name":"v4.0.0-beta.4","draft":false,"prerelease":true}]'

# 8. Pretty-printed JSON with inverted field order
assert_case "pretty-printed inverted field order" "v4.0.0-beta.6" '[
  {
    "prerelease": true,
    "body": "draft preview",
    "draft": true,
    "tag_name": "v4.0.0-beta.7"
  },
  {
    "prerelease": true,
    "body": "public beta",
    "tag_name": "v4.0.0-beta.6",
    "draft": false
  }
]'

# 9. No matching prerelease (only stable + draft prereleases -> empty output)
assert_case "no matching prerelease" "" '[
  {"tag_name": "v3.9.3", "draft": false, "prerelease": false},
  {"tag_name": "v4.0.0-beta.1", "draft": true, "prerelease": true}
]'

# 10. Escaped backslash before closing quote inside a string
assert_case "escaped backslash before closing quote" "v4.0.0-beta.8" '[
  {
    "tag_name": "v3.9.3",
    "body": "trail\\",
    "draft": false,
    "prerelease": false
  },
  {
    "tag_name": "v4.0.0-beta.8",
    "body": "trail\\",
    "draft": false,
    "prerelease": true
  }
]'

if [ "$FAILURES" -ne 0 ]; then
    echo "FAILED: $FAILURES of $CHECKS assertions failed" >&2
    exit 1
fi

echo "PASS: $CHECKS assertions across backends: $BACKENDS"

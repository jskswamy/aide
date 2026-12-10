package dashboard

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jskswamy/aide/internal/tui"
)

func TestModalFrameDimsScalesOnDesktopPreserves80x24(t *testing.T) {
	t.Parallel()

	boxW, boxH, _, _, _, _ := tui.ModalFrameDims(80, 24)
	if boxW != 76 || boxH != 20 {
		t.Fatalf("ModalFrameDims(80, 24) = (%d, %d), want (76, 20)", boxW, boxH)
	}

	boxW, boxH, _, _, _, _ = tui.ModalFrameDims(160, 48)
	if boxW != 104 || boxH != 32 {
		t.Fatalf("ModalFrameDims(160, 48) = (%d, %d), want (104, 32)", boxW, boxH)
	}
}

func TestPathExistenceBadge_LiteralGlobDanglingSymlinkAndTemplate(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	homeDir := filepath.Join(tmp, "home")
	cwdDir := filepath.Join(tmp, "cwd")
	realDir := filepath.Join(homeDir, "real-dir")
	realFile := filepath.Join(homeDir, "real-file.txt")
	cwdSubDir := filepath.Join(cwdDir, "rel-sub")
	linkPath := filepath.Join(homeDir, "dangling-link")

	for _, dir := range []string{realDir, cwdSubDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", dir, err)
		}
	}
	if err := os.WriteFile(realFile, []byte("ok"), 0o600); err != nil {
		t.Fatalf("WriteFile(%q): %v", realFile, err)
	}
	if err := os.Symlink(filepath.Join(tmp, "nope"), linkPath); err != nil {
		t.Fatalf("Symlink(%q): %v", linkPath, err)
	}

	cases := []struct {
		name        string
		rawPath     string
		wantLabel   string
		wantMissing bool
	}{
		{name: "existing dir", rawPath: "~/real-dir", wantLabel: "✓ exists", wantMissing: false},
		{name: "existing file", rawPath: "~/real-file.txt", wantLabel: "✓ file", wantMissing: false},
		{name: "missing path", rawPath: "~/.interanl-cli", wantLabel: "! not found", wantMissing: true},
		{name: "dangling symlink", rawPath: "~/dangling-link", wantLabel: "! not found", wantMissing: true},
		{name: "glob subtree", rawPath: "~/real-dir/**", wantLabel: "✓ base exists", wantMissing: false},
		{name: "glob middle segment", rawPath: "~/real-dir/*/certs", wantLabel: "✓ base exists", wantMissing: false},
		{name: "glob missing base", rawPath: "~/typo-dir/**", wantLabel: "! not found", wantMissing: true},
		{name: "dollar HOME expansion", rawPath: "$HOME/real-dir", wantLabel: "✓ exists", wantMissing: false},
		{name: "braced HOME expansion", rawPath: "${HOME}/real-dir", wantLabel: "✓ exists", wantMissing: false},
		{name: "relative path against cwd", rawPath: "rel-sub", wantLabel: "✓ exists", wantMissing: false},
		{name: "template path", rawPath: "{{ .project_root }}/bin", wantLabel: "template", wantMissing: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotLabel, gotMissing := pathExistenceBadge(tc.rawPath, homeDir, cwdDir)
			if gotLabel != tc.wantLabel || gotMissing != tc.wantMissing {
				t.Errorf("pathExistenceBadge(%q, %q, %q) = (%q, %v), want (%q, %v)",
					tc.rawPath, homeDir, cwdDir, gotLabel, gotMissing, tc.wantLabel, tc.wantMissing)
			}
		})
	}
}

func TestEnvKeyPresenceBadge_NeverRetainsValues(t *testing.T) {
	t.Parallel()

	environ := func() []string {
		return []string{"CORP_URL=https://secret", "CORP_REGION=us-east-1", " PlainInvalid "}
	}
	hostKeys := snapshotHostEnvKeySet(environ)
	if len(hostKeys) != 2 || !hostKeys["CORP_URL"] || !hostKeys["CORP_REGION"] {
		t.Fatalf("snapshotHostEnvKeySet returned unexpected keys: %#v", hostKeys)
	}

	cases := []struct {
		pattern string
		want    string
	}{
		{"CORP_URL", "✓ set"},
		{"MISSING_VAR", "unset in shell"},
		{"CORP_*", "pattern · 2 set"},
		{"OTHER_*", "pattern"},
	}

	for _, tc := range cases {
		if got := envKeyPresenceBadge(tc.pattern, hostKeys); got != tc.want {
			t.Errorf("envKeyPresenceBadge(%q) = %q, want %q", tc.pattern, got, tc.want)
		}
	}
}

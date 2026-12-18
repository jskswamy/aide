package modules_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/modules"
)

func TestOpenCodeProbedOnlyModule(t *testing.T) {
	m := modules.OpenCodeProbedOnlyModule()
	if res := m.Rules(nil); len(res.Rules) != 0 || res.Writable != nil || res.Readable != nil {
		t.Fatalf("nil context should return empty GuardResult, got %+v", res)
	}

	home := t.TempDir()
	proj := filepath.Join(home, "repo")
	scratch := filepath.Join(home, ".local", "run", "aide", "hq-1")
	for _, d := range []string{
		proj,
		scratch,
		filepath.Join(home, ".config", "opencode"),
		filepath.Join(proj, ".opencode"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	mod := modules.OpenCodeProbedOnlyModule(scratch)
	res := mod.Rules(&seatbelt.Context{
		HomeDir:     home,
		ProjectRoot: proj,
	})
	if res.Writable != nil || res.Readable != nil {
		t.Errorf("expected nil Writable and Readable, got Writable=%v Readable=%v", res.Writable, res.Readable)
	}
	var sb strings.Builder
	for _, r := range res.Rules {
		sb.WriteString(r.String())
		sb.WriteByte('\n')
	}
	out := sb.String()
	if strings.Contains(out, "file-write*") {
		t.Errorf("unexpected file-write* in OpenCodeProbedOnlyModule:\n%s", out)
	}
	if strings.Contains(out, ".config/opencode") {
		t.Errorf("must not grant ~/.config/opencode in OpenCodeProbedOnlyModule:\n%s", out)
	}
	for _, want := range []string{proj, scratch, filepath.Join(proj, ".opencode")} {
		if !strings.Contains(out, want) {
			t.Errorf("expected probed literal %q in rules:\n%s", want, out)
		}
	}
}

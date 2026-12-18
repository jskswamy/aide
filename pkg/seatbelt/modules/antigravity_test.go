package modules_test

import (
	"strings"
	"testing"

	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/modules"
)

func TestAntigravityACPReadOnlyModule(t *testing.T) {
	m := modules.AntigravityACPReadOnlyModule()
	if m.Name() == "" {
		t.Fatal("expected non-empty Name")
	}
	if dn, ok := m.(interface{ DisplayName() string }); !ok || dn.DisplayName() == "" {
		t.Fatal("expected non-empty DisplayName")
	}
	res := m.Rules(&seatbelt.Context{HomeDir: "/home/alice", ProjectRoot: "/work/app"})
	if res.Writable != nil || res.Readable != nil {
		t.Fatalf("expected nil Readable/Writable, got R=%v W=%v", res.Readable, res.Writable)
	}
	var sb strings.Builder
	for _, r := range res.Rules {
		sb.WriteString(r.String())
		sb.WriteByte('\n')
	}
	out := sb.String()
	for _, want := range []string{
		`(allow network-bind (local tcp "localhost:*"))`,
		`(allow network-inbound (local tcp "localhost:*"))`,
		`(allow network-outbound (remote tcp "localhost:*"))`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in rules:\n%s", want, out)
		}
	}
	if strings.Contains(out, "file-") {
		t.Errorf("unexpected filesystem rule in AntigravityACPReadOnlyModule:\n%s", out)
	}
}

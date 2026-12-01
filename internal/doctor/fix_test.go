package doctor

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestSuggestedCapability_CommandOnlyForTrustedLocalFile(t *testing.T) {
	opens := []string{"~/go"}
	for _, tc := range []struct {
		name    string
		local   *ProjectFile
		command bool
	}{
		{"trusted local file", &ProjectFile{Layer: "local", Path: "~/repo/.aide.yaml", State: "trusted"}, true},
		{"untrusted local file", &ProjectFile{Layer: "local", Path: "~/repo/.aide.yaml", State: "untrusted"}, false},
		{"no local file", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := SuggestedCapability("go", "go.mod", opens, "work", tc.local)
			if f.ID != "capability.suggested" || f.Severity != SeverityTip || !f.WidensAccess {
				t.Fatalf("finding = %+v", f)
			}
			if tc.command {
				if !slices.Equal(f.Fix.Argv, []string{"aide", "cap", "enable", "go"}) {
					t.Errorf("argv = %v", f.Fix.Argv)
				}
				if !slices.ContainsFunc(f.Fix.SideEffects, func(s string) bool { return s == "re-approves ~/repo/.aide.yaml after writing it" }) {
					t.Errorf("side effects = %v, want the re-approval named", f.Fix.SideEffects)
				}
				return
			}
			if len(f.Fix.Argv) != 0 || !slices.Contains(f.Fix.Steps, "Run: aide trust") {
				t.Errorf("fix = %+v, want steps ending in aide trust and no command", f.Fix)
			}
		})
	}
}

func TestFixRefusalAndRunFixCommand(t *testing.T) {
	if err := FixRefusal(Report{InsideSandbox: true}); err == nil || !strings.Contains(err.Error(), "inside an aide sandbox") {
		t.Fatalf("expected inside-sandbox refusal, got %v", err)
	}
	if err := FixRefusal(Report{}); err == nil || !strings.Contains(err.Error(), "config does not load") {
		t.Fatalf("expected missing directory refusal, got %v", err)
	}
	okRep := Report{Directory: &Directory{Profile: "default"}}
	if err := FixRefusal(okRep); err != nil {
		t.Fatalf("unexpected FixRefusal error: %v", err)
	}
	if _, code, err := RunFixCommand(context.Background(), nil); err == nil || code != -1 {
		t.Fatalf("expected empty argv error, got code=%d err=%v", code, err)
	}
}

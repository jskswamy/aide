package doctor

import (
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
)

func TestNewReport_CountsOrdersAndExitCode(t *testing.T) {
	dir := &Directory{Profile: "work", Agent: "claude"}
	r := NewReport("dev", dir, []Finding{
		{ID: "config.no-match-rules", Subject: "old", Profile: "old", Severity: SeverityWarning, Message: "old never activates"},
		{ID: "capability.suggested", Subject: "go", Profile: "work", Severity: SeverityTip, Message: "go.mod found"},
		{ID: "config.unknown-agent", Subject: "work", Profile: "work", Severity: SeverityError, Message: "unknown agent"},
	})
	if r.Counts != (Counts{Errors: 1, Warnings: 1, Tips: 1}) {
		t.Errorf("counts = %+v", r.Counts)
	}
	var ids []string
	for _, f := range r.Findings {
		ids = append(ids, f.ID)
	}
	// This directory's findings first, worst first; then other profiles.
	want := "config.unknown-agent capability.suggested config.no-match-rules"
	if strings.Join(ids, " ") != want {
		t.Errorf("order = %v, want %s", ids, want)
	}
	if !r.HasErrors() {
		t.Error("HasErrors = false with an error finding")
	}
	if NewReport("dev", dir, nil).HasErrors() {
		t.Error("HasErrors = true with no findings")
	}
}

func TestConfigChecks_SkipsSecretMissingInsideSandbox(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AIDE_SANDBOX", "on")

	cfg := &config.Config{
		ProfileSchema:  true,
		DefaultContext: "work",
		Agents:         map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Contexts: map[string]config.Context{
			"work": {Agent: "claude", Secret: "missing-store"},
		},
	}

	findings := ConfigChecks(cfg, func(s string) (string, error) { return "/usr/bin/" + s, nil })
	for _, f := range findings {
		if f.ID == "config.secret-missing" {
			t.Fatalf("unexpected config.secret-missing inside AIDE_SANDBOX=on: %+v", f)
		}
	}
}

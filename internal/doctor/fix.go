package doctor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// FixRefusal checks whether automated doctor fixes can run for the report r.
func FixRefusal(r Report) error {
	switch {
	case r.InsideSandbox:
		return errors.New("--fix refused: running inside an aide sandbox, which cannot write the config; run aide doctor --fix in a separate terminal")
	case r.Directory == nil || r.Directory.Profile == "":
		return errors.New("--fix refused: the config does not load")
	case r.LegacyLayout:
		return errors.New("--fix refused: the config uses the legacy single-file layout; run aide config migrate first")
	case r.GatewayMigration:
		return errors.New("--fix refused: a gateway migration is pending; run aide once to migrate first")
	}
	return nil
}

// RunFixCommand executes an aide fix command (argv[1:]...) using the current
// executable, with stdin closed, AIDE_FORMAT scrubbed, and combined output captured.
func RunFixCommand(ctx context.Context, argv []string) (string, int, error) {
	if len(argv) < 2 {
		return "", -1, errors.New("empty fix command")
	}
	self, err := os.Executable()
	if err != nil {
		return "", -1, err
	}
	cmd := exec.CommandContext(ctx, self, argv[1:]...) // #nosec G204 -- invokes self binary with doctor.Finding.Fix.Argv
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "AIDE_FORMAT=")
	})
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return string(out), exitErr.ExitCode(), nil
	}
	return string(out), 0, err
}

// SuggestedCapability reports a capability whose project marker is
// present but which the profile does not enable. Enabling it widens
// access. aide cap enable writes the local .aide.yaml, so it is offered
// as a command only when that file exists and is trusted: aide re-trusts
// a file it writes only if it was trusted before, and an untrusted
// .aide.yaml would not apply. Otherwise the steps include aide trust.
func SuggestedCapability(name, why string, opens []string, profile string, local *ProjectFile) Finding {
	f := Finding{
		ID: "capability.suggested", Subject: name, Profile: profile, Severity: SeverityTip, WidensAccess: true,
		Message: fmt.Sprintf("%s, but the %s capability is not enabled", why, name),
	}
	if local != nil && local.State == "trusted" {
		f.Layer, f.Source = "local", local.Path
		f.Fix.Argv = []string{"aide", "cap", "enable", name}
		f.Fix.SideEffects = []string{"writes " + local.Path, "re-approves " + local.Path + " after writing it"}
		if len(opens) > 0 {
			f.Fix.SideEffects = append(f.Fix.SideEffects, "opens "+strings.Join(opens, ", "))
		}
		return f
	}
	f.Fix.Steps = []string{"Run: aide cap enable " + name, "Review the .aide.yaml it writes", "Run: aide trust"}
	return f
}

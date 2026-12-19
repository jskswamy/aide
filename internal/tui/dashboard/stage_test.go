package dashboard

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func boolPtr(v bool) *bool { return &v }

func sampleStageConfig() *config.Config {
	return &config.Config{
		DefaultContext: "default",
		Agents: map[string]config.AgentDef{
			"claude": {Binary: "claude"},
		},
		Contexts: map[string]config.Context{
			"default": {
				Agent:        "claude",
				Capabilities: []string{"go"},
				Gateways: map[string]config.GatewayConfig{
					"corp": {
						URL:   "https://gw.example.com",
						API:   "anthropic-messages",
						Store: "default",
						Key:   "CORP_API_KEY",
					},
				},
			},
			"work": {
				Agent:        "claude",
				Capabilities: []string{"go"},
				Sandbox:      &config.SandboxRef{ProfileName: "strict"},
			},
		},
		Sandboxes: map[string]config.SandboxPolicy{
			"strict": {
				Network:  &config.NetworkPolicy{Mode: "outbound"},
				CleanEnv: boolPtr(true),
			},
		},
		Capabilities: map[string]config.CapabilityDef{
			"internal-tool": {
				Description: "Internal tool cache",
				Readable:    []string{"~/internal-cache"},
			},
		},
		NeverAllow:    []string{"~/.ssh/id_ed25519"},
		NeverAllowEnv: []string{"PROD_MASTER_KEY"},
	}
}

func TestConfigStage_CanonicalDirtyAndUndo(t *testing.T) {
	t.Parallel()

	cfg := sampleStageConfig()
	stage := newConfigStage(cfg, t.TempDir())

	if stage.ReadOnly() {
		t.Fatalf("expected writable stage, got read-only: %s", stage.ReadOnlyReason())
	}
	if stage.Dirty() {
		t.Fatalf("fresh stage should not be dirty")
	}
	if stage.Revision() != 0 {
		t.Fatalf("fresh revision = %d, want 0", stage.Revision())
	}

	// Edit -> dirty
	if err := stage.Mutate(func(d *config.Config) error {
		d.DefaultContext = "work"
		return nil
	}); err != nil {
		t.Fatalf("Mutate failed: %v", err)
	}
	if !stage.Dirty() {
		t.Fatalf("stage should be dirty after edit")
	}
	if stage.Revision() != 1 {
		t.Fatalf("revision = %d, want 1", stage.Revision())
	}
	if stage.Baseline().DefaultContext != "default" {
		t.Fatalf("baseline was mutated: got %q, want %q", stage.Baseline().DefaultContext, "default")
	}

	// Undo back to baseline -> clean
	if err := stage.Mutate(func(d *config.Config) error {
		d.DefaultContext = "default"
		return nil
	}); err != nil {
		t.Fatalf("Mutate undo failed: %v", err)
	}
	if stage.Dirty() {
		t.Fatalf("stage should be clean after undoing edit back to baseline")
	}
	if stage.Revision() != 2 {
		t.Fatalf("revision = %d, want 2", stage.Revision())
	}

	// DiscardAll restores draft and clears dirty
	if err := stage.Mutate(func(d *config.Config) error {
		d.NeverAllow = append(d.NeverAllow, "~/.aws/credentials")
		return nil
	}); err != nil {
		t.Fatalf("Mutate failed: %v", err)
	}
	if !stage.Dirty() {
		t.Fatalf("expected dirty before DiscardAll")
	}
	stage.DiscardAll()
	if stage.Dirty() {
		t.Fatalf("expected clean after DiscardAll")
	}
	if len(stage.Draft().NeverAllow) != 1 {
		t.Fatalf("draft NeverAllow len = %d, want 1", len(stage.Draft().NeverAllow))
	}

	// ResetFromDisk reloads baseline and clears dirty
	reloaded := sampleStageConfig()
	reloaded.DefaultContext = "work"
	stage.ResetFromDisk(reloaded)
	if stage.Dirty() {
		t.Fatalf("expected clean after ResetFromDisk")
	}
	if stage.Baseline().DefaultContext != "work" || stage.Draft().DefaultContext != "work" {
		t.Fatalf("ResetFromDisk did not update baseline/draft")
	}
}

func TestConfigStage_ReadOnlyGating(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		cfg            *config.Config
		wantReasonPart string
	}{
		{
			name:           "nil config",
			cfg:            nil,
			wantReasonPart: "failed to load",
		},
		{
			name:           "FailedLoad placeholder",
			cfg:            config.FailedLoad(errors.New("yaml syntax boom")),
			wantReasonPart: "yaml syntax boom",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stage := newConfigStage(tc.cfg, t.TempDir())
			if !stage.ReadOnly() {
				t.Fatalf("expected ReadOnly() == true")
			}
			if !strings.Contains(stage.ReadOnlyReason(), tc.wantReasonPart) {
				t.Fatalf("ReadOnlyReason() = %q, want substring %q", stage.ReadOnlyReason(), tc.wantReasonPart)
			}
			if stage.Dirty() {
				t.Fatalf("read-only stage must report Dirty() == false")
			}
			if err := stage.Mutate(func(*config.Config) error { return nil }); err == nil {
				t.Fatalf("expected Mutate to reject read-only stage")
			}
			if err := stage.StageSecret("default", "API_KEY", []byte("tok")); err == nil {
				t.Fatalf("expected StageSecret to reject read-only stage")
			}
			if errs := stage.Validate(StageValidateDeps{}); len(errs) == 0 {
				t.Fatalf("expected Validate to fail on read-only stage")
			}
		})
	}
}

func TestConfigStage_SecretLifecycleAndAutoPruning(t *testing.T) {
	t.Parallel()

	stage := newConfigStage(sampleStageConfig(), t.TempDir())

	// Stage secret copies input slice
	raw := []byte("sk-live-secret-12345")
	if err := stage.StageSecret("default", "CORP_API_KEY", raw); err != nil {
		t.Fatalf("StageSecret failed: %v", err)
	}
	raw[0] = 'X' // mutate caller slice
	if !stage.Dirty() {
		t.Fatalf("stage should be dirty with pending secret")
	}
	if !stage.HasPendingSecret("default", "CORP_API_KEY") {
		t.Fatalf("expected HasPendingSecret true")
	}
	cloned := stage.ClonePendingSecrets()
	sk := SecretKey{Store: "default", Key: "CORP_API_KEY"}
	if string(cloned[sk]) != "sk-live-secret-12345" {
		t.Fatalf("cloned secret = %q, want original unmutated token", string(cloned[sk]))
	}

	// Stage empty value unstages & zeroes
	prevBuf := stage.pendingSecrets[sk]
	if err := stage.StageSecret("default", "CORP_API_KEY", nil); err != nil {
		t.Fatalf("StageSecret(nil) failed: %v", err)
	}
	if stage.HasPendingSecret("default", "CORP_API_KEY") {
		t.Fatalf("expected secret unstaged on empty value")
	}
	for i, b := range prevBuf {
		if b != 0 {
			t.Fatalf("prevBuf[%d] = %d, want 0 (zeroed)", i, b)
		}
	}
	if stage.Dirty() {
		t.Fatalf("stage should be clean when no pending secrets and no draft diff")
	}

	// MigrateSecretKey: move (shared=false) and copy (shared=true)
	if err := stage.StageSecret("default", "CORP_API_KEY", []byte("tok-abc")); err != nil {
		t.Fatalf("StageSecret failed: %v", err)
	}
	stage.MigrateSecretKey("default", "CORP_API_KEY", "work", "WORK_KEY", true)
	if !stage.HasPendingSecret("default", "CORP_API_KEY") || !stage.HasPendingSecret("work", "WORK_KEY") {
		t.Fatalf("shared migrate should preserve old key and populate new key")
	}
	stage.MigrateSecretKey("work", "WORK_KEY", "work", "RENAMED_KEY", false)
	if stage.HasPendingSecret("work", "WORK_KEY") || !stage.HasPendingSecret("work", "RENAMED_KEY") {
		t.Fatalf("non-shared migrate should remove old key and move to new key")
	}

	// Mutate auto-prunes & zeroes unreferenced secrets (work/RENAMED_KEY is not referenced by any gateway)
	unreferencedBuf := stage.pendingSecrets[SecretKey{Store: "work", Key: "RENAMED_KEY"}]
	if err := stage.Mutate(func(*config.Config) error {
		// No-op mutation still triggers prune of unreferenced keys
		return nil
	}); err != nil {
		t.Fatalf("Mutate failed: %v", err)
	}
	if stage.HasPendingSecret("work", "RENAMED_KEY") {
		t.Fatalf("expected unreferenced secret to be pruned")
	}
	for i, b := range unreferencedBuf {
		if b != 0 {
			t.Fatalf("unreferencedBuf[%d] = %d, want 0", i, b)
		}
	}
	if !stage.HasPendingSecret("default", "CORP_API_KEY") {
		t.Fatalf("referenced secret should remain staged")
	}

	// Switching gateway to no_auth prunes & zeroes its secret
	corpBuf := stage.pendingSecrets[SecretKey{Store: "default", Key: "CORP_API_KEY"}]
	if err := stage.Mutate(func(d *config.Config) error {
		ctx := d.Contexts["default"]
		gw := ctx.Gateways["corp"]
		gw.NoAuth = true
		ctx.Gateways["corp"] = gw
		d.Contexts["default"] = ctx
		return nil
	}); err != nil {
		t.Fatalf("Mutate failed: %v", err)
	}
	if stage.HasPendingSecret("default", "CORP_API_KEY") {
		t.Fatalf("no_auth gateway secret should be pruned")
	}
	for i, b := range corpBuf {
		if b != 0 {
			t.Fatalf("corpBuf[%d] = %d, want 0", i, b)
		}
	}

	// ZeroPendingSecrets zeroes all buffers
	if err := stage.StageSecret("default", "CORP_API_KEY", []byte("tok-zero-me")); err != nil {
		t.Fatalf("StageSecret failed: %v", err)
	}
	buf := stage.pendingSecrets[SecretKey{Store: "default", Key: "CORP_API_KEY"}]
	stage.ZeroPendingSecrets()
	if len(stage.PendingSecretKeys()) != 0 {
		t.Fatalf("expected 0 pending secret keys after ZeroPendingSecrets")
	}
	for i, b := range buf {
		if b != 0 {
			t.Fatalf("buf[%d] = %d, want 0", i, b)
		}
	}
}

func TestConfigStage_DiffPrivilegeWideningAndNoSecretLeak(t *testing.T) {
	t.Parallel()

	cfg := sampleStageConfig()
	// Make two profiles use sandbox preset "strict" and custom cap "internal-tool"
	ctxDefault := cfg.Contexts["default"]
	ctxDefault.Sandbox = &config.SandboxRef{ProfileName: "strict"}
	ctxDefault.Capabilities = append(ctxDefault.Capabilities, "internal-tool")
	cfg.Contexts["default"] = ctxDefault

	ctxWork := cfg.Contexts["work"]
	ctxWork.Capabilities = append(ctxWork.Capabilities, "internal-tool")
	cfg.Contexts["work"] = ctxWork

	// Start strict with AllowSubprocess=false so enabling it is a genuine widening
	// (runtime defaults nil AllowSubprocess to true).
	strictPol := cfg.Sandboxes["strict"]
	strictPol.AllowSubprocess = boolPtr(false)
	cfg.Sandboxes["strict"] = strictPol

	// Add a third profile to delete
	cfg.Contexts["legacy"] = config.Context{Agent: "claude"}

	stage := newConfigStage(cfg, t.TempDir())

	secretValue := "super-secret-plaintext-token-987654321"
	if err := stage.StageSecret("default", "CORP_API_KEY", []byte(secretValue)); err != nil {
		t.Fatalf("StageSecret failed: %v", err)
	}

	if err := stage.Mutate(func(d *config.Config) error {
		// Normal edit
		d.DefaultContext = "work"

		// Delete a profile -> warning
		delete(d.Contexts, "legacy")

		// Profile privilege widenings: yolo, high-priv cap, sandbox disabled
		w := d.Contexts["work"]
		w.Yolo = boolPtr(true)
		w.Capabilities = append(w.Capabilities, "ssh", "docker")
		d.Contexts["work"] = w

		// Named sandbox preset weakening (used by 2 profiles: default & work)
		sp := d.Sandboxes["strict"]
		sp.Network = &config.NetworkPolicy{Mode: "unrestricted", AllowPorts: []int{8080}}
		sp.AllowSubprocess = boolPtr(true)
		sp.CleanEnv = boolPtr(false)
		sp.WritableExtra = []string{"/tmp/extra"}
		sp.ReadableExtra = []string{"/var/log"}
		sp.Unguard = []string{"aws"}
		d.Sandboxes["strict"] = sp

		// Custom capability grant addition (used by 2 profiles)
		c := d.Capabilities["internal-tool"]
		c.Writable = []string{"~/internal-write"}
		d.Capabilities["internal-tool"] = c

		// Remove never_allow & never_allow_env -> warnings
		d.NeverAllow = nil
		d.NeverAllowEnv = nil

		return nil
	}); err != nil {
		t.Fatalf("Mutate failed: %v", err)
	}

	diffs := stage.Diff()
	if len(diffs) == 0 {
		t.Fatalf("expected non-empty Diff()")
	}

	// Verify all SeverityWarning entries are pinned before all SeverityNormal entries
	seenNormal := false
	warningCount := 0
	var allText strings.Builder
	for _, e := range diffs {
		if e.Severity == SeverityWarning {
			if seenNormal {
				t.Fatalf("SeverityWarning entry %+v appeared after a SeverityNormal entry", e)
			}
			warningCount++
		} else {
			seenNormal = true
		}
		allText.WriteString(e.Entity + " " + e.Summary + "\n")
	}
	if warningCount < 8 {
		t.Fatalf("expected at least 8 warning entries, got %d:\n%s", warningCount, allText.String())
	}

	joined := allText.String()
	// Plaintext secret must NEVER appear
	if strings.Contains(joined, secretValue) {
		t.Fatalf("Diff() leaked plaintext secret value!")
	}
	// Secret summary must be present and hidden
	wantSecretLine := "Update secret: secrets/default.enc.yaml [CORP_API_KEY] (value hidden)"
	if !strings.Contains(joined, wantSecretLine) {
		t.Fatalf("Diff() missing secret summary %q in:\n%s", wantSecretLine, joined)
	}

	// Check annotations for named sandbox preset weakening & custom cap grant addition
	wantSubstrings := []string{
		`Delete profile "legacy"`,
		"yolo: true",
		"Add high-privilege capabilities: ssh, docker",
		"network: unrestricted (used by 2 profiles)",
		"allow_subprocess: true (used by 2 profiles)",
		"clean_env weakened (true -> false/unset) (used by 2 profiles)",
		"Add writable_extra: /tmp/extra (used by 2 profiles)",
		"Add readable_extra: /var/log (used by 2 profiles)",
		"Unguard: aws (used by 2 profiles)",
		"Add writable: ~/internal-write (used by 2 profiles)",
		"Remove never_allow: ~/.ssh/id_ed25519",
		"Remove never_allow_env: PROD_MASTER_KEY",
	}
	for _, want := range wantSubstrings {
		if !strings.Contains(joined, want) {
			t.Errorf("Diff() missing expected substring %q\nfull diff:\n%s", want, joined)
		}
	}
}

func TestConfigStage_Validate_ControlPlaneCyclesSandboxAndGateways(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")

	// Valid baseline config should pass validation with 0 errors
	validStage := newConfigStage(sampleStageConfig(), cfgDir)
	deps := StageValidateDeps{
		HomeDir:   home,
		ConfigDir: cfgDir,
	}
	if errs := validStage.Validate(deps); len(errs) != 0 {
		t.Fatalf("expected 0 validation errors on valid config, got: %v", errs)
	}

	// Invalid draft covering all validation categories
	stage := newConfigStage(sampleStageConfig(), cfgDir)
	if err := stage.Mutate(func(d *config.Config) error {
		d.DefaultContext = "" // empty default_profile

		// Control-plane path violations:
		// - secrets dir is blocked for read & write
		// - config dir is blocked for write (allowed for read)
		d.Capabilities["bad-cap-a"] = config.CapabilityDef{
			Extends:  "bad-cap-b",
			Readable: []string{"~/.config/aide/secrets"},
			Writable: []string{"~/.config/aide"},
		}
		d.Capabilities["bad-cap-b"] = config.CapabilityDef{
			Extends: "bad-cap-a", // cycle!
		}

		// Sandbox validation violations: bad network mode + unguard always-on + control-plane path
		d.Sandboxes["broken"] = config.SandboxPolicy{
			Network:       &config.NetworkPolicy{Mode: "bogus", AllowPorts: []int{99999}},
			Unguard:       []string{"aide-control"},
			WritableExtra: []string{"~/.config/aide"},
		}

		// Profile violations: retired cap, unknown cap, unknown sandbox ref, non-loopback no_auth, bad gateway_choice
		ctx := d.Contexts["work"]
		ctx.Capabilities = []string{"git-remote", "nonexistent-cap"}
		ctx.Sandbox = &config.SandboxRef{ProfileName: "does-not-exist"}
		ctx.Gateways = map[string]config.GatewayConfig{
			"remote-open": {
				URL:    "https://open.example.com",
				API:    "anthropic-messages",
				NoAuth: true,
			},
		}
		ctx.GatewayChoice = map[string]string{
			"claude": "missing-gw",
		}
		d.Contexts["work"] = ctx
		return nil
	}); err != nil {
		t.Fatalf("Mutate failed: %v", err)
	}

	errs := stage.Validate(deps)
	var msgs []string
	for _, e := range errs {
		msgs = append(msgs, e.Error())
	}
	joined := strings.Join(msgs, "\n")

	wantParts := []string{
		"default_profile",
		"aide-control",
		"circular capability reference",
		"git-remote",
		"nonexistent-cap",
		"does-not-exist",
		"no_auth",
		"missing-gw",
	}
	for _, part := range wantParts {
		if !strings.Contains(joined, part) {
			t.Errorf("Validate() missing error containing %q\nall errors:\n%s", part, joined)
		}
	}
}

func TestConfigStage_Validate_SecretPreFlight(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")

	t.Run("new store with 0 recipients blocks with CLI hint", func(t *testing.T) {
		t.Parallel()
		stage := newConfigStage(sampleStageConfig(), cfgDir)
		if err := stage.StageSecret("default", "CORP_API_KEY", []byte("tok")); err != nil {
			t.Fatalf("StageSecret failed: %v", err)
		}
		errs := stage.Validate(StageValidateDeps{
			HomeDir:            home,
			ConfigDir:          cfgDir,
			StoreExists:        func(string) bool { return false },
			DiscoverRecipients: func() ([]secrets.AgeRecipient, error) { return nil, nil },
		})
		if len(errs) != 1 || !strings.Contains(errs[0].Message, "aide secrets create default --age-key <age1...>") {
			t.Fatalf("got errs=%v, want 1 error with CLI hint", errs)
		}
	})

	t.Run("new store with 1 recipient succeeds", func(t *testing.T) {
		t.Parallel()
		stage := newConfigStage(sampleStageConfig(), cfgDir)
		if err := stage.StageSecret("default", "CORP_API_KEY", []byte("tok")); err != nil {
			t.Fatalf("StageSecret failed: %v", err)
		}
		errs := stage.Validate(StageValidateDeps{
			HomeDir:     home,
			ConfigDir:   cfgDir,
			StoreExists: func(string) bool { return false },
			DiscoverRecipients: func() ([]secrets.AgeRecipient, error) {
				return []secrets.AgeRecipient{{PublicKey: "age1singlekey000000000000000000000000000000000000000000000000"}}, nil
			},
		})
		if len(errs) != 0 {
			t.Fatalf("expected 0 errors for 1 recipient, got: %v", errs)
		}
	})

	t.Run("new store with 2+ recipients blocks and lists keys", func(t *testing.T) {
		t.Parallel()
		stage := newConfigStage(sampleStageConfig(), cfgDir)
		if err := stage.StageSecret("default", "CORP_API_KEY", []byte("tok")); err != nil {
			t.Fatalf("StageSecret failed: %v", err)
		}
		errs := stage.Validate(StageValidateDeps{
			HomeDir:     home,
			ConfigDir:   cfgDir,
			StoreExists: func(string) bool { return false },
			DiscoverRecipients: func() ([]secrets.AgeRecipient, error) {
				return []secrets.AgeRecipient{
					{PublicKey: "age1firstkey"},
					{PublicKey: "age1secondkey"},
				}, nil
			},
		})
		if len(errs) != 1 ||
			!strings.Contains(errs[0].Message, "age1firstkey") ||
			!strings.Contains(errs[0].Message, "age1secondkey") ||
			!strings.Contains(errs[0].Message, "aide secrets create default --age-key <age1...>") {
			t.Fatalf("got errs=%v, want 1 error listing both recipients and CLI hint", errs)
		}
	})

	t.Run("existing store requires usable age identity", func(t *testing.T) {
		t.Parallel()
		stage := newConfigStage(sampleStageConfig(), cfgDir)
		if err := stage.StageSecret("default", "CORP_API_KEY", []byte("tok")); err != nil {
			t.Fatalf("StageSecret failed: %v", err)
		}

		// Missing identity -> blocked
		errs := stage.Validate(StageValidateDeps{
			HomeDir:        home,
			ConfigDir:      cfgDir,
			StoreExists:    func(string) bool { return true },
			DiscoverAgeKey: func() (*secrets.AgeIdentity, error) { return nil, errors.New("no key") },
		})
		if len(errs) != 1 || !strings.Contains(errs[0].Message, "aide secrets create default --age-key <age1...>") {
			t.Fatalf("got errs=%v, want 1 error for missing identity", errs)
		}

		// Usable identity (even YubiKey without static recipient) -> valid
		errs = stage.Validate(StageValidateDeps{
			HomeDir:     home,
			ConfigDir:   cfgDir,
			StoreExists: func(string) bool { return true },
			DiscoverAgeKey: func() (*secrets.AgeIdentity, error) {
				return &secrets.AgeIdentity{Source: secrets.SourceYubiKey}, nil
			},
		})
		if len(errs) != 0 {
			t.Fatalf("expected 0 errors when existing store has usable identity, got: %v", errs)
		}
	})

	t.Run("custom BuiltinCaps injection respected", func(t *testing.T) {
		t.Parallel()
		stage := newConfigStage(sampleStageConfig(), cfgDir)
		errs := stage.Validate(StageValidateDeps{
			HomeDir:     home,
			ConfigDir:   cfgDir,
			BuiltinCaps: map[string]capability.Capability{}, // "go" not in custom builtins
		})
		if len(errs) == 0 {
			t.Fatalf("expected unknown capability errors when BuiltinCaps is empty")
		}
	})
}

func TestSnapshotConfigFingerprints(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	profilesDir := filepath.Join(dir, "profiles")
	if err := os.MkdirAll(profilesDir, 0o700); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}

	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatalf("WriteFile(%s) failed: %v", rel, err)
		}
	}

	writeFile("config.yaml", "default_profile: default\n")
	writeFile("sandbox.yaml", "never_allow: []\n")
	writeFile("profiles/default.yaml", "agent: claude\n")

	snap1 := SnapshotConfigFingerprints(dir)
	if len(snap1) != 3 {
		t.Fatalf("snap1 len = %d, want 3 (got keys: %v)", len(snap1), snap1)
	}
	if !maps.Equal(snap1, SnapshotConfigFingerprints(dir)) {
		t.Fatalf("identical disk state produced different fingerprints")
	}

	// 1. External edit detected
	writeFile("profiles/default.yaml", "agent: gemini\n")
	snapEdited := SnapshotConfigFingerprints(dir)
	if maps.Equal(snap1, snapEdited) {
		t.Fatalf("external edit to profiles/default.yaml was not detected")
	}

	// 2. External newly added profile detected
	writeFile("profiles/extra.yaml", "agent: codex\n")
	snapAdded := SnapshotConfigFingerprints(dir)
	if maps.Equal(snapEdited, snapAdded) {
		t.Fatalf("newly added profiles/extra.yaml was not detected")
	}
	if _, ok := snapAdded["profiles/extra.yaml"]; !ok {
		t.Fatalf("snapAdded missing profiles/extra.yaml")
	}

	// 3. External delete detected
	if err := os.Remove(filepath.Join(dir, "sandbox.yaml")); err != nil {
		t.Fatalf("Remove sandbox.yaml failed: %v", err)
	}
	snapDeleted := SnapshotConfigFingerprints(dir)
	if maps.Equal(snapAdded, snapDeleted) {
		t.Fatalf("external delete of sandbox.yaml was not detected")
	}
	if _, ok := snapDeleted["sandbox.yaml"]; ok {
		t.Fatalf("snapDeleted still contains removed sandbox.yaml")
	}
}

func TestConfigStage_RejectsInvalidSecretStoreName(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	cfg := sampleStageConfig()
	stage := newConfigStage(cfg, cfgDir)

	badStores := []string{"", "../outside", "sub/store", "..", ".", "/etc/passwd", "a\\b"}
	for _, store := range badStores {
		if err := validateSecretStoreName(store); err == nil {
			t.Errorf("validateSecretStoreName(%q) = nil, want error", store)
		}
		if _, err := safeSecretStorePath(cfgDir, store); err == nil {
			t.Errorf("safeSecretStorePath(%q) = nil, want error", store)
		}
		if err := stage.StageSecret(store, "API_KEY", []byte("secret")); err == nil {
			t.Errorf("StageSecret(%q) = nil, want error", store)
		}
	}
	if len(stage.PendingSecretKeys()) != 0 {
		t.Fatalf("expected no staged secrets after rejected store names, got %v", stage.PendingSecretKeys())
	}

	// MigrateSecretKey must refuse traversal target store names.
	if err := stage.StageSecret("default", "CORP_API_KEY", []byte("tok")); err != nil {
		t.Fatalf("StageSecret valid store failed: %v", err)
	}
	stage.MigrateSecretKey("default", "CORP_API_KEY", "../outside", "CORP_API_KEY", false)
	if !stage.HasPendingSecret("default", "CORP_API_KEY") {
		t.Fatalf("expected original default:CORP_API_KEY to remain staged after rejected migration")
	}
	if stage.HasPendingSecret("../outside", "CORP_API_KEY") {
		t.Fatalf("MigrateSecretKey allowed traversal store name ../outside")
	}

	// validatePendingSecrets must reject traversal store names BEFORE calling StoreExists.
	stage.pendingSecrets[SecretKey{Store: "../outside", Key: "EVIL"}] = []byte("val")
	storeExistsCalled := false
	errs := stage.validatePendingSecrets(StageValidateDeps{
		ConfigDir: cfgDir,
		StoreExists: func(p string) bool {
			if strings.Contains(p, "outside") {
				storeExistsCalled = true
			}
			return false
		},
		DiscoverRecipients: func() ([]secrets.AgeRecipient, error) {
			return []secrets.AgeRecipient{{PublicKey: "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p"}}, nil
		},
	}, cfgDir)
	if storeExistsCalled {
		t.Fatalf("validatePendingSecrets probed filesystem for traversal store name")
	}
	foundErr := false
	for _, e := range errs {
		if e.Field == "store" && strings.Contains(e.Message, "invalid secret store name") {
			foundErr = true
			break
		}
	}
	if !foundErr {
		t.Fatalf("expected store validation error for ../outside, got %v", errs)
	}
}

func TestConfigStage_DiffAndValidateEnvPathHighAccessRules(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	cfg := sampleStageConfig()
	cfg.Capabilities["unsafe-custom"] = config.CapabilityDef{
		Writable: []string{"~/.ssh-custom"},
	}

	stage := newConfigStage(cfg, cfgDir)
	if err := stage.Mutate(func(d *config.Config) error {
		ctx := d.Contexts["default"]
		ctx.Capabilities = append(ctx.Capabilities, "k8s", "unsafe-custom")
		ctx.Sandbox = &config.SandboxRef{
			Inline: &config.SandboxPolicy{
				DeniedExtra: []string{"~/secrets-dir"},
				EnvAllow:    []string{"MY_APP_ENV", "CUSTOM_API_TOKEN"},
				EnvDeny:     []string{"EXTRA_SECRET"},
			},
		}
		d.Contexts["default"] = ctx

		sb := d.Sandboxes["strict"]
		sb.Denied = []string{"~/restricted"}
		d.Sandboxes["strict"] = sb
		return nil
	}); err != nil {
		t.Fatalf("Mutate: %v", err)
	}

	diffs := stage.Diff()
	var buf strings.Builder
	seenNormal := false
	for _, de := range diffs {
		if de.Severity == SeverityWarning && seenNormal {
			t.Fatalf("SeverityWarning entry %+v appeared after SeverityNormal", de)
		}
		if de.Severity != SeverityWarning {
			seenNormal = true
		}
		buf.WriteString(de.Entity + " " + de.Summary + "\n")
	}
	joined := buf.String()
	for _, want := range []string{
		"Add high-privilege capabilities: k8s, unsafe-custom",
		"Allow secret-looking env_allow: CUSTOM_API_TOKEN",
		"Add env_allow: MY_APP_ENV",
		"Add env_deny: EXTRA_SECRET",
		"Add denied_extra: ~/secrets-dir",
		"Add denied: ~/restricted",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("Diff() missing %q:\n%s", want, joined)
		}
	}

	// Verify Validate() blocks EnvAllow conflicts with NeverAllowEnv, wildcards, and pinned keys.
	badStage := newConfigStage(sampleStageConfig(), cfgDir)
	if err := badStage.Mutate(func(d *config.Config) error {
		sb := d.Sandboxes["strict"]
		sb.EnvAllow = []string{"PROD_*", "ANTHROPIC_BASE_URL"}
		d.Sandboxes["strict"] = sb

		ctx := d.Contexts["default"]
		ctx.Sandbox = &config.SandboxRef{
			Inline: &config.SandboxPolicy{
				EnvAllow: []string{"PROD_MASTER_KEY"},
			},
		}
		d.Contexts["default"] = ctx

		capDef := d.Capabilities["internal-tool"]
		capDef.EnvAllow = []string{"*"}
		d.Capabilities["internal-tool"] = capDef
		return nil
	}); err != nil {
		t.Fatalf("Mutate badStage: %v", err)
	}

	errs := badStage.Validate(StageValidateDeps{HomeDir: home, ConfigDir: cfgDir})
	var errMsgs []string
	for _, e := range errs {
		errMsgs = append(errMsgs, e.Error())
	}
	errStr := strings.Join(errMsgs, "\n")
	for _, want := range []string{
		"PROD_*",
		"PROD_MASTER_KEY",
		"ANTHROPIC_BASE_URL",
	} {
		if !strings.Contains(errStr, want) {
			t.Errorf("Validate() missing expected EnvAllow conflict %q in:\n%s", want, errStr)
		}
	}
}

func TestConfigStage_Validate_CapabilityNeverAllowAndMidPathDoubleStar(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	projRoot := filepath.Join(home, "proj")
	deps := StageValidateDeps{
		HomeDir:     home,
		ConfigDir:   cfgDir,
		ProjectRoot: projRoot,
	}

	cfg := sampleStageConfig()
	cfg.NeverAllow = []string{
		"~/.ssh/id_ed25519",
		"~/vault/**",
		"{{ .project_root }}/secrets",
	}
	stage := newConfigStage(cfg, cfgDir)

	if err := stage.Mutate(func(d *config.Config) error {
		d.Capabilities["bad-never"] = config.CapabilityDef{
			Readable: []string{"~/.ssh/id_ed25519"},
			Writable: []string{"~/vault/sub"},
			Deny:     []string{"{{ .project_root }}/secrets/key.pem"},
		}
		d.Capabilities["bad-glob"] = config.CapabilityDef{
			Readable: []string{"~/foo/**/bar"},
			Writable: []string{"~/a/**b"},
			Deny:     []string{"/etc/**/passwd"},
		}
		d.Capabilities["good-cap"] = config.CapabilityDef{
			Readable: []string{"~/tool-cache/**"},
			Writable: []string{"~/tool-logs/*.log"},
			Deny:     []string{"~/tool-cache/private/**"},
		}
		return nil
	}); err != nil {
		t.Fatalf("Mutate: %v", err)
	}

	errs := stage.Validate(deps)
	byKey := map[string]string{}
	for _, e := range errs {
		byKey[e.Entity+"."+e.Field] = e.Message
	}

	for _, key := range []string{
		"capabilities.bad-never.readable",
		"capabilities.bad-never.writable",
	} {
		if msg, ok := byKey[key]; !ok || !strings.Contains(msg, "never_allow") {
			t.Errorf("expected never_allow error for %s, got %q (ok=%v)", key, msg, ok)
		}
	}
	if msg, ok := byKey["capabilities.bad-never.deny"]; ok {
		t.Errorf("unexpected error for deny path matching never_allow: %s", msg)
	}
	for _, key := range []string{
		"capabilities.bad-glob.readable",
		"capabilities.bad-glob.writable",
		"capabilities.bad-glob.deny",
	} {
		if msg, ok := byKey[key]; !ok || !strings.Contains(msg, "mid-path ** glob") {
			t.Errorf("expected mid-path ** glob error for %s, got %q (ok=%v)", key, msg, ok)
		}
	}
	for _, key := range []string{
		"capabilities.good-cap.readable",
		"capabilities.good-cap.writable",
		"capabilities.good-cap.deny",
	} {
		if msg, ok := byKey[key]; ok {
			t.Errorf("unexpected error on valid capability %s: %s", key, msg)
		}
	}
}

func TestConfigStage_Validate_KeylessRemoteGatewayRejected(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	deps := StageValidateDeps{HomeDir: home, ConfigDir: cfgDir}

	stage := newConfigStage(sampleStageConfig(), cfgDir)
	if err := stage.Mutate(func(d *config.Config) error {
		ctx := d.Contexts["default"]
		ctx.Gateways["keyless-remote"] = config.GatewayConfig{
			URL:    "https://api.example.com/v1",
			API:    "anthropic-messages",
			NoAuth: false,
		}
		ctx.Gateways["keyless-local"] = config.GatewayConfig{
			URL:    "http://127.0.0.1:11434/v1",
			API:    "openai-chat",
			NoAuth: false,
		}
		d.Contexts["default"] = ctx
		return nil
	}); err != nil {
		t.Fatalf("Mutate: %v", err)
	}

	errs := stage.Validate(deps)
	foundRemote := false
	for _, e := range errs {
		if e.Entity == "profiles.default" && e.Field == "gateways.keyless-remote" && strings.Contains(e.Message, "keyless") {
			foundRemote = true
		}
		if e.Field == "gateways.keyless-local" {
			t.Errorf("unexpected error on loopback keyless gateway: %v", e)
		}
	}
	if !foundRemote {
		t.Fatalf("expected keyless remote gateway validation error even with NoAuth=false, got: %v", errs)
	}
}

func TestDirtyCountForProfile_MultipleEditsAndPendingSecrets(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	stage := newConfigStage(sampleStageConfig(), cfgDir)

	if err := stage.Mutate(func(d *config.Config) error {
		w := d.Contexts["work"]
		w.Agent = "codex"
		w.Yolo = boolPtr(true)
		w.Match = []config.MatchRule{{Path: "~/work/**"}}
		w.Capabilities = append(slices.Clone(w.Capabilities), "docker")
		w.Gateways = map[string]config.GatewayConfig{
			"openrouter": {
				Preset: "openrouter",
				URL:    "https://openrouter.ai/api/v1",
				API:    "openai-chat",
				Store:  "default",
				Key:    "OPENROUTER_API_KEY",
			},
		}
		d.Contexts["work"] = w
		return nil
	}); err != nil {
		t.Fatalf("Mutate: %v", err)
	}
	if err := stage.StageSecret("default", "OPENROUTER_API_KEY", []byte("sk-or-test")); err != nil {
		t.Fatalf("StageSecret: %v", err)
	}

	expectedProfileDiffs := 0
	for _, de := range stage.Diff() {
		if de.Entity == "profiles.work" {
			expectedProfileDiffs++
		}
	}
	if expectedProfileDiffs < 4 {
		t.Fatalf("expected at least 4 diff entries for profiles.work, got %d: %+v", expectedProfileDiffs, stage.Diff())
	}

	got := dirtyCountForProfile(stage, stage.Draft(), "work")
	want := expectedProfileDiffs + 1 // +1 staged secret referenced by work
	if got != want || got <= 1 {
		t.Fatalf("dirtyCountForProfile(work) = %d, want %d (> 1)", got, want)
	}
	if defGot := dirtyCountForProfile(stage, stage.Draft(), "default"); defGot != 0 {
		t.Fatalf("dirtyCountForProfile(default) = %d, want 0", defGot)
	}
}

func TestProvidersModel_PresetCycleClearsStaleRegionAndProject(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	cfg := sampleStageConfig()
	ctx := cfg.Contexts["default"]
	ctx.Capabilities = append(ctx.Capabilities, "aws", "gcp")
	ctx.Gateways = map[string]config.GatewayConfig{
		"cloud": {
			Preset:  "vertex",
			Region:  "us-east5",
			Project: "my-gcp-proj",
		},
	}
	ctx.GatewayChoice = map[string]string{"claude": "cloud"}
	cfg.Contexts["default"] = ctx

	stage := newConfigStage(cfg, cfgDir)
	state := &dashboardState{
		configDir: cfgDir,
		homeDir:   home,
		cwd:       home,
		stage:     stage,
		cfg:       stage.Draft(),
	}
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	pm := newProvidersModel(state, theme)
	pm.SyncFromState("default")
	pm.editing = true
	pm.editName = "cloud"
	pm.syncEditSheet("default")

	// 1. Cycle vertex -> bedrock (Left): clears Project, preserves Region.
	pm, _ = pm.Update(tea.KeyPressMsg{Code: tea.KeyLeft}, "default")
	gw := stage.Draft().Contexts["default"].Gateways["cloud"]
	if gw.Preset != "bedrock" || gw.Project != "" || gw.Region != "us-east5" {
		t.Fatalf("after vertex -> bedrock: got %+v, want Preset=bedrock Project=\"\" Region=us-east5", gw)
	}
	if errs := stage.Validate(StageValidateDeps{HomeDir: home, ConfigDir: cfgDir}); len(errs) != 0 {
		t.Fatalf("bedrock after cycle failed validation: %v", errs)
	}

	// 2. Restore vertex with Region+Project, then cycle vertex -> custom -> anthropic (Right x2).
	if err := state.mutateProfile("default", func(c *config.Context) error {
		c.Gateways["cloud"] = config.GatewayConfig{
			Preset:  "vertex",
			Region:  "us-east5",
			Project: "my-gcp-proj",
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pm.syncEditSheet("default")
	pm, _ = pm.Update(tea.KeyPressMsg{Code: tea.KeyRight}, "default") // -> custom
	pm, _ = pm.Update(tea.KeyPressMsg{Code: tea.KeyRight}, "default") // -> anthropic
	gw = stage.Draft().Contexts["default"].Gateways["cloud"]
	if gw.Preset != "anthropic" || gw.Region != "" || gw.Project != "" {
		t.Fatalf("after vertex -> anthropic: got %+v, want Preset=anthropic Region=\"\" Project=\"\"", gw)
	}
	if errs := stage.Validate(StageValidateDeps{HomeDir: home, ConfigDir: cfgDir}); len(errs) != 0 {
		t.Fatalf("anthropic after vertex cycle failed validation: %v", errs)
	}

	// 3. Also verify cycling vertex -> ollama clears Region and Project and clears GatewayChoice-free config cleanly.
	if err := state.mutateProfile("default", func(c *config.Context) error {
		c.Gateways["cloud"] = config.GatewayConfig{
			Preset:  "vertex",
			Region:  "us-east5",
			Project: "my-gcp-proj",
		}
		delete(c.GatewayChoice, "claude")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pm.syncEditSheet("default")
	pm, _ = pm.Update(tea.KeyPressMsg{Code: tea.KeyLeft}, "default") // -> bedrock
	pm, _ = pm.Update(tea.KeyPressMsg{Code: tea.KeyLeft}, "default") // -> ollama
	gw = stage.Draft().Contexts["default"].Gateways["cloud"]
	if gw.Preset != "ollama" || gw.Region != "" || gw.Project != "" || !gw.NoAuth {
		t.Fatalf("after vertex -> ollama: got %+v, want Preset=ollama Region=\"\" Project=\"\" NoAuth=true", gw)
	}
	if errs := stage.Validate(StageValidateDeps{HomeDir: home, ConfigDir: cfgDir}); len(errs) != 0 {
		t.Fatalf("ollama after vertex cycle failed validation: %v", errs)
	}
}

func TestComputeProfileHealth_ValidationErrorsConsistencyAndRouting(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	makeState := func(mutate func(*config.Config)) *dashboardState {
		cfg := sampleStageConfig()
		// Use a binary guaranteed to exist on PATH and a keyless loopback gateway
		// so the clean baseline has zero unrelated health warnings.
		cfg.Agents["claude"] = config.AgentDef{Binary: "sh"}
		defCtx := cfg.Contexts["default"]
		defCtx.Gateways = map[string]config.GatewayConfig{
			"corp": {
				URL:    "http://127.0.0.1:11434/v1",
				API:    "openai-chat",
				NoAuth: true,
			},
		}
		cfg.Contexts["default"] = defCtx
		if mutate != nil {
			mutate(cfg)
		}
		stage := newConfigStage(cfg, cfgDir)
		return &dashboardState{
			configDir: cfgDir,
			homeDir:   home,
			cwd:       home,
			stage:     stage,
			cfg:       stage.Draft(),
		}
	}

	// 1. Valid profile -> 0 issues and Overview renders "Everything looks good".
	validState := makeState(nil)
	if issues := computeProfileHealth(validState, "default", nil); len(issues) != 0 {
		t.Fatalf("expected 0 health issues on valid config, got: %+v", issues)
	}
	ovr := newOverviewModel(validState, theme)
	ovr.SyncFromState("default")
	if view := ovr.View(100, 30, "default", nil); !strings.Contains(view, "Everything looks good") {
		t.Fatalf("expected 'Everything looks good' on clean profile:\n%s", view)
	}

	// 2. Sandbox validation error -> RouteProfileAccess and NOT "Everything looks good".
	sbxState := makeState(func(c *config.Config) {
		ctx := c.Contexts["default"]
		ctx.Sandbox = &config.SandboxRef{
			Inline: &config.SandboxPolicy{
				EnvAllow: []string{"PROD_MASTER_KEY"},
			},
		}
		c.Contexts["default"] = ctx
	})
	sbxIssues := computeProfileHealth(sbxState, "default", nil)
	if len(sbxIssues) == 0 || sbxIssues[0].fixRoute != RouteProfileAccess {
		t.Fatalf("expected RouteProfileAccess health issue for sandbox validation error, got: %+v", sbxIssues)
	}
	sbxOvr := newOverviewModel(sbxState, theme)
	sbxOvr.SyncFromState("default")
	if view := sbxOvr.View(100, 30, "default", nil); strings.Contains(view, "Everything looks good") || !strings.Contains(view, "1 item needs attention") {
		t.Fatalf("Overview showed green healthy state despite sandbox validation error:\n%s", view)
	}

	// 3. Gateway validation error -> RouteProfileProviders and NOT "Everything looks good".
	gwState := makeState(func(c *config.Config) {
		ctx := c.Contexts["default"]
		ctx.Gateways["broken"] = config.GatewayConfig{
			URL:    "https://api.example.com/v1",
			API:    "anthropic-messages",
			NoAuth: false,
		}
		c.Contexts["default"] = ctx
	})
	gwIssues := computeProfileHealth(gwState, "default", nil)
	if len(gwIssues) == 0 || gwIssues[0].fixRoute != RouteProfileProviders {
		t.Fatalf("expected RouteProfileProviders health issue for gateway validation error, got: %+v", gwIssues)
	}
	gwOvr := newOverviewModel(gwState, theme)
	gwOvr.SyncFromState("default")
	if view := gwOvr.View(100, 30, "default", nil); strings.Contains(view, "Everything looks good") {
		t.Fatalf("Overview showed green healthy state despite gateway validation error:\n%s", view)
	}

	// 4. Capability validation error -> RouteProfileTools and NOT "Everything looks good".
	capState := makeState(func(c *config.Config) {
		ctx := c.Contexts["default"]
		ctx.Capabilities = append(ctx.Capabilities, "nonexistent-cap")
		c.Contexts["default"] = ctx
	})
	capIssues := computeProfileHealth(capState, "default", nil)
	if len(capIssues) == 0 || capIssues[0].fixRoute != RouteProfileTools {
		t.Fatalf("expected RouteProfileTools health issue for capability validation error, got: %+v", capIssues)
	}
	capOvr := newOverviewModel(capState, theme)
	capOvr.SyncFromState("default")
	if view := capOvr.View(100, 30, "default", nil); strings.Contains(view, "Everything looks good") {
		t.Fatalf("Overview showed green healthy state despite capability validation error:\n%s", view)
	}

	// 5. General validation error -> RouteProfileGeneral and NOT "Everything looks good".
	genState := makeState(func(c *config.Config) {
		c.DefaultContext = "nonexistent-profile"
	})
	genIssues := computeProfileHealth(genState, "default", nil)
	if len(genIssues) == 0 || genIssues[0].fixRoute != RouteProfileGeneral {
		t.Fatalf("expected RouteProfileGeneral health issue for general validation error, got: %+v", genIssues)
	}
	genOvr := newOverviewModel(genState, theme)
	genOvr.SyncFromState("default")
	if view := genOvr.View(100, 30, "default", nil); strings.Contains(view, "Everything looks good") {
		t.Fatalf("Overview showed green healthy state despite general validation error:\n%s", view)
	}
}

func TestConfigStage_Validate_YubiKeyOnlyRecipient(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires POSIX /bin/sh")
	}
	home := t.TempDir()
	xdgCfg := filepath.Join(home, ".config")
	cfgDir := filepath.Join(xdgCfg, "aide")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdgCfg)
	t.Setenv("SOPS_AGE_KEY", "")
	t.Setenv("SOPS_AGE_KEY_FILE", "")

	ykRecip := "age1yubikey1q000000000000000000000000000000000000000000000000000abcdef"
	binDir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' '" + ykRecip + "'\n"
	if err := os.WriteFile(filepath.Join(binDir, "age-plugin-yubikey"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	recs, err := discoverAllRecipients()
	if err != nil {
		t.Fatalf("discoverAllRecipients() error = %v", err)
	}
	if len(recs) != 1 || recs[0].PublicKey != ykRecip {
		t.Fatalf("discoverAllRecipients() = %+v, want single %s", recs, ykRecip)
	}

	// Deduplication when SOPS_AGE_KEY also lists the same YubiKey recipient.
	t.Setenv("SOPS_AGE_KEY", "# public key: "+ykRecip+"\n")
	deduped, err := discoverAllRecipients()
	if err != nil {
		t.Fatalf("discoverAllRecipients(dedup) error = %v", err)
	}
	if len(deduped) != 1 || deduped[0].PublicKey != ykRecip {
		t.Fatalf("discoverAllRecipients(dedup) = %+v, want deduplicated single %s", deduped, ykRecip)
	}
	t.Setenv("SOPS_AGE_KEY", "")

	stage := newConfigStage(sampleStageConfig(), cfgDir)
	if err := stage.StageSecret("default", "CORP_API_KEY", []byte("tok")); err != nil {
		t.Fatalf("StageSecret failed: %v", err)
	}
	// DiscoverRecipients left nil to verify default uses discoverAllRecipients.
	errs := stage.Validate(StageValidateDeps{
		HomeDir:   home,
		ConfigDir: cfgDir,
	})
	if len(errs) != 0 {
		t.Fatalf("expected 0 validation errors for YubiKey-only new store, got: %v", errs)
	}
}

func TestToggleGuardOnPolicy_ExplicitLastGuardExcludesAlwaysGuards(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")

	cfg := sampleStageConfig()
	cfg.Sandboxes["explicit"] = config.SandboxPolicy{
		Guards: []string{"dev-credentials"},
	}
	cfg.Sandboxes["alldef"] = config.SandboxPolicy{
		Guards: []string{"all-default"},
	}
	stage := newConfigStage(cfg, cfgDir)

	defaultOnly := guards.ExpandGuardName("all-default")
	alwaysSet := make(map[string]bool)
	for _, g := range guards.AllGuards() {
		if g.Type() == "always" {
			alwaysSet[g.Name()] = true
		}
	}

	// Toggle off the last guard in an explicit guards: [dev-credentials] list via
	// the policyPanel's OnToggle callback (exercises view_access.go:384 wiring).
	state := &dashboardState{stage: stage, homeDir: home, cwd: home}
	panel := newPolicyPanel(state, tui.DefaultTheme(), "test-")
	expPol := stage.Draft().Sandboxes["explicit"]
	panel.syncProtections(&expPol, false, func(fn func(*config.SandboxPolicy) error) error {
		return stage.Mutate(func(d *config.Config) error {
			sp := d.Sandboxes["explicit"]
			if err := fn(&sp); err != nil {
				return err
			}
			d.Sandboxes["explicit"] = sp
			return nil
		})
	})
	toggled := false
	for _, r := range panel.protSheet.Rows() {
		if r.ID == "pr-guard-dev-credentials" {
			if err := r.OnToggle(false); err != nil {
				t.Fatalf("OnToggle(dev-credentials, false): %v", err)
			}
			toggled = true
			break
		}
	}
	if !toggled {
		t.Fatalf("pr-guard-dev-credentials row not found")
	}

	// Also verify expanding "all-default" excludes always guards.
	if err := stage.Mutate(func(d *config.Config) error {
		ad := d.Sandboxes["alldef"]
		toggleGuardOnPolicy(&ad, "dev-credentials", false, defaultOnly)
		d.Sandboxes["alldef"] = ad
		return nil
	}); err != nil {
		t.Fatalf("Mutate: %v", err)
	}

	explicitPol := stage.Draft().Sandboxes["explicit"]
	if len(explicitPol.Guards) != 0 {
		t.Fatalf("expected explicit pol.Guards empty, got %v", explicitPol.Guards)
	}
	if len(explicitPol.Unguard) == 0 {
		t.Fatalf("expected explicit pol.Unguard populated with default guards")
	}
	for _, u := range explicitPol.Unguard {
		if alwaysSet[u] {
			t.Errorf("pol.Unguard must not contain always guard %q (unguard=%v)", u, explicitPol.Unguard)
		}
	}
	if err := sandbox.ValidateSandboxConfig(&explicitPol); err != nil {
		t.Fatalf("ValidateSandboxConfig(explicit) failed: %v", err)
	}

	alldefPol := stage.Draft().Sandboxes["alldef"]
	for _, g := range alldefPol.Guards {
		if alwaysSet[g] {
			t.Errorf("expanded pol.Guards must not contain always guard %q (guards=%v)", g, alldefPol.Guards)
		}
	}
	if err := sandbox.ValidateSandboxConfig(&alldefPol); err != nil {
		t.Fatalf("ValidateSandboxConfig(alldef) failed: %v", err)
	}

	errs := stage.Validate(StageValidateDeps{HomeDir: home, ConfigDir: cfgDir})
	if len(errs) != 0 {
		t.Fatalf("expected 0 stage validation errors, got: %v", errs)
	}
}

func TestAllowSubprocess_NilDefaultsTrueInUIAndDiff(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")

	// 1. UI toggle reflects nil -> true, false -> false, true -> true.
	findSubprocRow := func(rows []tui.PropertyRow) tui.PropertyRow {
		for _, r := range rows {
			if r.ID == "pr-subproc" {
				return r
			}
		}
		t.Fatal("pr-subproc row not found")
		return tui.PropertyRow{}
	}

	state := &dashboardState{
		stage:   newConfigStage(sampleStageConfig(), cfgDir),
		homeDir: home,
		cwd:     home,
	}
	page := newPolicyPanel(state, tui.DefaultTheme(), "test-")

	page.syncProtections(nil, false, nil)
	if !findSubprocRow(page.protSheet.Rows()).BoolVal {
		t.Errorf("nil policy: expected Allow Subprocesses toggle true")
	}
	page.syncProtections(&config.SandboxPolicy{}, false, nil)
	if !findSubprocRow(page.protSheet.Rows()).BoolVal {
		t.Errorf("nil AllowSubprocess: expected Allow Subprocesses toggle true")
	}
	page.syncProtections(&config.SandboxPolicy{AllowSubprocess: boolPtr(false)}, false, nil)
	if findSubprocRow(page.protSheet.Rows()).BoolVal {
		t.Errorf("AllowSubprocess=false: expected Allow Subprocesses toggle false")
	}
	page.syncProtections(&config.SandboxPolicy{AllowSubprocess: boolPtr(true)}, false, nil)
	if !findSubprocRow(page.protSheet.Rows()).BoolVal {
		t.Errorf("AllowSubprocess=true: expected Allow Subprocesses toggle true")
	}

	// 2. Review & Save diff warning transitions between nil, false, and true.
	hasSubprocWarn := func(diffs []DiffEntry) bool {
		for _, d := range diffs {
			if d.Severity == SeverityWarning && strings.Contains(d.Summary, "allow_subprocess: true") {
				return true
			}
		}
		return false
	}

	cases := []struct {
		name     string
		base     *bool
		draft    *bool
		wantWarn bool
	}{
		{"nil->true", nil, boolPtr(true), false},
		{"true->nil", boolPtr(true), nil, false},
		{"nil->false", nil, boolPtr(false), false},
		{"true->false", boolPtr(true), boolPtr(false), false},
		{"false->true", boolPtr(false), boolPtr(true), true},
		{"false->nil", boolPtr(false), nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := sampleStageConfig()
			sp := cfg.Sandboxes["strict"]
			sp.AllowSubprocess = tc.base
			cfg.Sandboxes["strict"] = sp

			st := newConfigStage(cfg, cfgDir)
			if err := st.Mutate(func(d *config.Config) error {
				dsp := d.Sandboxes["strict"]
				dsp.AllowSubprocess = tc.draft
				d.Sandboxes["strict"] = dsp
				return nil
			}); err != nil {
				t.Fatalf("Mutate: %v", err)
			}
			got := hasSubprocWarn(st.Diff())
			if got != tc.wantWarn {
				t.Errorf("%s: allow_subprocess warning = %v, want %v (diffs=%+v)", tc.name, got, tc.wantWarn, st.Diff())
			}
		})
	}
}

func TestValidateCapabilities_DenyWithNeverAllowAndMidPathDoubleStar(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	cfg := sampleStageConfig()
	cfg.NeverAllow = []string{"~/.ssh"}
	cfg.Capabilities["restrict-ssh"] = config.CapabilityDef{
		Description: "Explicitly denies ~/.ssh",
		Deny:        []string{"~/.ssh"},
	}

	stage := newConfigStage(cfg, cfgDir)
	errs := stage.Validate(StageValidateDeps{HomeDir: home, ConfigDir: cfgDir})
	if len(errs) != 0 {
		t.Fatalf("expected custom capability with deny:[~/.ssh] alongside never_allow:[~/.ssh] to pass, got: %v", errs)
	}

	for _, p := range []string{
		"~/foo/**/bar",
		"~/a/**b",
		"/etc/**/passwd",
		"~/tool-cache/**",
		"~/tool-logs/*.log",
		"  ~/mid/**/leaf  ",
	} {
		if got, want := hasMidPathDoubleStar(p), sandbox.HasMidPathDoubleStar(p); got != want {
			t.Errorf("hasMidPathDoubleStar(%q) = %v, want %v (sandbox.HasMidPathDoubleStar)", p, got, want)
		}
	}
}

func TestConfigStage_Validate_RejectsUnexpandedDollarHome(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")

	cases := []struct {
		name      string
		mutate    func(*config.Config)
		wantField string
	}{
		{
			name: "never_allow $HOME",
			mutate: func(c *config.Config) {
				c.NeverAllow = append(c.NeverAllow, "$HOME/.config/aide")
			},
			wantField: "never_allow",
		},
		{
			name: "sandbox preset writable_extra ${HOME}",
			mutate: func(c *config.Config) {
				sp := c.Sandboxes["strict"]
				sp.WritableExtra = append(sp.WritableExtra, "${HOME}/work")
				c.Sandboxes["strict"] = sp
			},
			wantField: "writable_extra",
		},
		{
			name: "sandbox preset readable_extra $HOME",
			mutate: func(c *config.Config) {
				sp := c.Sandboxes["strict"]
				sp.ReadableExtra = append(sp.ReadableExtra, "$HOME")
				c.Sandboxes["strict"] = sp
			},
			wantField: "readable_extra",
		},
		{
			name: "sandbox preset denied_extra ${HOME}",
			mutate: func(c *config.Config) {
				sp := c.Sandboxes["strict"]
				sp.DeniedExtra = append(sp.DeniedExtra, "${HOME}/.kube")
				c.Sandboxes["strict"] = sp
			},
			wantField: "denied_extra",
		},
		{
			name: "profile inline sandbox writable $HOME",
			mutate: func(c *config.Config) {
				ctx := c.Contexts["default"]
				ctx.Sandbox = &config.SandboxRef{
					Inline: &config.SandboxPolicy{
						Writable: []string{"$HOME/out"},
					},
				}
				c.Contexts["default"] = ctx
			},
			wantField: "sandbox.writable",
		},
		{
			name: "profile inline sandbox readable_extra ${HOME}",
			mutate: func(c *config.Config) {
				ctx := c.Contexts["default"]
				ctx.Sandbox = &config.SandboxRef{
					Inline: &config.SandboxPolicy{
						ReadableExtra: []string{"${HOME}/docs"},
					},
				}
				c.Contexts["default"] = ctx
			},
			wantField: "sandbox.readable_extra",
		},
		{
			name: "capability readable $HOME",
			mutate: func(c *config.Config) {
				capDef := c.Capabilities["mytool"]
				capDef.Readable = append(capDef.Readable, "$HOME/cfg")
				c.Capabilities["mytool"] = capDef
			},
			wantField: "readable",
		},
		{
			name: "capability writable ${HOME}",
			mutate: func(c *config.Config) {
				capDef := c.Capabilities["mytool"]
				capDef.Writable = append(capDef.Writable, "${HOME}/data")
				c.Capabilities["mytool"] = capDef
			},
			wantField: "writable",
		},
		{
			name: "capability deny $HOME",
			mutate: func(c *config.Config) {
				capDef := c.Capabilities["mytool"]
				capDef.Deny = append(capDef.Deny, "$HOME/.secrets")
				c.Capabilities["mytool"] = capDef
			},
			wantField: "deny",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := sampleStageConfig()
			tc.mutate(cfg)
			stage := newConfigStage(cfg, cfgDir)
			errs := stage.Validate(StageValidateDeps{HomeDir: home, ConfigDir: cfgDir})
			matched := false
			for _, ve := range errs {
				if ve.Field == tc.wantField && strings.Contains(ve.Message, "unexpanded $HOME") {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("expected validation error on field %q mentioning 'unexpanded $HOME', got: %+v", tc.wantField, errs)
			}
		})
	}

	// Canonical tilde paths pass cleanly.
	validCfg := sampleStageConfig()
	validCfg.NeverAllow = append(validCfg.NeverAllow, "~/.config/aide")
	validStage := newConfigStage(validCfg, cfgDir)
	if errs := validStage.Validate(StageValidateDeps{HomeDir: home, ConfigDir: cfgDir}); len(errs) != 0 {
		t.Fatalf("expected canonical tilde paths to pass validation, got: %+v", errs)
	}
}

func TestConfigStage_StageProposal_PresetForkDisabledAndAtomic(t *testing.T) {
	t.Parallel()
	cfgDir := t.TempDir()

	// 1. Named preset: rejected when requiresPresetFork=false, forked into inline copy when true without mutating shared preset.
	cfg := sampleStageConfig()
	cfg.Sandboxes = map[string]config.SandboxPolicy{
		"corp": {ReadableExtra: []string{"/opt/corp"}},
	}
	w := cfg.Contexts["work"]
	w.Sandbox = &config.SandboxRef{ProfileName: "corp"}
	cfg.Contexts["work"] = w
	stage := newConfigStage(cfg, cfgDir)

	items := []session.ValidatedProposalItem{
		{Kind: session.ProposalKindCapability, Value: "go", Status: session.SelectableChecked},
		{Kind: session.ProposalKindReadable, Value: "/opt/extra", Status: session.SelectableChecked, RequiresPresetFork: true},
		{Kind: session.ProposalKindReadable, Value: "~/.ssh", Status: session.Blocked},
	}
	if err := stage.StageProposal("work", items, false); err == nil {
		t.Fatal("expected preset fork error when requiresPresetFork=false")
	}
	if stage.Dirty() {
		t.Fatal("failed StageProposal must not mark stage dirty")
	}
	if err := stage.StageProposal("work", items, true); err != nil {
		t.Fatalf("StageProposal with preset fork failed: %v", err)
	}
	gotWork := stage.Draft().Contexts["work"]
	if gotWork.Sandbox == nil || gotWork.Sandbox.Inline == nil || gotWork.Sandbox.ProfileName != "" {
		t.Fatalf("expected detached inline sandbox, got %+v", gotWork.Sandbox)
	}
	if !slices.Contains(gotWork.Sandbox.Inline.ReadableExtra, "/opt/corp") || !slices.Contains(gotWork.Sandbox.Inline.ReadableExtra, "/opt/extra") {
		t.Fatalf("expected cloned preset + new path, got %v", gotWork.Sandbox.Inline.ReadableExtra)
	}
	if slices.Contains(gotWork.Sandbox.Inline.ReadableExtra, "~/.ssh") {
		t.Fatalf("blocked item was staged")
	}
	if slices.Contains(stage.Draft().Sandboxes["corp"].ReadableExtra, "/opt/extra") {
		t.Fatalf("shared preset 'corp' was mutated")
	}

	// 2. Disabled sandbox: refuses sandbox mutations cleanly.
	cfgDis := sampleStageConfig()
	wd := cfgDis.Contexts["work"]
	wd.Sandbox = &config.SandboxRef{Disabled: true}
	cfgDis.Contexts["work"] = wd
	stageDis := newConfigStage(cfgDis, cfgDir)
	if err := stageDis.StageProposal("work", []session.ValidatedProposalItem{
		{Kind: session.ProposalKindReadable, Value: "/opt/extra", Status: session.SelectableChecked},
	}, true); err == nil || !strings.Contains(err.Error(), "Disabled") {
		t.Fatalf("expected Disabled sandbox error, got: %v", err)
	}

	// 3. Invalid port mid-batch must not partially mutate draftCfg.
	stageAtom := newConfigStage(sampleStageConfig(), cfgDir)
	if err := stageAtom.StageProposal("work", []session.ValidatedProposalItem{
		{Kind: session.ProposalKindCapability, Value: "terraform", Status: session.SelectableChecked},
		{Kind: session.ProposalKindAllowPort, Value: "not-a-port", Status: session.SelectableChecked},
	}, true); err == nil {
		t.Fatal("expected invalid port error")
	}
	if slices.Contains(stageAtom.Draft().Contexts["work"].Capabilities, "terraform") {
		t.Fatal("partial mutation leaked into draftCfg after error")
	}

	// 4. Non-sandbox proposal items (NewCapability, MatchRule, DefaultAgent) stage cleanly even on Disabled sandbox.
	if err := stageDis.StageProposal("work", []session.ValidatedProposalItem{
		{
			Kind:   session.ProposalKindNewCapability,
			Value:  "deployctl",
			Status: session.SelectableUnchecked,
			NewCapability: &session.NewCapabilitySpec{
				Name:        "deployctl",
				Description: "Deploy CLI",
				Writable:    []string{"~/.deployctl"},
				EnvAllow:    []string{"DEPLOY_ENV"},
			},
		},
		{
			Kind:      session.ProposalKindMatchRule,
			Value:     "+path:/work/new-repo",
			Status:    session.SelectableUnchecked,
			MatchRule: &session.MatchRuleProposal{Path: "/work/new-repo"},
		},
		{
			Kind:   session.ProposalKindDefaultAgent,
			Value:  "codex",
			Status: session.SelectableUnchecked,
		},
	}, false); err != nil {
		t.Fatalf("expected non-sandbox items to stage cleanly on disabled sandbox, got: %v", err)
	}
	draft := stageDis.Draft()
	if _, ok := draft.Capabilities["deployctl"]; !ok {
		t.Error("expected deployctl staged in draft.Capabilities")
	}
	if !slices.Contains(draft.Contexts["work"].Capabilities, "deployctl") {
		t.Error("expected deployctl attached to work profile")
	}
	if draft.Contexts["work"].Agent != "codex" {
		t.Errorf("expected work agent = codex, got %q", draft.Contexts["work"].Agent)
	}
	if len(draft.Contexts["work"].Match) == 0 || draft.Contexts["work"].Match[len(draft.Contexts["work"].Match)-1].Path != "/work/new-repo" {
		t.Errorf("expected match rule staged on work, got %+v", draft.Contexts["work"].Match)
	}
}

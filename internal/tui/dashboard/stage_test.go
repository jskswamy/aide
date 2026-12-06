package dashboard

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/secrets"
)

func boolPtr(v bool) *bool { return &v }

func sampleStageConfig() *config.Config {
	return &config.Config{
		ProfileSchema:  true,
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
		{
			name:           "LegacyMonolithic",
			cfg:            &config.Config{LegacyMonolithic: true},
			wantReasonPart: "Run 'aide config migrate --write' to edit",
		},
		{
			name:           "NeedsGatewayMigration",
			cfg:            &config.Config{NeedsGatewayMigration: true},
			wantReasonPart: "Run 'aide config migrate --write' to edit",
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
		sb.EnvAllow = []string{"PROD_*", "ANTHROPIC_API_KEY"}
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
		"ANTHROPIC_API_KEY",
	} {
		if !strings.Contains(errStr, want) {
			t.Errorf("Validate() missing expected EnvAllow conflict %q in:\n%s", want, errStr)
		}
	}
}

package launcher

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionhost"
)

func TestCollectSecretValuesAndIsPathDenied(t *testing.T) {
	vals := collectSecretValues(
		map[string]string{"SHORT": "1234", "LONG": "super-secret-value-1"},
		map[string]string{"DUP": "super-secret-value-1", "OTHER": "another-secret-val"},
	)
	if len(vals) != 2 || !slices.Contains(vals, "super-secret-value-1") || !slices.Contains(vals, "another-secret-val") {
		t.Fatalf("collectSecretValues = %v", vals)
	}

	dir := t.TempDir()
	sub := filepath.Join(dir, "handoff-1.md")
	if !isPathDenied(sub, []string{dir}) {
		t.Fatalf("expected nested file %q denied under %q", sub, dir)
	}
	if isPathDenied(dir+"-other", []string{dir}) {
		t.Fatalf("sibling prefix should not be denied")
	}
}

func TestNewRuntimeDir_CanonicalizesSymlinkParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink test")
	}
	realBase := t.TempDir()
	linkParent := t.TempDir()
	symBase := filepath.Join(linkParent, "xdg-rt")
	if err := os.Symlink(realBase, symBase); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", symBase)
	rt, err := NewRuntimeDir()
	if err != nil {
		t.Fatalf("NewRuntimeDir error: %v", err)
	}
	defer func() { _ = rt.Cleanup() }()

	canonReal, _ := filepath.EvalSymlinks(realBase)
	if !strings.HasPrefix(rt.Path(), canonReal) {
		t.Fatalf("rt.Path() = %q, want prefix %q", rt.Path(), canonReal)
	}
}

func TestMakePrepareSwitch_MultiHopSecretScrubAndFreshCleanup(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	_ = os.MkdirAll(cfgDir, 0o700)
	_ = os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\nsandbox:\n  disabled: true\n"), 0o600)

	// Fake agent binaries on PATH so ResolveAgentBinary/LookPath succeed.
	binDir := t.TempDir()
	for _, name := range []string{"claude", "agy", "goose"} {
		p := filepath.Join(binDir, name)
		_ = os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o700)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	rtDir := t.TempDir()
	sbDir := t.TempDir()
	l := &Launcher{
		ConfigDir:   cfgDir,
		Interactive: false,
	}

	prepareSwitch := l.makePrepareSwitch(proj, home, proj, rtDir, sbDir, false, "default", "", "amp", nil, nil)

	claudeDesc, _ := harness.Lookup("claude")
	agyDesc, _ := harness.Lookup("agy")
	gooseDesc, _ := harness.Lookup("goose")

	// Hop 1: amp -> claude (passive): creates handoff-*.md, scrubs PrevSpec.SecretValues,
	// attaches --append-system-prompt-file, and retains prior block in memory.
	cand1 := session.State{AideSessionID: "550e8400-e29b-41d4-a716-446655440000", CWD: proj, ProjectRoot: proj, Profile: "default", Harness: "claude", Agent: "claude"}
	rebuilt1, notice1, err := prepareSwitch(context.Background(), sessionhost.SwitchRequest{
		PrevSpec: &sessionhost.GenerationSpec{
			State:        session.State{Harness: "amp"},
			SecretValues: []string{"custom-sops-token-42"},
		},
		NextSpec: &sessionhost.GenerationSpec{
			State:          cand1,
			HarnessDesc:    claudeDesc,
			HasHarnessDesc: true,
		},
		Candidate:  cand1,
		ChangeSet:  &session.ChangeSet{Harness: "claude", TransferMode: config.HarnessSwitchTransfer},
		GenNum:     2,
		VTFallback: "Hop 1 context with custom-sops-token-42",
	})
	if err != nil {
		t.Fatalf("hop 1 PrepareSwitch error: %v", err)
	}
	if rebuilt1 == nil || !strings.Contains(notice1, "attached silently") {
		t.Fatalf("unexpected hop 1 result: rebuilt=%v notice=%q", rebuilt1 != nil, notice1)
	}
	// Transient HandoffArgs must be in Args, NOT in State.UserArgs.
	idx := slices.Index(rebuilt1.Args, "--append-system-prompt-file")
	if idx < 0 || idx+1 >= len(rebuilt1.Args) {
		t.Fatalf("missing --append-system-prompt-file in %v", rebuilt1.Args)
	}
	if len(rebuilt1.State.UserArgs) != 0 {
		t.Fatalf("HandoffArgs leaked into State.UserArgs: %v", rebuilt1.State.UserArgs)
	}
	h1Bytes, err := os.ReadFile(rebuilt1.Args[idx+1])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(h1Bytes), "custom-sops-token-42") || !strings.Contains(string(h1Bytes), "Hop 1 context") {
		t.Fatalf("hop 1 handoff content invalid: %s", string(h1Bytes))
	}

	// Hop 2: claude (passive) -> agy (interactive): carries Hop 1 context from memory even if
	// hop 1 handoff file was tampered or removed!
	_ = os.WriteFile(rebuilt1.Args[idx+1], []byte("TAMPERED_ON_DISK"), 0o600)
	cand2 := cand1.Clone()
	cand2.Harness = "agy"
	cand2.Agent = "agy"
	rebuilt2, _, err := prepareSwitch(context.Background(), sessionhost.SwitchRequest{
		PrevSpec: rebuilt1,
		NextSpec: &sessionhost.GenerationSpec{
			State:          cand2,
			HarnessDesc:    agyDesc,
			HasHarnessDesc: true,
		},
		Candidate:  cand2,
		ChangeSet:  &session.ChangeSet{Harness: "agy", TransferMode: config.HarnessSwitchTransfer},
		GenNum:     3,
		VTFallback: "Hop 2 follow-up",
	})
	if err != nil {
		t.Fatalf("hop 2 PrepareSwitch error: %v", err)
	}
	iIdx := slices.Index(rebuilt2.Args, "-i")
	if iIdx < 0 || iIdx+1 >= len(rebuilt2.Args) {
		t.Fatalf("missing -i handoff prompt for agy in %v", rebuilt2.Args)
	}
	// Verify handoff file in rtDir contains Hop 1 + Hop 2 and NOT TAMPERED_ON_DISK.
	entries, _ := os.ReadDir(rtDir)
	if len(entries) != 1 {
		t.Fatalf("expected exactly 1 handoff file in rtDir, got %d", len(entries))
	}
	h2Bytes, _ := os.ReadFile(filepath.Join(rtDir, entries[0].Name()))
	if strings.Contains(string(h2Bytes), "TAMPERED_ON_DISK") {
		t.Fatalf("PrepareSwitch read tampered handoff file from disk!")
	}
	if !strings.Contains(string(h2Bytes), "Hop 1 context") || !strings.Contains(string(h2Bytes), "Hop 2 follow-up") {
		t.Fatalf("multi-hop handoff missing expected context:\n%s", string(h2Bytes))
	}

	// Hop 3: Notice-only harness (goose) with RuntimeDirDenied=true returns error and unlinks file.
	cand3 := cand2.Clone()
	cand3.Harness = "goose"
	cand3.Agent = "goose"
	if _, _, err := prepareSwitch(context.Background(), sessionhost.SwitchRequest{
		PrevSpec: rebuilt2,
		NextSpec: &sessionhost.GenerationSpec{
			State:            cand3,
			HarnessDesc:      gooseDesc,
			HasHarnessDesc:   true,
			RuntimeDirDenied: true,
		},
		Candidate:  cand3,
		ChangeSet:  &session.ChangeSet{Harness: "goose", TransferMode: config.HarnessSwitchTransfer},
		GenNum:     4,
		VTFallback: "Hop 3",
	}); err == nil {
		t.Fatal("expected error when NextSpec.RuntimeDirDenied is true")
	}

	// Hop 4: --transfer fresh clears prior handoff files and returns (nil, "", nil).
	rebuiltFresh, noticeFresh, err := prepareSwitch(context.Background(), sessionhost.SwitchRequest{
		PrevSpec:  rebuilt2,
		NextSpec:  &sessionhost.GenerationSpec{State: cand1, HarnessDesc: claudeDesc, HasHarnessDesc: true},
		Candidate: cand1,
		ChangeSet: &session.ChangeSet{Harness: "claude", TransferMode: config.HarnessSwitchFresh},
		GenNum:    5,
	})
	if err != nil || rebuiltFresh != nil || noticeFresh != "" {
		t.Fatalf("fresh switch = (%v, %q, %v), want (nil, \"\", nil)", rebuiltFresh, noticeFresh, err)
	}
	entriesAfterFresh, _ := os.ReadDir(rtDir)
	if len(entriesAfterFresh) != 0 {
		t.Fatalf("fresh switch left stale files in rtDir: %v", entriesAfterFresh)
	}
}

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
	_ = os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o700)
	_ = os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600)
	_ = os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\nsandbox: false\n"), 0o600)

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

	mem := &handoffMemory{}
	prepareGen := l.makePrepareGeneration(proj, home, proj, rtDir, sbDir, false, "default", "", "amp", nil, nil, mem)
	prepareSwitch := l.makePrepareSwitch(proj, home, proj, rtDir, sbDir, false, "default", "", "amp", nil, nil, mem)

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

	// Verify same-harness permission restart on passive claude re-attaches Hop 1 context from memory.
	restartedClaude, err := prepareGen(context.Background(), rebuilt1.State, &session.ChangeSet{WithCaps: []string{"go"}}, 3)
	if err != nil {
		t.Fatalf("same-harness claude restart failed: %v", err)
	}
	if restartedClaude.HandoffFile == "" || !slices.Contains(restartedClaude.Args, "--append-system-prompt-file") {
		t.Fatalf("same-harness passive restart dropped transferred context: handoff=%q args=%v", restartedClaude.HandoffFile, restartedClaude.Args)
	}
	if reattachRaw, rerr := os.ReadFile(restartedClaude.HandoffFile); rerr != nil || !strings.Contains(string(reattachRaw), "Hop 1 context") {
		t.Fatalf("re-attached handoff missing Hop 1 context: err=%v body=%q", rerr, string(reattachRaw))
	}
	_ = restartedClaude.ApplyRes.Close()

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

	// Hop 2b: agy (interactive) -> claude must STILL retain Hop 1 + Hop 2 context from memory!
	rebuilt2b, _, err := prepareSwitch(context.Background(), sessionhost.SwitchRequest{
		PrevSpec: rebuilt2,
		NextSpec: &sessionhost.GenerationSpec{
			State:          cand1,
			HarnessDesc:    claudeDesc,
			HasHarnessDesc: true,
		},
		Candidate:  cand1,
		ChangeSet:  &session.ChangeSet{Harness: "claude", TransferMode: config.HarnessSwitchTransfer},
		GenNum:     4,
		VTFallback: "Hop 2b follow-up",
	})
	if err != nil {
		t.Fatalf("hop 2b PrepareSwitch error: %v", err)
	}
	if h2bRaw, rerr := os.ReadFile(rebuilt2b.HandoffFile); rerr != nil || !strings.Contains(string(h2bRaw), "Hop 1 context") || !strings.Contains(string(h2bRaw), "Hop 2b follow-up") {
		t.Fatalf("multi-hop through interactive target lost earlier context: err=%v body=%q", rerr, string(h2bRaw))
	}
	_ = rebuilt2b.ApplyRes.Close()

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

func TestResolveDefaultHarnessSwitch_RespectsTrustGateAndIgnoreProjectConfig(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\npreferences:\n  harness_switch: fresh\n"), 0o600)
	_ = os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\nsandbox: false\n"), 0o600)

	proj := t.TempDir()
	// Untrusted .aide.yaml attempts to override global fresh -> transfer.
	_ = os.WriteFile(filepath.Join(proj, ".aide.yaml"), []byte("preferences:\n  harness_switch: transfer\n"), 0o600)

	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	l := &Launcher{ConfigDir: cfgDir, Interactive: false}
	if got := l.resolveDefaultHarnessSwitch(proj); got != config.HarnessSwitchFresh {
		t.Fatalf("untrusted .aide.yaml bypassed trust gate: got %q, want %q", got, config.HarnessSwitchFresh)
	}

	// Even with IgnoreProjectConfig, global fresh must win.
	lIgnore := &Launcher{ConfigDir: cfgDir, Interactive: false, IgnoreProjectConfig: true}
	if got := lIgnore.resolveDefaultHarnessSwitch(proj); got != config.HarnessSwitchFresh {
		t.Fatalf("IgnoreProjectConfig did not drop project override: got %q, want %q", got, config.HarnessSwitchFresh)
	}
}

func TestPrepareGeneration_PostSwitchRestartDropsOldLaunchGateway(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\nagents:\n  claude:\n    binary: claude\n  codex:\n    binary: codex\n"), 0o600)
	_ = os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\nsandbox: false\ngateways:\n  claude-only:\n    url: http://127.0.0.1:18080\n    agents: [claude]\n"), 0o600)

	binDir := t.TempDir()
	for _, name := range []string{"claude", "codex"} {
		_ = os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\nexit 0\n"), 0o700)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	proj := t.TempDir()
	rtDir := t.TempDir()
	sbDir := t.TempDir()
	// Launched originally on claude with a claude-only --gateway.
	l := &Launcher{
		ConfigDir:      cfgDir,
		Interactive:    false,
		Credentials:    []string{"claude-only"},
		CredentialsSet: true,
	}
	prepareGen := l.makePrepareGeneration(proj, home, proj, rtDir, sbDir, false, "default", "", "claude", nil, nil, nil)

	// After switching to codex, a subsequent same-harness permission restart (cs.Harness == "")
	// must NOT reuse launch-time claude-only --gateway.
	codexCand := session.State{
		AideSessionID:    "550e8400-e29b-41d4-a716-446655440099",
		CWD:              proj,
		ProjectRoot:      proj,
		Profile:          "default",
		Agent:            "codex",
		Harness:          "codex",
		HarnessSessionID: "codex-sid-1",
	}
	spec, err := prepareGen(context.Background(), codexCand, &session.ChangeSet{WithCaps: []string{"go"}}, 3)
	if err != nil {
		t.Fatalf("post-switch permission restart failed due to stale launch gateway: %v", err)
	}
	_ = spec.ApplyRes.Close()
}

func TestPrepareGeneration_FailedPassiveRestartCleansOwnedHandoffFile(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\nagents:\n  claude:\n    binary: claude\n"), 0o600)
	_ = os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\nsandbox: false\n"), 0o600)

	binDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\nexit 0\n"), 0o700)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	proj := t.TempDir()
	rtDir := t.TempDir()
	sbDir := t.TempDir()
	mem := &handoffMemory{}
	mem.set("Retained prior context", "codex")

	l := &Launcher{ConfigDir: cfgDir, Interactive: false}
	prepareGen := l.makePrepareGeneration(proj, home, proj, rtDir, sbDir, false, "default", "", "claude", nil, nil, mem)

	// Referencing a missing SOPS store fails AFTER passive handoff creation;
	// the newly created handoff-*.md must be cleaned up immediately on error.
	badCand := session.State{
		AideSessionID:    "550e8400-e29b-41d4-a716-446655440088",
		CWD:              proj,
		ProjectRoot:      proj,
		Profile:          "default",
		Agent:            "claude",
		Harness:          "claude",
		HarnessSessionID: "claude-sid-1",
		SessionSecretRefs: map[string]session.SecretRef{
			"BROKEN_TOK": {Store: "nonexistent-store", Key: "tok"},
		},
	}
	if _, err := prepareGen(context.Background(), badCand, nil, 3); err == nil {
		t.Fatal("expected prepareGen to fail for missing secret store")
	}
	entries, err := os.ReadDir(rtDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("failed passive restart leaked handoff files in rtDir: %v", entries)
	}
}

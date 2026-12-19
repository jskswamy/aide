package launcher

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionhost"
)

func TestPrepareGeneration_FreshAndHandoffSeedInsteadOfResumeOrContinue(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	_ = os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o700)
	_ = os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: work\n"), 0o600)
	_ = os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: claude\nsandbox: false\ngateways:\n  gw0:\n    url: http://127.0.0.1:4000\n  gw1:\n    url: http://127.0.0.1:4001\n"), 0o600)

	binDir := t.TempDir()
	for _, name := range []string{"claude", "codex"} {
		_ = os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\nexit 0\n"), 0o700)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	l := &Launcher{ConfigDir: cfgDir, Interactive: false}
	rtDir := t.TempDir()
	sbDir := t.TempDir()
	mem := &handoffMemory{}
	mem.set("stale-prior-block", "codex")
	prep := l.makePrepareGeneration(proj, home, proj, rtDir, sbDir, false, "work", "", "claude", nil, nil, mem)

	base, err := session.NewState(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	base.CWD = proj
	base.ProjectRoot = proj
	base.Profile = "work"
	base.Agent = "claude"
	base.Harness = "claude"
	base.HarnessSessionID = "550e8400-e29b-41d4-a716-446655440001"
	base.Gateway = "gw1"

	// 1. ResumeModeFresh on claude (seeded harness): uses --session-id <new-uuid>, never --resume/--continue, preserves gateway.
	freshCS := &session.ChangeSet{ResumeTarget: &session.ResumeTarget{Mode: session.ResumeModeFresh, Harness: "claude"}}
	candFresh, err := freshCS.Apply(base)
	if err != nil {
		t.Fatal(err)
	}
	specFresh, err := prep(context.Background(), candFresh, freshCS, 2)
	if err != nil {
		t.Fatalf("prepareGeneration fresh claude error: %v", err)
	}
	defer func() { _ = specFresh.ApplyRes.Close() }()
	if slices.Contains(specFresh.Args, "--resume") || slices.Contains(specFresh.Args, "--continue") || slices.Contains(specFresh.Args, "-c") {
		t.Fatalf("fresh claude must not pass resume/continue args, got %v", specFresh.Args)
	}
	sidIdx := slices.Index(specFresh.Args, "--session-id")
	if sidIdx < 0 || sidIdx+1 >= len(specFresh.Args) || specFresh.Args[sidIdx+1] == base.HarnessSessionID {
		t.Fatalf("fresh claude expected new --session-id, got args=%v", specFresh.Args)
	}
	if specFresh.State.HarnessSessionID != specFresh.Args[sidIdx+1] {
		t.Fatalf("specFresh.State.HarnessSessionID = %q, want %q", specFresh.State.HarnessSessionID, specFresh.Args[sidIdx+1])
	}
	if specFresh.State.Gateway != "gw1" {
		t.Fatalf("fresh same-harness lost Gateway: got %q, want gw1", specFresh.State.Gateway)
	}
	if specFresh.HandoffFile != "" {
		t.Fatalf("fresh claude must not attach handoff file, got %q", specFresh.HandoffFile)
	}
	if p, _ := mem.get(); p != "" {
		t.Fatalf("fresh ResumeTarget should clear handoff memory, got %q", p)
	}

	// 2. ResumeModeCrossHarnessHandoff onto codex (unseeded harness): empty HarnessSessionID, never resume/continue,
	// and preserves handoffMemory so PrepareSwitch can read prior blocks on multi-hop handoffs.
	mem.set("multi-hop-prior", "claude")
	hoCS := &session.ChangeSet{ResumeTarget: &session.ResumeTarget{
		Mode:             session.ResumeModeCrossHarnessHandoff,
		Harness:          "codex",
		SourceHarness:    "claude",
		HarnessSessionID: base.HarnessSessionID,
	}}
	candHO, err := hoCS.Apply(base)
	if err != nil {
		t.Fatal(err)
	}
	specHO, err := prep(context.Background(), candHO, hoCS, 2)
	if err != nil {
		t.Fatalf("prepareGeneration handoff codex error: %v", err)
	}
	defer func() { _ = specHO.ApplyRes.Close() }()
	if slices.Contains(specHO.Args, "resume") || slices.Contains(specHO.Args, "--last") || slices.Contains(specHO.Args, base.HarnessSessionID) {
		t.Fatalf("handoff codex must not pass resume args or foreign session ID, got %v", specHO.Args)
	}
	if specHO.State.HarnessSessionID != "" {
		t.Fatalf("handoff codex expected empty HarnessSessionID, got %q", specHO.State.HarnessSessionID)
	}
	if p, src := mem.get(); p != "multi-hop-prior" || src != "claude" {
		t.Fatalf("cross-harness handoff must preserve handoffMemory across PrepareGeneration, got (%q, %q)", p, src)
	}
}

func TestMakePrepareSwitch_CrossHarnessHandoffUsesProfileSourceEnvAndPrevSpecEnv(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	ompDir := filepath.Join(home, ".omp-work")
	piDir := filepath.Join(home, ".pi-work")
	_ = os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o700)
	_ = os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: work\npreferences:\n  harness_switch: fresh\n"), 0o600)
	_ = os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: claude\nsandbox: false\nconfig_dirs:\n  omp: "+ompDir+"\n  pi: "+piDir+"\n"), 0o600)

	// Seed an OMP transcript under ~/.omp-work (distinct from ~/.pi-work).
	ompSessDir := filepath.Join(ompDir, "sessions", "--repo--")
	_ = os.MkdirAll(ompSessDir, 0o700)
	ompSID := "omp-past-42"
	ompLines := strings.Join([]string{
		`{"type":"session","id":"` + ompSID + `"}`,
		`{"type":"message","message":{"role":"user","content":"OMP_UNIQUE_TOKEN_ABC"}}`,
		`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"OMP_REPLY_XYZ"}]}}`,
	}, "\n") + "\n"
	_ = os.WriteFile(filepath.Join(ompSessDir, "2026-12-01_"+ompSID+".jsonl"), []byte(ompLines), 0o600)

	// Seed a PI transcript under a custom PI_CODING_AGENT_DIR to verify PrevSpec.Env is used when sourceHarness == prevHarness.
	customPiDir := t.TempDir()
	piSessDir := filepath.Join(customPiDir, "sessions", "--repo--")
	_ = os.MkdirAll(piSessDir, 0o700)
	piSID := "pi-active-77"
	piLines := strings.Join([]string{
		`{"type":"session","id":"` + piSID + `"}`,
		`{"type":"message","message":{"role":"user","content":"PI_PREV_ENV_TOKEN_123"}}`,
	}, "\n") + "\n"
	_ = os.WriteFile(filepath.Join(piSessDir, "2026-12-01_"+piSID+".jsonl"), []byte(piLines), 0o600)
	// Ensure ~/.pi-work exists and does NOT contain piSID.
	_ = os.MkdirAll(piDir, 0o700)

	binDir := t.TempDir()
	for _, name := range []string{"claude", "pi", "omp"} {
		_ = os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\nexit 0\n"), 0o700)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	l := &Launcher{ConfigDir: cfgDir, Interactive: false}
	rtDir := t.TempDir()
	sbDir := t.TempDir()
	mem := &handoffMemory{}
	prepareSwitch := l.makePrepareSwitch(proj, home, proj, rtDir, sbDir, false, "work", "", "pi", nil, nil, mem)

	claudeDesc, _ := harness.Lookup("claude")
	cand := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		CWD:           proj,
		ProjectRoot:   proj,
		Profile:       "work",
		Harness:       "claude",
		Agent:         "claude",
	}

	// 1. sourceHarness ("omp") != prevHarness ("pi"): must NOT short-circuit even with harness_switch: fresh,
	// and must resolve SourceEnv via ProfileTranscriptEnvForHarness(omp) so PI_CODING_AGENT_DIR points to ~/.omp-work.
	rebuilt1, notice1, err := prepareSwitch(context.Background(), sessionhost.SwitchRequest{
		PrevSpec: &sessionhost.GenerationSpec{
			State: session.State{Profile: "work", Harness: "pi"},
			Env:   []string{"PI_CODING_AGENT_DIR=" + customPiDir, "HOME=" + home},
		},
		NextSpec: &sessionhost.GenerationSpec{
			State:          cand,
			HarnessDesc:    claudeDesc,
			HasHarnessDesc: true,
		},
		Candidate: cand,
		ChangeSet: &session.ChangeSet{
			ResumeTarget: &session.ResumeTarget{
				Mode:             session.ResumeModeCrossHarnessHandoff,
				Harness:          "claude",
				SourceHarness:    "omp",
				HarnessSessionID: ompSID,
			},
		},
		GenNum:     2,
		VTFallback: "SHOULD_NOT_LEAK_FROM_ACTIVE_VT",
	})
	if err != nil {
		t.Fatalf("handoff from omp failed: %v", err)
	}
	if rebuilt1 == nil || !strings.Contains(notice1, "transferred conversation to claude") {
		t.Fatalf("expected rebuilt spec and transfer notice, got rebuilt=%v notice=%q", rebuilt1 != nil, notice1)
	}
	data1, err := os.ReadFile(rebuilt1.HandoffFile)
	if err != nil {
		t.Fatalf("reading handoff file: %v", err)
	}
	if !strings.Contains(string(data1), "OMP_UNIQUE_TOKEN_ABC") {
		t.Fatalf("handoff file missing OMP transcript turn: %s", string(data1))
	}
	if strings.Contains(string(data1), "SHOULD_NOT_LEAK_FROM_ACTIVE_VT") {
		t.Fatalf("past-session handoff must not include active VTFallback: %s", string(data1))
	}
	_ = rebuilt1.ApplyRes.Close()

	// 2. sourceHarness ("pi") == prevHarness ("pi"): must use req.PrevSpec.Env.
	rebuilt2, _, err := prepareSwitch(context.Background(), sessionhost.SwitchRequest{
		PrevSpec: &sessionhost.GenerationSpec{
			State: session.State{Profile: "work", Harness: "pi"},
			Env:   []string{"PI_CODING_AGENT_DIR=" + customPiDir, "HOME=" + home},
		},
		NextSpec: &sessionhost.GenerationSpec{
			State:          cand,
			HarnessDesc:    claudeDesc,
			HasHarnessDesc: true,
		},
		Candidate: cand,
		ChangeSet: &session.ChangeSet{
			ResumeTarget: &session.ResumeTarget{
				Mode:             session.ResumeModeCrossHarnessHandoff,
				Harness:          "claude",
				SourceHarness:    "pi",
				HarnessSessionID: piSID,
			},
		},
		GenNum: 3,
	})
	if err != nil {
		t.Fatalf("handoff from prev pi failed: %v", err)
	}
	if rebuilt2 == nil {
		t.Fatal("expected rebuilt spec for prev-harness handoff")
	}
	data2, err := os.ReadFile(rebuilt2.HandoffFile)
	if err != nil {
		t.Fatalf("reading handoff file 2: %v", err)
	}
	if !strings.Contains(string(data2), "PI_PREV_ENV_TOKEN_123") {
		t.Fatalf("handoff file missing PI turn from PrevSpec.Env: %s", string(data2))
	}
	_ = rebuilt2.ApplyRes.Close()

	// 3. ResumeModeNative and ResumeModeFresh MUST still short-circuit and clear handoff memory.
	mem.set("must-be-cleared", "pi")
	rebuiltNative, _, err := prepareSwitch(context.Background(), sessionhost.SwitchRequest{
		Candidate: cand,
		ChangeSet: &session.ChangeSet{ResumeTarget: &session.ResumeTarget{Mode: session.ResumeModeNative, Harness: "claude", HarnessSessionID: "abc"}},
	})
	if err != nil || rebuiltNative != nil {
		t.Fatalf("native ResumeTarget should short-circuit, got (%v, %v)", rebuiltNative, err)
	}
	if p, _ := mem.get(); p != "" {
		t.Fatalf("native ResumeTarget should clear handoff memory, got %q", p)
	}
}

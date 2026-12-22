package launcher

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/sessionhost"
)

func setupPrepareTestEnv(t *testing.T, agent string) (home, proj, cfgDir, rtDir, sbDir, stateDir string) {
	t.Helper()
	home = t.TempDir()
	proj = t.TempDir()
	stateDir = filepath.Join(t.TempDir(), "aide")
	cfgDir = filepath.Join(home, ".config", "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: "+agent+"\nsandbox: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	binDir := t.TempDir()
	for _, name := range []string{"agy", "claude", "opencode"} {
		p := filepath.Join(binDir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Dir(stateDir))

	rtDir = t.TempDir()
	sbDir = t.TempDir()
	return home, proj, cfgDir, rtDir, sbDir, stateDir
}

func spawnLivePeerMeta(t *testing.T, stateDir string, meta sessionctl.Meta) int {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep peer: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	pid := cmd.Process.Pid
	startTime, err := sessionctl.ProcessStartTime(pid)
	if err != nil {
		t.Fatalf("ProcessStartTime(%d): %v", pid, err)
	}
	meta.SchemaVersion = sessionctl.SchemaVersion
	meta.PID = pid
	meta.StartTime = startTime
	if meta.AideSessionID == "" {
		meta.AideSessionID = "22222222-2222-4222-8222-222222222222"
	}

	dir := filepath.Join(sessionctl.CtlDir(stateDir), strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sessionctl.MetaFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return pid
}

func TestAgyTrackedLogFile_Gen1AndGen2AndUserSupplied(t *testing.T) {
	home, proj, cfgDir, rtDir, sbDir, _ := setupPrepareTestEnv(t, "agy")

	t.Run("ManagedGen1ViaLaunchDoesNotPersistInUserArgs", func(t *testing.T) {
		var gotSpec *sessionhost.GenerationSpec
		l := &Launcher{
			Interactive:   true,
			ConfigDir:     cfgDir,
			skipLaunchHUD: true,
			SessionHostRunner: func(cfg sessionhost.Config) error {
				gotSpec = cfg.Initial
				if cfg.Initial != nil {
					_ = cfg.Initial.ApplyRes.Close()
				}
				return nil
			},
		}
		if err := l.Launch(proj, "agy", []string{"--model", "flash"}, false, false, nil, nil); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if gotSpec == nil {
			t.Fatal("expected non-nil GenerationSpec")
		}
		if !gotSpec.TrackedLogFileManaged || gotSpec.TrackedLogFile == "" {
			t.Fatalf("expected managed TrackedLogFile, got path=%q managed=%v", gotSpec.TrackedLogFile, gotSpec.TrackedLogFileManaged)
		}
		if !strings.HasSuffix(gotSpec.TrackedLogFile, "-g1.log") {
			t.Fatalf("TrackedLogFile = %q, want suffix -g1.log", gotSpec.TrackedLogFile)
		}
		if _, err := os.Stat(filepath.Dir(gotSpec.TrackedLogFile)); err != nil {
			t.Fatalf("expected log dir created: %v", err)
		}
		extracted, found := harness.ExtractLogFileArg(gotSpec.Args[1:])
		if !found || extracted != gotSpec.TrackedLogFile {
			t.Fatalf("ExtractLogFileArg(%v) = (%q, %v), want (%q, true)", gotSpec.Args[1:], extracted, found, gotSpec.TrackedLogFile)
		}
		if _, leaked := harness.ExtractLogFileArg(gotSpec.State.UserArgs); leaked {
			t.Fatalf("managed --log-file leaked into State.UserArgs: %v", gotSpec.State.UserArgs)
		}
		if !slices.Equal(gotSpec.State.UserArgs, []string{"--model", "flash"}) {
			t.Fatalf("State.UserArgs = %v, want [--model flash]", gotSpec.State.UserArgs)
		}
	})

	t.Run("ManagedGen2ViaPrepareGeneration", func(t *testing.T) {
		l := &Launcher{ConfigDir: cfgDir}
		prep := l.makePrepareGeneration(proj, home, proj, rtDir, sbDir, false, "default", "agy", "agy", nil, nil, nil)
		cand := session.State{
			AideSessionID:    "33333333-3333-4333-8333-333333333333",
			HarnessSessionID: "44444444-4444-4444-8444-444444444444",
			CWD:              proj,
			ProjectRoot:      proj,
			Profile:          "default",
			Agent:            "agy",
			Harness:          "agy",
			UserArgs:         []string{"--model", "flash"},
		}
		spec, err := prep(context.Background(), cand, nil, 2)
		if err != nil {
			t.Fatalf("prepareGeneration gen 2: %v", err)
		}
		defer func() { _ = spec.ApplyRes.Close() }()

		if !spec.TrackedLogFileManaged || !strings.HasSuffix(spec.TrackedLogFile, "-g2.log") {
			t.Fatalf("gen 2 TrackedLogFile = %q (managed=%v), want managed -g2.log", spec.TrackedLogFile, spec.TrackedLogFileManaged)
		}
		if _, err := os.Stat(filepath.Dir(spec.TrackedLogFile)); err != nil {
			t.Fatalf("expected gen 2 log dir created: %v", err)
		}
		extracted, found := harness.ExtractLogFileArg(spec.Args[1:])
		if !found || extracted != spec.TrackedLogFile {
			t.Fatalf("gen 2 ExtractLogFileArg(%v) = (%q, %v), want (%q, true)", spec.Args[1:], extracted, found, spec.TrackedLogFile)
		}
		if _, leaked := harness.ExtractLogFileArg(spec.State.UserArgs); leaked {
			t.Fatalf("gen 2 managed --log-file leaked into State.UserArgs: %v", spec.State.UserArgs)
		}
	})

	t.Run("UserSuppliedLogFilePreservedNotManaged", func(t *testing.T) {
		customLog := filepath.Join(t.TempDir(), "custom-agy.log")
		var gotSpec *sessionhost.GenerationSpec
		l := &Launcher{
			Interactive:   true,
			ConfigDir:     cfgDir,
			skipLaunchHUD: true,
			SessionHostRunner: func(cfg sessionhost.Config) error {
				gotSpec = cfg.Initial
				if cfg.Initial != nil {
					_ = cfg.Initial.ApplyRes.Close()
				}
				return nil
			},
		}
		if err := l.Launch(proj, "agy", []string{"--log-file", customLog}, false, false, nil, nil); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if gotSpec.TrackedLogFileManaged {
			t.Fatalf("expected TrackedLogFileManaged == false for user-supplied --log-file")
		}
		if gotSpec.TrackedLogFile != customLog {
			t.Fatalf("TrackedLogFile = %q, want %q", gotSpec.TrackedLogFile, customLog)
		}
		if extracted, found := harness.ExtractLogFileArg(gotSpec.Args[1:]); !found || extracted != customLog {
			t.Fatalf("user --log-file not preserved in args: %v", gotSpec.Args[1:])
		}
		if got, ok := harness.ExtractLogFileArg(gotSpec.State.UserArgs); !ok || got != customLog {
			t.Fatalf("user --log-file missing from State.UserArgs: %v", gotSpec.State.UserArgs)
		}

		// Also verify prepareGeneration preserves user-supplied --log-file with managed=false.
		cand2 := gotSpec.State.Clone()
		cand2.HarnessSessionID = "44444444-4444-4444-8444-444444444444"
		prep := l.makePrepareGeneration(proj, home, proj, rtDir, sbDir, false, "default", "agy", "agy", nil, nil, nil)
		spec2, err := prep(context.Background(), cand2, nil, 2)
		if err != nil {
			t.Fatalf("prepareGeneration with user log-file: %v", err)
		}
		defer func() { _ = spec2.ApplyRes.Close() }()
		if spec2.TrackedLogFileManaged || spec2.TrackedLogFile != customLog {
			t.Fatalf("gen 2 user log-file = (%q, managed=%v), want (%q, false)", spec2.TrackedLogFile, spec2.TrackedLogFileManaged, customLog)
		}
	})

	t.Run("PrepareSwitchPassesReqGenNumForAgy", func(t *testing.T) {
		l := &Launcher{ConfigDir: cfgDir}
		agyDesc, _ := harness.Lookup("agy")
		mem := &handoffMemory{}
		prepSwitch := l.makePrepareSwitch(proj, home, proj, rtDir, sbDir, false, "default", "", "claude", nil, nil, mem)
		cand := session.State{
			AideSessionID: "55555555-5555-4555-8555-555555555555",
			CWD:           proj,
			ProjectRoot:   proj,
			Profile:       "default",
			Harness:       "agy",
			Agent:         "agy",
		}
		rebuilt, _, err := prepSwitch(context.Background(), sessionhost.SwitchRequest{
			PrevSpec: &sessionhost.GenerationSpec{State: session.State{Harness: "claude"}},
			NextSpec: &sessionhost.GenerationSpec{
				State:          cand,
				HarnessDesc:    agyDesc,
				HasHarnessDesc: true,
			},
			Candidate:  cand,
			ChangeSet:  &session.ChangeSet{Harness: "agy", TransferMode: config.HarnessSwitchTransfer},
			GenNum:     3,
			VTFallback: "handoff content",
		})
		if err != nil {
			t.Fatalf("PrepareSwitch: %v", err)
		}
		if rebuilt == nil {
			t.Fatal("expected rebuilt GenerationSpec")
		}
		defer func() { _ = rebuilt.ApplyRes.Close() }()
		if !rebuilt.TrackedLogFileManaged || !strings.HasSuffix(rebuilt.TrackedLogFile, "-g3.log") {
			t.Fatalf("switch TrackedLogFile = %q (managed=%v), want managed -g3.log", rebuilt.TrackedLogFile, rebuilt.TrackedLogFileManaged)
		}
	})
}

func TestPrepareGeneration_NonDirDiscoverySiblingGuard(t *testing.T) {
	for _, harnessName := range []string{"opencode", "claude"} {
		t.Run(harnessName, func(t *testing.T) {
			desc, ok := harness.Lookup(harnessName)
			if !ok {
				t.Fatalf("harness %q not found", harnessName)
			}
			if desc.Resume.HasDirDiscovery() {
				t.Fatalf("expected %q to have HasDirDiscovery() == false", harnessName)
			}
			wantContinue := desc.Resume.ContinueArgs()
			if len(wantContinue) == 0 {
				t.Fatalf("expected %q to define ContinueArgs()", harnessName)
			}

			home, proj, cfgDir, rtDir, sbDir, stateDir := setupPrepareTestEnv(t, harnessName)
			l := &Launcher{ConfigDir: cfgDir}
			prep := l.makePrepareGeneration(proj, home, proj, rtDir, sbDir, false, "default", harnessName, harnessName, nil, nil, nil)
			cand := session.State{
				AideSessionID: "66666666-6666-4666-8666-666666666666",
				CWD:           proj,
				ProjectRoot:   proj,
				Profile:       "default",
				Agent:         harnessName,
				Harness:       harnessName,
			}

			// No sibling: falls back to ContinueArgs().
			spec, err := prep(context.Background(), cand, nil, 2)
			if err != nil {
				t.Fatalf("expected restart without sibling to succeed: %v", err)
			}
			for _, arg := range wantContinue {
				if !slices.Contains(spec.Args[1:], arg) {
					_ = spec.ApplyRes.Close()
					t.Fatalf("expected ContinueArgs %v in %v", wantContinue, spec.Args[1:])
				}
			}
			_ = spec.ApplyRes.Close()

			// Sibling for a DIFFERENT harness in same dir: allowed.
			otherHarness := "claude"
			if harnessName == "claude" {
				otherHarness = "opencode"
			}
			spawnLivePeerMeta(t, stateDir, sessionctl.Meta{
				AideSessionID: "77777777-7777-4777-8777-777777777777",
				CWD:           proj,
				ProjectRoot:   proj,
				Harness:       otherHarness,
			})
			specOtherHarness, err := prep(context.Background(), cand, nil, 3)
			if err != nil {
				t.Fatalf("different-harness sibling should not block restart: %v", err)
			}
			_ = specOtherHarness.ApplyRes.Close()

			// Sibling for SAME harness in a DIFFERENT dir: allowed.
			otherDir := t.TempDir()
			spawnLivePeerMeta(t, stateDir, sessionctl.Meta{
				AideSessionID: "88888888-8888-4888-8888-888888888888",
				CWD:           otherDir,
				ProjectRoot:   otherDir,
				Harness:       harnessName,
			})
			specOtherDir, err := prep(context.Background(), cand, nil, 4)
			if err != nil {
				t.Fatalf("different-directory sibling should not block restart: %v", err)
			}
			_ = specOtherDir.ApplyRes.Close()

			// Sibling for SAME harness in SAME dir: fails closed!
			spawnLivePeerMeta(t, stateDir, sessionctl.Meta{
				AideSessionID: "99999999-9999-4999-8999-999999999999",
				CWD:           proj,
				ProjectRoot:   proj,
				Harness:       harnessName,
			})
			_, err = prep(context.Background(), cand, nil, 5)
			if err == nil {
				t.Fatalf("expected restart to fail closed when live sibling %s exists in same directory", harnessName)
			}
			if !strings.Contains(err.Error(), "while another "+harnessName+" session is active in this directory") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestHasLiveSiblingSession(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "aide")
	proj := t.TempDir()
	otherProj := t.TempDir()

	if hasLiveSiblingSession("", os.Getpid(), "self", "opencode", proj, proj) {
		t.Fatal("empty stateDir must return false")
	}
	if hasLiveSiblingSession(stateDir, os.Getpid(), "self", "opencode", proj, proj) {
		t.Fatal("missing ctl dir must return false")
	}

	peerPID := spawnLivePeerMeta(t, stateDir, sessionctl.Meta{
		AideSessionID: "aaaa1111-1111-4111-8111-111111111111",
		CWD:           filepath.Join(proj, "sub"),
		ProjectRoot:   proj,
		Harness:       "opencode",
	})

	// Self PID skipped.
	if hasLiveSiblingSession(stateDir, peerPID, "other", "opencode", proj, proj) {
		t.Fatal("matching selfPID must be skipped")
	}
	// Self session ID skipped.
	if hasLiveSiblingSession(stateDir, os.Getpid(), "aaaa1111-1111-4111-8111-111111111111", "opencode", proj, proj) {
		t.Fatal("matching selfSessionID must be skipped")
	}
	// ProjectRoot match across different cwd inside same repo.
	if !hasLiveSiblingSession(stateDir, os.Getpid(), "other", "opencode", filepath.Join(proj, "other-sub"), proj) {
		t.Fatal("expected match via shared projectRoot")
	}
	// Different project and cwd.
	if hasLiveSiblingSession(stateDir, os.Getpid(), "other", "opencode", otherProj, otherProj) {
		t.Fatal("unrelated directory must not match")
	}
	// Different harness.
	if hasLiveSiblingSession(stateDir, os.Getpid(), "other", "claude", proj, proj) {
		t.Fatal("different harness must not match")
	}
	// Empty target paths must not match empty peer paths.
	spawnLivePeerMeta(t, stateDir, sessionctl.Meta{
		AideSessionID: "bbbb2222-2222-4222-8222-222222222222",
		CWD:           "",
		ProjectRoot:   "",
		Harness:       "claude",
	})
	if hasLiveSiblingSession(stateDir, os.Getpid(), "other", "claude", "", "") {
		t.Fatal("empty paths must be ignored")
	}
}

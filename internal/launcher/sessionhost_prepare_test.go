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
	"time"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/sandbox"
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
	t.Run("ManagedGen1ViaLaunchDoesNotPersistInUserArgs", func(t *testing.T) {
		_, proj, cfgDir, _, _, _ := setupPrepareTestEnv(t, "agy")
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
		home, proj, cfgDir, rtDir, sbDir, _ := setupPrepareTestEnv(t, "agy")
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
		home, proj, cfgDir, rtDir, sbDir, _ := setupPrepareTestEnv(t, "agy")
		customLog := filepath.Join(fsutil.ResolveNearest(t.TempDir()), "custom-agy.log")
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
		home, proj, cfgDir, rtDir, sbDir, _ := setupPrepareTestEnv(t, "agy")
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

	if hasLiveSiblingSession("", os.Getpid(), "opencode", proj, proj, "") {
		t.Fatal("empty stateDir must return false")
	}
	if hasLiveSiblingSession(stateDir, os.Getpid(), "opencode", proj, proj, "") {
		t.Fatal("missing ctl dir must return false")
	}

	peerPID := spawnLivePeerMeta(t, stateDir, sessionctl.Meta{
		AideSessionID: "aaaa1111-1111-4111-8111-111111111111",
		CWD:           filepath.Join(proj, "sub"),
		ProjectRoot:   proj,
		Harness:       "opencode",
	})

	// Self PID skipped.
	if hasLiveSiblingSession(stateDir, peerPID, "opencode", proj, proj, "") {
		t.Fatal("matching selfPID must be skipped")
	}
	// Different PID sharing AideSessionID must NOT be skipped (blocks concurrent aide --resume <active-id>).
	if !hasLiveSiblingSession(stateDir, os.Getpid(), "opencode", proj, proj, "") {
		t.Fatal("different PID sharing AideSessionID must still be detected as live sibling")
	}
	// ProjectRoot match across different cwd inside same repo.
	if !hasLiveSiblingSession(stateDir, os.Getpid(), "opencode", filepath.Join(proj, "other-sub"), proj, "") {
		t.Fatal("expected match via shared projectRoot")
	}
	// Different project and cwd.
	if hasLiveSiblingSession(stateDir, os.Getpid(), "opencode", otherProj, otherProj, "") {
		t.Fatal("unrelated directory must not match")
	}
	// Different harness.
	if hasLiveSiblingSession(stateDir, os.Getpid(), "claude", proj, proj, "") {
		t.Fatal("different harness must not match")
	}
	// Empty target paths must not match empty peer paths.
	spawnLivePeerMeta(t, stateDir, sessionctl.Meta{
		AideSessionID: "bbbb2222-2222-4222-8222-222222222222",
		CWD:           "",
		ProjectRoot:   "",
		Harness:       "claude",
	})
	if hasLiveSiblingSession(stateDir, os.Getpid(), "claude", "", "", "") {
		t.Fatal("empty paths must be ignored")
	}
	// Discover error (relative stateDir) must fail closed (return true).
	if !hasLiveSiblingSession("relative/state", os.Getpid(), "opencode", proj, proj, "") {
		t.Fatal("relative stateDir causing Discover error must fail closed (return true)")
	}
}

func TestHasLiveSiblingSession_StoreIsolation(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "aide")
	proj := t.TempDir()
	dbWork := filepath.Join(t.TempDir(), "work", "opencode.db")
	dbPersonal := filepath.Join(t.TempDir(), "personal", "opencode.db")
	if err := os.MkdirAll(filepath.Dir(dbWork), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPersonal), 0o700); err != nil {
		t.Fatal(err)
	}

	symlinkWorkDir := filepath.Join(t.TempDir(), "work-link")
	if err := os.Symlink(filepath.Dir(dbWork), symlinkWorkDir); err != nil {
		t.Fatal(err)
	}
	dbWorkSymlink := filepath.Join(symlinkWorkDir, "opencode.db")

	spawnLivePeerMeta(t, stateDir, sessionctl.Meta{
		AideSessionID:     "cccc3333-3333-4333-8333-333333333333",
		CWD:               proj,
		ProjectRoot:       proj,
		Profile:           "work",
		Harness:           "opencode",
		ConversationStore: dbWork,
	})

	// Distinct OPENCODE_DB stores do not block each other.
	if hasLiveSiblingSession(stateDir, os.Getpid(), "opencode", proj, proj, dbPersonal) {
		t.Fatal("distinct opencode DB stores must not block resume")
	}
	// Same OPENCODE_DB store blocks even for a differently named profile.
	if !hasLiveSiblingSession(stateDir, os.Getpid(), "opencode", proj, proj, dbWork) {
		t.Fatal("shared opencode DB store must block resume")
	}
	// Symlink resolving to the same OPENCODE_DB store blocks.
	if !hasLiveSiblingSession(stateDir, os.Getpid(), "opencode", proj, proj, dbWorkSymlink) {
		t.Fatal("symlinked alias to same opencode DB store must block resume")
	}
	// Unknown caller store fails closed.
	if !hasLiveSiblingSession(stateDir, os.Getpid(), "opencode", proj, proj, "") {
		t.Fatal("empty target store must fail closed")
	}

	// Peer with missing ConversationStore (e.g. older aide meta.json) fails closed.
	claudeStateDir := filepath.Join(t.TempDir(), "aide-claude")
	claudeWork := filepath.Join(t.TempDir(), "claude-work")
	claudePersonal := filepath.Join(t.TempDir(), "claude-personal")
	spawnLivePeerMeta(t, claudeStateDir, sessionctl.Meta{
		AideSessionID:     "dddd4444-4444-4444-8444-444444444444",
		CWD:               proj,
		ProjectRoot:       proj,
		Profile:           "work",
		Harness:           "claude",
		ConversationStore: claudeWork,
	})
	if hasLiveSiblingSession(claudeStateDir, os.Getpid(), "claude", proj, proj, claudePersonal) {
		t.Fatal("distinct CLAUDE_CONFIG_DIR stores must not block resume")
	}
	if !hasLiveSiblingSession(claudeStateDir, os.Getpid(), "claude", proj, proj, claudeWork) {
		t.Fatal("shared CLAUDE_CONFIG_DIR store must block resume")
	}
	spawnLivePeerMeta(t, claudeStateDir, sessionctl.Meta{
		AideSessionID: "eeee5555-5555-4555-8555-555555555555",
		CWD:           proj,
		ProjectRoot:   proj,
		Profile:       "legacy",
		Harness:       "claude",
	})
	if !hasLiveSiblingSession(claudeStateDir, os.Getpid(), "claude", proj, proj, claudePersonal) {
		t.Fatal("peer missing ConversationStore must fail closed")
	}
}

func TestResolveConversationStore(t *testing.T) {
	home := fsutil.ResolveOrSelf(t.TempDir())
	defaultOCDB := fsutil.ResolveNearest(filepath.Join(home, ".local", "share", "opencode", "opencode.db"))
	workOCDB := fsutil.ResolveNearest(filepath.Join(home, ".opencode-work", "opencode.db"))
	inheritedOCDB := fsutil.ResolveNearest(filepath.Join(home, "shared-inherited", "opencode.db"))

	// OpenCode resolves strictly from assembled childEnv + unwrapped harnessArgs.
	if got := resolveConversationStore("opencode", home, []string{"OPENCODE_DB=" + workOCDB}, []string{"--standalone"}); got != workOCDB {
		t.Errorf("opencode isolated = %q, want %q", got, workOCDB)
	}
	if got := resolveConversationStore("opencode", home, []string{"OPENCODE_DB=" + inheritedOCDB}, []string{"--standalone"}); got != inheritedOCDB {
		t.Errorf("opencode inherited OPENCODE_DB = %q, want %q", got, inheritedOCDB)
	}
	if got := resolveConversationStore("opencode", home, []string{"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share")}, []string{"--standalone"}); got != defaultOCDB {
		t.Errorf("opencode default XDG = %q, want %q", got, defaultOCDB)
	}
	customXDG := filepath.Join(home, "custom-xdg")
	wantCustomXDG := fsutil.ResolveNearest(filepath.Join(customXDG, "opencode", "opencode.db"))
	if got := resolveConversationStore("opencode", home, []string{"XDG_DATA_HOME=" + customXDG}, []string{"--standalone"}); got != wantCustomXDG {
		t.Errorf("opencode custom XDG_DATA_HOME = %q, want %q", got, wantCustomXDG)
	}
	if got := resolveConversationStore("opencode", home, []string{"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share")}, []string{"--server", "http://127.0.0.1:4096"}); got != "" {
		t.Errorf("opencode --server = %q, want empty (fail closed)", got)
	}
	if got := resolveConversationStore("opencode", home, []string{"OPENCODE_DB=relative.db"}, []string{"--standalone"}); got != "" {
		t.Errorf("opencode relative OPENCODE_DB = %q, want empty (fail closed)", got)
	}

	// Claude uses CLAUDE_CONFIG_DIR from childEnv, falling back to ~/.claude when unset/stripped.
	claudeWork := fsutil.ResolveNearest(filepath.Join(home, ".claude-work"))
	if got := resolveConversationStore("claude", home, []string{"CLAUDE_CONFIG_DIR=" + claudeWork}, nil); got != claudeWork {
		t.Errorf("claude isolated = %q, want %q", got, claudeWork)
	}
	wantClaudeDefault := fsutil.ResolveNearest(filepath.Join(home, ".claude"))
	if got := resolveConversationStore("claude", home, nil, nil); got != wantClaudeDefault {
		t.Errorf("claude unset/stripped = %q, want %q", got, wantClaudeDefault)
	}

	// OMP honors PI_CODING_AGENT_SESSION_DIR override.
	ompSessDir := fsutil.ResolveNearest(filepath.Join(home, "omp-sessions"))
	if got := resolveConversationStore("omp", home, []string{"PI_CODING_AGENT_SESSION_DIR=" + ompSessDir}, nil); got != ompSessDir {
		t.Errorf("omp session dir override = %q, want %q", got, ompSessDir)
	}

	// Aider has no global store dir and fails closed.
	if got := resolveConversationStore("aider", home, nil, nil); got != "" {
		t.Errorf("aider store = %q, want empty (fail closed)", got)
	}
}

func TestPrepareGeneration_BlocksSharedInheritedOpenCodeDB(t *testing.T) {
	home, proj, cfgDir, rtDir, sbDir, stateDir := setupPrepareTestEnv(t, "opencode")
	t.Setenv("XDG_STATE_HOME", filepath.Dir(stateDir))
	sharedDB := fsutil.ResolveNearest(filepath.Join(home, "shared-opencode", "opencode.db"))
	if err := os.MkdirAll(filepath.Dir(sharedDB), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENCODE_DB", sharedDB)

	// Allow OPENCODE_DB through envscrub so default-profile launch inherits it.
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: opencode\nsandbox:\n  profile: none\n  env_allow:\n    - OPENCODE_DB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	defaultDB := fsutil.ResolveNearest(filepath.Join(home, ".local", "share", "opencode", "opencode.db"))
	// Peer on the default XDG DB must NOT block when childEnv inherits a different OPENCODE_DB.
	defaultStateDir := filepath.Join(t.TempDir(), "aide-default")
	t.Setenv("XDG_STATE_HOME", filepath.Dir(defaultStateDir))
	spawnLivePeerMeta(t, defaultStateDir, sessionctl.Meta{
		AideSessionID:     "eeee6666-6666-4666-8666-666666666666",
		CWD:               proj,
		ProjectRoot:       proj,
		Profile:           "default",
		Harness:           "opencode",
		ConversationStore: defaultDB,
	})
	l := &Launcher{ConfigDir: cfgDir}
	prep := l.makePrepareGeneration(proj, home, proj, rtDir, sbDir, false, "default", "opencode", "opencode", nil, nil, nil)
	cand := session.State{
		AideSessionID: "12345678-1234-4234-8234-123456789012",
		CWD:           proj,
		ProjectRoot:   proj,
		Profile:       "default",
		Agent:         "opencode",
		Harness:       "opencode",
	}
	spec, err := prep(context.Background(), cand, nil, 2)
	if err != nil {
		t.Fatalf("expected inherited OPENCODE_DB=%s to isolate from default DB peer %s: %v", sharedDB, defaultDB, err)
	}
	if spec.ConversationStore != sharedDB {
		_ = spec.ApplyRes.Close()
		t.Fatalf("spec.ConversationStore = %q, want inherited %q", spec.ConversationStore, sharedDB)
	}
	_ = spec.ApplyRes.Close()

	// Peer on the SAME inherited OPENCODE_DB must block.
	t.Setenv("XDG_STATE_HOME", filepath.Dir(stateDir))
	spawnLivePeerMeta(t, stateDir, sessionctl.Meta{
		AideSessionID:     "ffff6666-6666-4666-8666-666666666666",
		CWD:               proj,
		ProjectRoot:       proj,
		Profile:           "default",
		Harness:           "opencode",
		ConversationStore: sharedDB,
	})
	_, err = prep(context.Background(), cand, nil, 3)
	if err == nil {
		t.Fatal("expected restart to fail closed when default-profile launch inherits the same OPENCODE_DB as a live peer")
	}
	if !strings.Contains(err.Error(), "while another opencode session is active in this directory") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPrepareAgyLogFile_PolicyAndSymlinkAndDryRunGuards(t *testing.T) {
	t.Run("DeniedOrNeverAllowSkipsInjectionAndCreatesNoDir", func(t *testing.T) {
		home := t.TempDir()
		proj := t.TempDir()
		rtDir := t.TempDir()
		logDir := filepath.Join(home, ".gemini", "antigravity-cli", "log")
		pol := &sandbox.Policy{ExtraDenied: []string{logDir}}

		args, logPath, managed, disabled := prepareAgyLogFile(home, proj, proj, rtDir, "11111111-1111-4111-8111-111111111111", 1, []string{"--model", "flash"}, nil, nil, pol, false)
		if managed || !disabled || logPath != "" || !slices.Equal(args, []string{"--model", "flash"}) {
			t.Fatalf("expected denied logDir to disable tracking, got args=%v logPath=%q managed=%v disabled=%v", args, logPath, managed, disabled)
		}
		if _, err := os.Stat(logDir); !os.IsNotExist(err) {
			t.Fatalf("expected logDir not created when denied, stat err=%v", err)
		}

		// User-supplied --log-file targeting denied path keeps args unchanged and disables fallback tracking.
		deniedFile := filepath.Join(logDir, "user.log")
		userArgs := []string{"--log-file", deniedFile}
		args, logPath, managed, disabled = prepareAgyLogFile(home, proj, proj, rtDir, "11111111-1111-4111-8111-111111111111", 1, userArgs, nil, nil, pol, false)
		if managed || !disabled || logPath != "" || !slices.Equal(args, userArgs) {
			t.Fatalf("expected denied user log-file withheld and disabled, got args=%v logPath=%q managed=%v disabled=%v", args, logPath, managed, disabled)
		}

		// Control-plane user-supplied --log-file (~/.config/aide/config.yaml) withheld and disabled.
		cpFile := filepath.Join(home, ".config", "aide", "config.yaml")
		cpArgs := []string{"--log-file", cpFile}
		args, logPath, managed, disabled = prepareAgyLogFile(home, proj, proj, rtDir, "11111111-1111-4111-8111-111111111111", 1, cpArgs, nil, nil, nil, false)
		if managed || !disabled || logPath != "" || !slices.Equal(args, cpArgs) {
			t.Fatalf("expected control-plane user log-file withheld and disabled, got args=%v logPath=%q managed=%v disabled=%v", args, logPath, managed, disabled)
		}

		// /** glob in neverAllow blocks managed injection even with policy == nil (sbDisabled).
		neverAllow := []string{"~/.gemini/antigravity-cli/**"}
		args, logPath, managed, disabled = prepareAgyLogFile(home, proj, proj, rtDir, "11111111-1111-4111-8111-111111111111", 1, nil, neverAllow, nil, nil, false)
		if managed || !disabled || logPath != "" || len(args) != 0 {
			t.Fatalf("expected neverAllow /** with policy=nil to disable tracking, got args=%v logPath=%q managed=%v disabled=%v", args, logPath, managed, disabled)
		}
		if _, err := os.Stat(logDir); !os.IsNotExist(err) {
			t.Fatalf("expected logDir not created when blocked by neverAllow, stat err=%v", err)
		}

		// Pre-filtered nonexistent literal sandboxCfg.Denied blocks managed injection even with policy == nil.
		sbCfg := &config.SandboxPolicy{Denied: []string{logDir}}
		args, logPath, managed, disabled = prepareAgyLogFile(home, proj, proj, rtDir, "11111111-1111-4111-8111-111111111111", 1, nil, nil, sbCfg, nil, false)
		if managed || !disabled || logPath != "" || len(args) != 0 {
			t.Fatalf("expected sandboxCfg.Denied to disable tracking with policy=nil, got args=%v logPath=%q managed=%v disabled=%v", args, logPath, managed, disabled)
		}
		if _, err := os.Stat(logDir); !os.IsNotExist(err) {
			t.Fatalf("expected logDir not created when blocked by sandboxCfg.Denied, stat err=%v", err)
		}

		// Unmanaged --log-file under symlinked parent pointing to allowed dir canonicalizes TrackedLogFile.
		realAllowed := fsutil.ResolveNearest(t.TempDir())
		symAllowed := filepath.Join(t.TempDir(), "allowed-link")
		if err := os.Symlink(realAllowed, symAllowed); err != nil {
			t.Fatal(err)
		}
		symAllowedLog := filepath.Join(symAllowed, "user.log")
		wantResolved := filepath.Join(realAllowed, "user.log")
		args, logPath, managed, disabled = prepareAgyLogFile(home, proj, proj, rtDir, "11111111-1111-4111-8111-111111111111", 1, []string{"--log-file", symAllowedLog}, nil, nil, nil, false)
		if managed || disabled || logPath != wantResolved || !slices.Equal(args, []string{"--log-file", symAllowedLog}) {
			t.Fatalf("expected allowed symlink parent to canonicalize to %q, got args=%v logPath=%q managed=%v disabled=%v", wantResolved, args, logPath, managed, disabled)
		}

		// Unmanaged --log-file under symlinked parent pointing into neverAllow / control plane is blocked.
		cpDir := filepath.Join(home, ".config", "aide")
		if err := os.MkdirAll(cpDir, 0o700); err != nil {
			t.Fatal(err)
		}
		symCP := filepath.Join(t.TempDir(), "cp-link")
		if err := os.Symlink(cpDir, symCP); err != nil {
			t.Fatal(err)
		}
		symCPLog := filepath.Join(symCP, "config.yaml")
		args, logPath, managed, disabled = prepareAgyLogFile(home, proj, proj, rtDir, "11111111-1111-4111-8111-111111111111", 1, []string{"--log-file", symCPLog}, nil, nil, nil, false)
		if managed || !disabled || logPath != "" || !slices.Equal(args, []string{"--log-file", symCPLog}) {
			t.Fatalf("expected symlink parent into control plane to be disabled, got args=%v logPath=%q managed=%v disabled=%v", args, logPath, managed, disabled)
		}
		if err := os.MkdirAll(logDir, 0o700); err != nil {
			t.Fatal(err)
		}
		symDeniedDir := filepath.Join(t.TempDir(), "denied-link")
		if err := os.Symlink(logDir, symDeniedDir); err != nil {
			t.Fatal(err)
		}
		symDeniedLog := filepath.Join(symDeniedDir, "evil.log")
		args, logPath, managed, disabled = prepareAgyLogFile(home, proj, proj, rtDir, "11111111-1111-4111-8111-111111111111", 1, []string{"--log-file", symDeniedLog}, neverAllow, nil, nil, false)
		if managed || !disabled || logPath != "" || !slices.Equal(args, []string{"--log-file", symDeniedLog}) {
			t.Fatalf("expected symlink parent into neverAllow to be disabled, got args=%v logPath=%q managed=%v disabled=%v", args, logPath, managed, disabled)
		}
	})

	t.Run("SymlinkedGeminiSubdirFailsClosedWithoutOutsideMkdir", func(t *testing.T) {
		home := t.TempDir()
		outside := t.TempDir()
		proj := t.TempDir()
		rtDir := t.TempDir()
		geminiDir := filepath.Join(home, ".gemini")
		if err := os.MkdirAll(geminiDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(geminiDir, "antigravity-cli")); err != nil {
			t.Fatal(err)
		}

		args, logPath, managed, disabled := prepareAgyLogFile(home, proj, proj, rtDir, "22222222-2222-4222-8222-222222222222", 1, nil, nil, nil, nil, false)
		if managed || !disabled || logPath != "" || len(args) != 0 {
			t.Fatalf("expected symlinked antigravity-cli to disable tracking, got args=%v logPath=%q managed=%v disabled=%v", args, logPath, managed, disabled)
		}
		if _, err := os.Stat(filepath.Join(outside, "log")); !os.IsNotExist(err) {
			t.Fatalf("expected no log dir created outside home, stat err=%v", err)
		}
	})

	t.Run("DryRunDoesNotCreateLogDir", func(t *testing.T) {
		home := t.TempDir()
		proj := t.TempDir()
		rtDir := t.TempDir()
		logDir := filepath.Join(home, ".gemini", "antigravity-cli", "log")

		args, logPath, managed, disabled := prepareAgyLogFile(home, proj, proj, rtDir, "33333333-3333-4333-8333-333333333333", 2, nil, nil, nil, nil, true)
		if !managed || disabled || logPath == "" || !slices.Contains(args, "--log-file") {
			t.Fatalf("expected dry-run to still compute managed log file when safe, got args=%v logPath=%q managed=%v disabled=%v", args, logPath, managed, disabled)
		}
		if _, err := os.Stat(logDir); !os.IsNotExist(err) {
			t.Fatalf("dry-run must not create logDir, stat err=%v", err)
		}
	})

	t.Run("ProfileEnvStripsInternalTrackingKeys", func(t *testing.T) {
		home, proj, cfgDir, rtDir, sbDir, _ := setupPrepareTestEnv(t, "agy")
		profPath := filepath.Join(cfgDir, "profiles", "default.yaml")
		profYAML := "agent: agy\nsandbox: false\nenv:\n  AIDE_AGY_LOG_FILE: /tmp/spoof.log\n  AIDE_CHILD_PID: \"99999\"\n  SAFE_KEY: ok\n"
		if err := os.WriteFile(profPath, []byte(profYAML), 0o600); err != nil {
			t.Fatal(err)
		}
		l := &Launcher{ConfigDir: cfgDir}
		prep := l.makePrepareGeneration(proj, home, proj, rtDir, sbDir, false, "default", "agy", "agy", nil, nil, nil)
		spec, err := prep(context.Background(), session.State{
			AideSessionID:    "44444444-4444-4444-8444-444444444444",
			HarnessSessionID: "55555555-5555-4555-8555-555555555555",
			CWD:              proj,
			ProjectRoot:      proj,
			Profile:          "default",
			Agent:            "agy",
			Harness:          "agy",
		}, nil, 2)
		if err != nil {
			t.Fatalf("prepareGeneration: %v", err)
		}
		defer func() { _ = spec.ApplyRes.Close() }()
		for _, kv := range spec.Env {
			k, _, _ := strings.Cut(kv, "=")
			if envscrub.IsInternalTrackingName(k) {
				t.Fatalf("internal tracking key %q leaked into child spec.Env", k)
			}
		}

		// Also verify assembleLaunchEnv directly strips internal tracking keys even from ResolvedEnv.
		res, err := assembleLaunchEnv(launchEnvSpec{
			Context: config.Context{Env: map[string]string{"AIDE_AGY_LOG_FILE": "/tmp/spoof.log", "AIDE_CHILD_PID": "99999"}},
			ResolvedEnv: map[string]string{
				"AIDE_AGY_LOG_FILE": "/tmp/spoof.log",
				"AIDE_CHILD_PID":    "99999",
				"KEEP_ME":           "1",
			},
			HomeDir: home,
		})
		if err != nil {
			t.Fatalf("assembleLaunchEnv: %v", err)
		}
		for _, kv := range res.Env {
			k, _, _ := strings.Cut(kv, "=")
			if envscrub.IsInternalTrackingName(k) {
				t.Fatalf("internal tracking key %q leaked out of assembleLaunchEnv", k)
			}
		}
		for _, k := range res.ExplicitKeys {
			if envscrub.IsInternalTrackingName(k) {
				t.Fatalf("internal tracking key %q leaked into ExplicitKeys", k)
			}
		}
	})
}

func TestApplySessionResumeArgs_NonDirDiscoverySiblingGuard(t *testing.T) {
	home, proj, cfgDir, _, _, stateDir := setupPrepareTestEnv(t, "opencode")
	store := session.NewStore(session.DefaultSessionsDir(home))
	st, err := session.NewState(time.Now())
	if err != nil {
		t.Fatalf("session.NewState: %v", err)
	}
	savedID := st.AideSessionID
	st.CWD = proj
	st.ProjectRoot = proj
	st.Profile = "default"
	st.Agent = "opencode"
	st.Harness = "opencode"
	if err := store.Save(st); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	spawnLivePeerMeta(t, stateDir, sessionctl.Meta{
		AideSessionID: "fedcba98-7654-4321-8765-432109876543",
		CWD:           proj,
		ProjectRoot:   proj,
		Harness:       "opencode",
	})

	l := &Launcher{
		Interactive:   true,
		ConfigDir:     cfgDir,
		Resume:        savedID,
		ResumeSet:     true,
		SessionStore:  store,
		skipLaunchHUD: true,
		SessionHostRunner: func(cfg sessionhost.Config) error {
			if cfg.Initial != nil {
				_ = cfg.Initial.ApplyRes.Close()
			}
			t.Fatal("SessionHostRunner must not run when sibling blocks ResumeModeSession")
			return nil
		},
	}
	launchErr := l.Launch(proj, "opencode", nil, false, false, nil, nil)
	if launchErr == nil {
		t.Fatal("expected Launch --resume to fail closed when live opencode sibling is active")
	}
	if !strings.Contains(launchErr.Error(), "while another opencode session is active in this directory") {
		t.Fatalf("unexpected error: %v", launchErr)
	}
}

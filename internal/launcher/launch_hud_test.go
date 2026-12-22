package launcher

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/launchhud"
	"go.uber.org/mock/gomock"

	"github.com/jskswamy/aide/internal/launcher/mocks"
)

type stubConsentPrompter struct {
	decision capability.PromptDecision
}

func (p stubConsentPrompter) PromptVariantConsent(in capability.PromptInput) capability.PromptResult {
	var variants []string
	for _, v := range in.DetectedVariants {
		variants = append(variants, v.Name)
	}
	return capability.PromptResult{Decision: p.decision, Variants: variants}
}

func TestLauncher_LaunchHUD_TypeAheadAndNoStaticStderr(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	configDir := t.TempDir()
	cwd := t.TempDir()
	writeMinimalConfig(t, configDir, `
agents:
  claude:
    binary: /usr/local/bin/claude
profiles:
  work:
    agent: claude
    yolo: true
    sandbox: false
default_profile: work
`)

	var stderrBuf bytes.Buffer
	var gotReq launchhud.Request
	var gotSpec *sessionhost.GenerationSpec
	l := &Launcher{
		Interactive: true,
		ConfigDir:   configDir,
		Stderr:      &stderrBuf,
		LaunchHUDRunner: func(_ context.Context, req launchhud.Request) (launchhud.Result, error) {
			gotReq = req
			return launchhud.Result{
				Outcome:   launchhud.OutcomeLaunch,
				TypeAhead: []byte("fix the status check\n"),
				Mode:      req.Mode,
			}, nil
		},
		SessionHostRunner: func(cfg sessionhost.Config) error {
			gotSpec = cfg.Initial
			if cfg.Initial != nil {
				_ = cfg.Initial.ApplyRes.Close()
			}
			return nil
		},
	}

	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch: %v", err)
	}

	if stderrBuf.Len() != 0 {
		t.Fatalf("expected zero static banner on stderr when LaunchHUD runs, got:\n%s", stderrBuf.String())
	}
	if gotReq.Snapshot == nil {
		t.Fatal("expected non-nil Snapshot passed to LaunchHUDRunner")
	}
	if gotReq.Snapshot.Profile != "work" || gotReq.Snapshot.Agent != "claude" || gotReq.Snapshot.AgentBinaryPath != "/usr/local/bin/claude" {
		t.Fatalf("unexpected snapshot identity: %+v", gotReq.Snapshot)
	}
	if !gotReq.Snapshot.AutoApprove || len(gotReq.Snapshot.PostureAlerts) == 0 {
		t.Fatalf("expected AutoApprove + PostureAlerts in snapshot, got AutoApprove=%v alerts=%v", gotReq.Snapshot.AutoApprove, gotReq.Snapshot.PostureAlerts)
	}
	if gotSpec == nil {
		t.Fatal("expected non-nil GenerationSpec")
	}
	if string(gotSpec.InitialInput) != "fix the status check\n" {
		t.Fatalf("GenerationSpec.InitialInput = %q, want %q", gotSpec.InitialInput, "fix the status check\n")
	}
}

func TestLauncher_LaunchHUD_OpenConfigReloadsBeforeGen1AndSkipsSecondHUD(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	configDir := t.TempDir()
	cwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(`# preserve comment
agents:
  claude:
    binary: /usr/local/bin/claude
default_profile: work
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "work.yaml"), []byte("agent: claude\nsandbox: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	hudCalls := 0
	dashCalls := 0
	var gotSpec *sessionhost.GenerationSpec
	l := &Launcher{
		Interactive: true,
		ConfigDir:   configDir,
		LaunchHUDRunner: func(_ context.Context, req launchhud.Request) (launchhud.Result, error) {
			hudCalls++
			if req.OnCycleMode != nil {
				if err := req.OnCycleMode(config.ShowInfoWarnings); err != nil {
					t.Fatalf("OnCycleMode: %v", err)
				}
			}
			return launchhud.Result{Outcome: launchhud.OutcomeOpenConfig, Mode: config.ShowInfoWarnings}, nil
		},
		PreLaunchDashboardRunner: func(_ context.Context, cfg dashboard.Config) error {
			dashCalls++
			// Simulate user editing config in dashboard: enable yolo on work profile.
			loaded, err := config.LoadQuiet(cfg.ConfigDir, "")
			if err != nil {
				return err
			}
			ctxCfg := loaded.Contexts["work"]
			tr := true
			ctxCfg.Yolo = &tr
			loaded.Contexts["work"] = ctxCfg
			return config.WriteConfigTo(loaded, filepath.Join(cfg.ConfigDir, "config.yaml"))
		},
		SessionHostRunner: func(cfg sessionhost.Config) error {
			gotSpec = cfg.Initial
			if cfg.Initial != nil {
				_ = cfg.Initial.ApplyRes.Close()
			}
			return nil
		},
	}

	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if hudCalls != 1 {
		t.Fatalf("LaunchHUDRunner calls = %d, want 1 (must skip on re-entry)", hudCalls)
	}
	if dashCalls != 1 {
		t.Fatalf("PreLaunchDashboardRunner calls = %d, want 1", dashCalls)
	}
	if gotSpec == nil {
		t.Fatal("expected non-nil GenerationSpec after dashboard edit")
	}
	if !strings.Contains(strings.Join(gotSpec.Args, " "), "--dangerously-skip-permissions") {
		t.Fatalf("expected reloaded yolo flag in Gen 1 args after dashboard edit, got %v", gotSpec.Args)
	}

	rawCfg, err := os.ReadFile(filepath.Join(configDir, "config.yaml"))
	if err != nil {
		t.Fatalf("read config.yaml: %v", err)
	}
	if !strings.Contains(string(rawCfg), "show_info: warnings") {
		t.Fatalf("expected persisted show_info: warnings in config.yaml:\n%s", string(rawCfg))
	}
	if !strings.Contains(string(rawCfg), "# preserve comment") {
		t.Fatalf("expected OnCycleMode write to preserve YAML comments:\n%s", string(rawCfg))
	}
}

func TestLauncher_LaunchHUD_CancelAbortsAndPositionalArgsSkipHUD(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	configDir := t.TempDir()
	cwd := t.TempDir()
	writeMinimalConfig(t, configDir, `
agents:
  claude:
    binary: /usr/local/bin/claude
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
`)

	t.Run("CtrlCAbortsBeforeSessionHost", func(t *testing.T) {
		l := &Launcher{
			Interactive: true,
			ConfigDir:   configDir,
			LaunchHUDRunner: func(context.Context, launchhud.Request) (launchhud.Result, error) {
				return launchhud.Result{}, context.Canceled
			},
			SessionHostRunner: func(sessionhost.Config) error {
				t.Fatal("SessionHostRunner must not run when HUD aborts")
				return nil
			},
		}
		err := l.Launch(cwd, "", nil, false, false, nil, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})

	t.Run("PositionalPromptBypassesHUD", func(t *testing.T) {
		calledHost := false
		l := &Launcher{
			Interactive: true,
			ConfigDir:   configDir,
			LaunchHUDRunner: func(context.Context, launchhud.Request) (launchhud.Result, error) {
				t.Fatal("LaunchHUDRunner must not run for positional prompt launches")
				return launchhud.Result{}, nil
			},
			SessionHostRunner: func(cfg sessionhost.Config) error {
				calledHost = true
				if cfg.Initial != nil {
					_ = cfg.Initial.ApplyRes.Close()
				}
				return nil
			},
		}
		if err := l.Launch(cwd, "", []string{"fix the bug"}, false, false, nil, nil); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if !calledHost {
			t.Fatal("expected SessionHostRunner to be called")
		}
	})
}

func TestLauncher_LaunchHUD_WarningsModeTriggersOnFreshGrant(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	configDir := t.TempDir()
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "uv.lock"), []byte("version = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeMinimalConfig(t, configDir, `
agents:
  claude:
    binary: /usr/local/bin/claude
profiles:
  work:
    agent: claude
    capabilities: [python]
    sandbox: false
default_profile: work
preferences:
  show_info: warnings
`)

	var gotReq launchhud.Request
	calledHUD := false
	l := &Launcher{
		Interactive: true,
		ConfigDir:   configDir,
		Prompter:    stubConsentPrompter{decision: capability.PromptYes},
		LaunchHUDRunner: func(_ context.Context, req launchhud.Request) (launchhud.Result, error) {
			calledHUD = true
			gotReq = req
			return launchhud.Result{Outcome: launchhud.OutcomeLaunch, Mode: req.Mode}, nil
		},
		SessionHostRunner: func(cfg sessionhost.Config) error {
			if cfg.Initial != nil {
				_ = cfg.Initial.ApplyRes.Close()
			}
			return nil
		},
	}

	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if !calledHUD {
		t.Fatal("expected LaunchHUDRunner to trigger under show_info: warnings on fresh capability grant")
	}
	if gotReq.Snapshot == nil || !gotReq.Snapshot.HasFreshGrant() {
		t.Fatalf("expected Snapshot.HasFreshGrant() == true, got %+v", gotReq.Snapshot)
	}
}

func TestLauncher_NonSessionHost_ShowInfoWarningsAndResolveStatic(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	configDir := t.TempDir()
	cwd := t.TempDir()
	writeMinimalConfig(t, configDir, `
agents:
  my-agent:
    binary: /usr/local/bin/my-agent
profiles:
  clean:
    agent: my-agent
default_profile: clean
preferences:
  show_info: warnings
`)

	ctrl := gomock.NewController(t)
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().Exec(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).Times(2)

	var cleanStderr bytes.Buffer
	lClean := &Launcher{
		Execer:        mockExec,
		ConfigDir:     configDir,
		NoSessionHost: true,
		Stderr:        &cleanStderr,
	}
	if err := lClean.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("clean Launch: %v", err)
	}
	if cleanStderr.Len() != 0 {
		t.Fatalf("expected no static status under show_info: warnings when clean, got:\n%s", cleanStderr.String())
	}

	var resolveStderr bytes.Buffer
	lResolve := &Launcher{
		Execer:        mockExec,
		ConfigDir:     configDir,
		NoSessionHost: true,
		Stderr:        &resolveStderr,
	}
	if err := lResolve.Launch(cwd, "", nil, false, true, nil, nil); err != nil {
		t.Fatalf("resolve Launch: %v", err)
	}
	if !strings.Contains(resolveStderr.String(), "Routing & Identity") || !strings.Contains(resolveStderr.String(), "/usr/local/bin/my-agent") {
		t.Fatalf("expected RenderStatic output with agent binary on --resolve, got:\n%s", resolveStderr.String())
	}
}

func TestLauncher_LaunchHUD_BufferedStdinRawFileAndNonHUDForwarding(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	t.Run("PreservesRawOSFileAndPassesInitialBuffered", func(t *testing.T) {
		configDir := t.TempDir()
		cwd := t.TempDir()
		writeMinimalConfig(t, configDir, `
agents:
  claude:
    binary: /usr/local/bin/claude
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
`)

		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe: %v", err)
		}
		defer func() { _ = r.Close(); _ = w.Close() }()

		if _, err := w.Write([]byte("prompt\nbuffered_cmd\n")); err != nil {
			t.Fatalf("pipe write: %v", err)
		}

		var gotReq launchhud.Request
		l := &Launcher{
			Interactive: true,
			ConfigDir:   configDir,
			Stdin:       r,
			LaunchHUDRunner: func(_ context.Context, req launchhud.Request) (launchhud.Result, error) {
				gotReq = req
				return launchhud.Result{Outcome: launchhud.OutcomeLaunch, TypeAhead: req.InitialBuffered, Mode: req.Mode}, nil
			},
			SessionHostRunner: func(cfg sessionhost.Config) error {
				if cfg.Initial != nil {
					_ = cfg.Initial.ApplyRes.Close()
				}
				return nil
			},
		}
		// Simulate an earlier prompt reading one line from l.stdinReader(), leaving "buffered_cmd\n" in l.inReader.
		line, err := l.stdinReader().ReadString('\n')
		if err != nil || line != "prompt\n" {
			t.Fatalf("pre-HUD ReadString = %q, %v", line, err)
		}

		if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if gotReq.Input != r {
			t.Fatalf("gotReq.Input = %T, want raw *os.File %p", gotReq.Input, r)
		}
		if string(gotReq.InitialBuffered) != "buffered_cmd\n" {
			t.Fatalf("gotReq.InitialBuffered = %q, want %q", gotReq.InitialBuffered, "buffered_cmd\n")
		}
	})

	t.Run("ForwardsBufferedStdinToGen1WhenHUDSkipped", func(t *testing.T) {
		configDir := t.TempDir()
		cwd := t.TempDir()
		writeMinimalConfig(t, configDir, `
agents:
  claude:
    binary: /usr/local/bin/claude
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
preferences:
  show_info: off
`)

		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe: %v", err)
		}
		defer func() { _ = r.Close(); _ = w.Close() }()

		if _, err := w.Write([]byte("prompt\nafter_prompt\n")); err != nil {
			t.Fatalf("pipe write: %v", err)
		}

		var gotSpec *sessionhost.GenerationSpec
		l := &Launcher{
			Interactive: true,
			ConfigDir:   configDir,
			Stdin:       r,
			LaunchHUDRunner: func(context.Context, launchhud.Request) (launchhud.Result, error) {
				t.Fatal("LaunchHUDRunner must not run when show_info: off")
				return launchhud.Result{}, nil
			},
			SessionHostRunner: func(cfg sessionhost.Config) error {
				gotSpec = cfg.Initial
				if cfg.Initial != nil {
					_ = cfg.Initial.ApplyRes.Close()
				}
				return nil
			},
		}
		line, err := l.stdinReader().ReadString('\n')
		if err != nil || line != "prompt\n" {
			t.Fatalf("pre-HUD ReadString = %q, %v", line, err)
		}

		if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if gotSpec == nil {
			t.Fatal("expected non-nil GenerationSpec")
		}
		if string(gotSpec.InitialInput) != "after_prompt\n" {
			t.Fatalf("GenerationSpec.InitialInput = %q, want %q", gotSpec.InitialInput, "after_prompt\n")
		}
	})
}

func TestLauncher_LaunchHUD_DefaultOutboundNetworkMode(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	configDir := t.TempDir()
	cwd := t.TempDir()
	writeMinimalConfig(t, configDir, `
agents:
  claude:
    binary: /usr/local/bin/claude
profiles:
  work:
    agent: claude
default_profile: work
`)

	var gotReq launchhud.Request
	l := &Launcher{
		Interactive: true,
		ConfigDir:   configDir,
		LaunchHUDRunner: func(_ context.Context, req launchhud.Request) (launchhud.Result, error) {
			gotReq = req
			return launchhud.Result{Outcome: launchhud.OutcomeLaunch, Mode: req.Mode}, nil
		},
		SessionHostRunner: func(cfg sessionhost.Config) error {
			if cfg.Initial != nil {
				_ = cfg.Initial.ApplyRes.Close()
			}
			return nil
		},
	}

	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if gotReq.Snapshot == nil {
		t.Fatal("expected non-nil Snapshot")
	}
	if gotReq.Snapshot.NetworkMode != "outbound" {
		t.Fatalf("Snapshot.NetworkMode = %q, want %q (not display label)", gotReq.Snapshot.NetworkMode, "outbound")
	}
	if len(gotReq.Snapshot.ActiveGuards) == 0 {
		t.Fatalf("expected ActiveGuards populated for default sandbox policy")
	}
}

func TestLauncher_LaunchHUD_SkipOnResumeAndInteractiveYubiKeyUnlock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	configDir := t.TempDir()
	cwd := t.TempDir()
	writeMinimalConfig(t, configDir, `
agents:
  claude:
    binary: /usr/local/bin/claude
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
`)

	newPipeWithBuffered := func(t *testing.T, l *Launcher, pre, buffered string) (*os.File, func()) {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe: %v", err)
		}
		if _, err := w.Write([]byte(pre + buffered)); err != nil {
			_ = r.Close()
			_ = w.Close()
			t.Fatalf("pipe write: %v", err)
		}
		l.Stdin = r
		line, err := l.stdinReader().ReadString('\n')
		if err != nil || line != pre {
			_ = r.Close()
			_ = w.Close()
			t.Fatalf("pre-HUD ReadString = %q, %v (want %q)", line, err, pre)
		}
		return r, func() { _ = r.Close(); _ = w.Close() }
	}

	t.Run("ResumeSkipsHUDAndForwardsTypeAhead", func(t *testing.T) {
		var gotSpec *sessionhost.GenerationSpec
		l := &Launcher{
			Interactive: true,
			ConfigDir:   configDir,
			Resume:      "11111111-1111-4111-8111-111111111111",
			ResumeSet:   true,
			LaunchHUDRunner: func(context.Context, launchhud.Request) (launchhud.Result, error) {
				t.Fatal("LaunchHUDRunner must be skipped on --resume without --resolve")
				return launchhud.Result{}, nil
			},
			SessionHostRunner: func(cfg sessionhost.Config) error {
				gotSpec = cfg.Initial
				if cfg.Initial != nil {
					_ = cfg.Initial.ApplyRes.Close()
				}
				return nil
			},
		}
		_, cleanup := newPipeWithBuffered(t, l, "prompt\n", "resume_ahead\n")
		defer cleanup()

		if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if gotSpec == nil {
			t.Fatal("expected non-nil GenerationSpec")
		}
		if string(gotSpec.InitialInput) != "resume_ahead\n" {
			t.Fatalf("InitialInput = %q, want %q", gotSpec.InitialInput, "resume_ahead\n")
		}
	})

	t.Run("ResumeWithResolveStillRunsHUD", func(t *testing.T) {
		calledHUD := false
		l := &Launcher{
			Interactive: true,
			ConfigDir:   configDir,
			Resume:      "11111111-1111-4111-8111-111111111111",
			ResumeSet:   true,
			LaunchHUDRunner: func(_ context.Context, req launchhud.Request) (launchhud.Result, error) {
				calledHUD = true
				return launchhud.Result{Outcome: launchhud.OutcomeLaunch, Mode: req.Mode}, nil
			},
			SessionHostRunner: func(cfg sessionhost.Config) error {
				if cfg.Initial != nil {
					_ = cfg.Initial.ApplyRes.Close()
				}
				return nil
			},
		}
		if err := l.Launch(cwd, "", nil, false, true, nil, nil); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if !calledHUD {
			t.Fatal("expected LaunchHUDRunner to run when --resume is paired with --resolve")
		}
	})

	t.Run("InteractiveYubiKeyPromptSkipsHUDAndForwardsTypeAhead", func(t *testing.T) {
		sc := NewSecretCache("work")
		markInteractivePromptedForTest(sc)
		var gotSpec *sessionhost.GenerationSpec
		l := &Launcher{
			Interactive: true,
			ConfigDir:   configDir,
			SecretCache: sc,
			LaunchHUDRunner: func(context.Context, launchhud.Request) (launchhud.Result, error) {
				t.Fatal("LaunchHUDRunner must be skipped right after interactive YubiKey unlock")
				return launchhud.Result{}, nil
			},
			SessionHostRunner: func(cfg sessionhost.Config) error {
				gotSpec = cfg.Initial
				if cfg.Initial != nil {
					_ = cfg.Initial.ApplyRes.Close()
				}
				return nil
			},
		}
		_, cleanup := newPipeWithBuffered(t, l, "prompt\n", "after_yk\n")
		defer cleanup()

		if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if gotSpec == nil {
			t.Fatal("expected non-nil GenerationSpec")
		}
		if string(gotSpec.InitialInput) != "after_yk\n" {
			t.Fatalf("InitialInput = %q, want %q", gotSpec.InitialInput, "after_yk\n")
		}
	})

	t.Run("InteractiveYubiKeyPromptWithResolveStillRunsHUD", func(t *testing.T) {
		sc := NewSecretCache("work")
		markInteractivePromptedForTest(sc)
		calledHUD := false
		l := &Launcher{
			Interactive: true,
			ConfigDir:   configDir,
			SecretCache: sc,
			LaunchHUDRunner: func(_ context.Context, req launchhud.Request) (launchhud.Result, error) {
				calledHUD = true
				return launchhud.Result{Outcome: launchhud.OutcomeLaunch, Mode: req.Mode}, nil
			},
			SessionHostRunner: func(cfg sessionhost.Config) error {
				if cfg.Initial != nil {
					_ = cfg.Initial.ApplyRes.Close()
				}
				return nil
			},
		}
		if err := l.Launch(cwd, "", nil, false, true, nil, nil); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if !calledHUD {
			t.Fatal("expected LaunchHUDRunner to run when interactive YubiKey unlock is paired with --resolve")
		}
	})

	t.Run("UnpromptedSecretCacheStillRunsHUD", func(t *testing.T) {
		sc := NewSecretCache("work")
		calledHUD := false
		l := &Launcher{
			Interactive: true,
			ConfigDir:   configDir,
			SecretCache: sc,
			LaunchHUDRunner: func(_ context.Context, req launchhud.Request) (launchhud.Result, error) {
				calledHUD = true
				return launchhud.Result{Outcome: launchhud.OutcomeLaunch, Mode: req.Mode}, nil
			},
			SessionHostRunner: func(cfg sessionhost.Config) error {
				if cfg.Initial != nil {
					_ = cfg.Initial.ApplyRes.Close()
				}
				return nil
			},
		}
		if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if !calledHUD {
			t.Fatal("expected LaunchHUDRunner to run normally when SecretCache was not interactively prompted")
		}
	})
}

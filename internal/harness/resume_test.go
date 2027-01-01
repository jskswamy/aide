package harness

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"
)

func TestAllLaunchableHaveResumeSpec(t *testing.T) {
	var launchable int
	for _, d := range All() {
		if d.Launchable() {
			launchable++
			if d.Resume.CaptureMode == CaptureNone {
				t.Errorf("launchable harness %q has empty CaptureMode", d.Name)
			}
			if len(d.Resume.ContinueArgs()) == 0 {
				t.Errorf("launchable harness %q has empty ContinueArgs()", d.Name)
			}
		} else {
			if d.Name != "hermes" {
				t.Errorf("unexpected non-launchable harness %q", d.Name)
			}
			if d.Resume.CaptureMode != CaptureNone {
				t.Errorf("hermes CaptureMode = %q, want empty", d.Resume.CaptureMode)
			}
			if d.Resume.ContinueArgs() != nil || d.Resume.ResumeIDArgs("id") != nil || d.Resume.LaunchSeedArgs("id") != nil {
				t.Errorf("hermes should return nil resume args")
			}
		}
	}
	if launchable != 12 {
		t.Errorf("launchable harness count = %d, want 12", launchable)
	}
}

func TestResumeSpec_All12Harnesses(t *testing.T) {
	id := "550e8400-e29b-41d4-a716-446655440000"
	tests := []struct {
		name     string
		mode     CaptureMode
		wantSeed []string
		wantID   []string
		wantCont []string
		shortC   bool
	}{
		{"agy", CaptureDirScan, nil, []string{"--conversation", id}, []string{"--continue"}, false},
		{"aider", CaptureFallback, nil, nil, []string{"--restore-chat-history"}, false},
		{"amp", CaptureFallback, nil, []string{"threads", "continue", id}, []string{"threads", "continue", "--last"}, false},
		{"claude", CaptureSeededHook, []string{"--session-id", id}, []string{"--resume", id}, []string{"--continue"}, false},
		{"codex", CaptureDirScan, nil, []string{"resume", id}, []string{"resume", "--last"}, true},
		{"copilot", CaptureTap, nil, []string{"--resume", id}, []string{"--continue"}, false},
		{"cursor-agent", CaptureFallback, nil, []string{"--resume", id}, []string{"--continue"}, false},
		{"gemini", CaptureDirScan, nil, []string{"--resume", id}, []string{"--resume", "latest"}, false},
		{"goose", CaptureFallback, nil, []string{"session", "--resume", "--name", id}, []string{"session", "--resume"}, false},
		{"omp", CaptureHookScan, nil, []string{"--resume=" + id}, []string{"--continue"}, false},
		{"opencode", CaptureHookScan, nil, []string{"--session", id}, []string{"--continue"}, false},
		{"pi", CaptureSeededTap, []string{"--session-id", id}, []string{"--session", id}, []string{"--continue"}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d, ok := Lookup(tc.name)
			if !ok {
				t.Fatalf("Lookup(%q) failed", tc.name)
			}
			if d.Resume.CaptureMode != tc.mode {
				t.Errorf("CaptureMode = %q, want %q", d.Resume.CaptureMode, tc.mode)
			}
			if d.Resume.PreserveShortC != tc.shortC {
				t.Errorf("PreserveShortC = %v, want %v", d.Resume.PreserveShortC, tc.shortC)
			}
			if got := d.Resume.LaunchSeedArgs(id); !slices.Equal(got, tc.wantSeed) {
				t.Errorf("LaunchSeedArgs = %v, want %v", got, tc.wantSeed)
			}
			if got := d.Resume.ResumeIDArgs(id); !slices.Equal(got, tc.wantID) {
				t.Errorf("ResumeIDArgs = %v, want %v", got, tc.wantID)
			}
			if got := d.Resume.ContinueArgs(); !slices.Equal(got, tc.wantCont) {
				t.Errorf("ContinueArgs = %v, want %v", got, tc.wantCont)
			}
			// Empty ID guard.
			if got := d.Resume.LaunchSeedArgs(""); got != nil {
				t.Errorf("LaunchSeedArgs(\"\") = %v, want nil", got)
			}
			if got := d.Resume.ResumeIDArgs(""); got != nil {
				t.Errorf("ResumeIDArgs(\"\") = %v, want nil", got)
			}
		})
	}
}

func TestStripConflictingArgs(t *testing.T) {
	claude, _ := Lookup("claude")
	codex, _ := Lookup("codex")
	opencode, _ := Lookup("opencode")
	goose, _ := Lookup("goose")
	amp, _ := Lookup("amp")

	in := []string{"--model", "opus", "-c", "--session-id", "old-id", "--resume=prev", "--fork-session", "--dangerously-skip-permissions", "explain this repo", "--", "trailing"}
	orig := slices.Clone(in)
	got := claude.Resume.StripConflictingArgs(in)
	want := []string{"--model", "opus", "--dangerously-skip-permissions"}
	if !slices.Equal(got, want) {
		t.Errorf("claude StripConflictingArgs = %v, want %v", got, want)
	}
	if !slices.Equal(in, orig) {
		t.Errorf("input slice mutated: %v -> %v", orig, in)
	}

	// Codex preserves -c <val> and strips `resume <id>` / `resume --last`.
	gotCodex := codex.Resume.StripConflictingArgs([]string{"-c", "model_provider=corp", "-c", "model=gpt-5", "--approve-for-me", "resume", "old-codex-id"})
	wantCodex := []string{"-c", "model_provider=corp", "-c", "model=gpt-5", "--approve-for-me"}
	if !slices.Equal(gotCodex, wantCodex) {
		t.Errorf("codex StripConflictingArgs = %v, want %v", gotCodex, wantCodex)
	}

	// OpenCode preserves --standalone and --auto while stripping `run` and prompt.
	gotOC := opencode.Resume.StripConflictingArgs([]string{"run", "--standalone", "--auto", "--model", "corp/sonnet", "do work"})
	wantOC := []string{"--standalone", "--auto", "--model", "corp/sonnet"}
	if !slices.Equal(gotOC, wantOC) {
		t.Errorf("opencode StripConflictingArgs = %v, want %v", gotOC, wantOC)
	}

	// Goose strips `session --resume --name <id>` while keeping `--model`.
	gotGoose := goose.Resume.StripConflictingArgs([]string{"--model", "haiku", "session", "--resume", "--name", "goose-sess"})
	wantGoose := []string{"--model", "haiku"}
	if !slices.Equal(gotGoose, wantGoose) {
		t.Errorf("goose StripConflictingArgs = %v, want %v", gotGoose, wantGoose)
	}

	// Amp strips `threads continue <id>` and `--last`, keeps `--effort`.
	gotAmp := amp.Resume.StripConflictingArgs([]string{"--effort", "high", "threads", "continue", "--last"})
	wantAmp := []string{"--effort", "high"}
	if !slices.Equal(gotAmp, wantAmp) {
		t.Errorf("amp StripConflictingArgs = %v, want %v", gotAmp, wantAmp)
	}

	// Additional conflicting flags: --session, --conversation, --restore-chat-history, -r, --fork.
	gotExtra := claude.Resume.StripConflictingArgs([]string{"--session", "s1", "--conversation=c1", "--restore-chat-history", "-r", "r1", "--fork", "--verbose"})
	if !slices.Equal(gotExtra, []string{"--verbose"}) {
		t.Errorf("extra conflicting flags = %v, want [--verbose]", gotExtra)
	}
}

func TestStripConflictingArgs_GooseOrderAndHarnessValueFlags(t *testing.T) {
	goose, _ := Lookup("goose")
	codex, _ := Lookup("codex")
	aider, _ := Lookup("aider")
	claude, _ := Lookup("claude")
	gemini, _ := Lookup("gemini")
	opencode, _ := Lookup("opencode")
	pi, _ := Lookup("pi")
	cursor, _ := Lookup("cursor-agent")
	agy, _ := Lookup("agy")
	copilot, _ := Lookup("copilot")

	tests := []struct {
		name string
		spec ResumeSpec
		in   []string
		want []string
	}{
		{
			name: "goose session --name before --resume",
			spec: goose.Resume,
			in:   []string{"session", "--name", "g-123", "--resume", "--model", "gpt"},
			want: []string{"--model", "gpt"},
		},
		{
			name: "goose preserves --name when not session --resume",
			spec: goose.Resume,
			in:   []string{"--name", "custom-run", "--model", "gpt", "initial prompt"},
			want: []string{"--name", "custom-run", "--model", "gpt"},
		},
		{
			name: "codex --ask-for-approval value preserved",
			spec: codex.Resume,
			in:   []string{"--ask-for-approval", "never", "--model", "o3"},
			want: []string{"--ask-for-approval", "never", "--model", "o3"},
		},
		{
			name: "codex short and long value flags",
			spec: codex.Resume,
			in:   []string{"-a", "never", "-s", "workspace-write", "-C", "/repo", "-i", "shot.png", "-p", "work", "--sandbox", "read-only", "--cd", "/other", "--image", "a.png", "fix bug"},
			want: []string{"-a", "never", "-s", "workspace-write", "-C", "/repo", "-i", "shot.png", "-p", "work", "--sandbox", "read-only", "--cd", "/other", "--image", "a.png"},
		},
		{
			name: "aider value flags",
			spec: aider.Resume,
			in:   []string{"--read", "SPEC.md", "--file", "main.go", "-f", "util.go", "--editor-model", "sonnet", "--weak-model", "haiku", "--restore-chat-history", "fix it"},
			want: []string{"--read", "SPEC.md", "--file", "main.go", "-f", "util.go", "--editor-model", "sonnet", "--weak-model", "haiku"},
		},
		{
			name: "claude kebab-case allowed/disallowed tools and name",
			spec: claude.Resume,
			in:   []string{"--allowed-tools", "Bash,Edit", "--disallowed-tools", "WebFetch", "-n", "my-sess", "--model", "opus", "explain"},
			want: []string{"--allowed-tools", "Bash,Edit", "--disallowed-tools", "WebFetch", "-n", "my-sess", "--model", "opus"},
		},
		{
			name: "gemini approval-mode and include-directories",
			spec: gemini.Resume,
			in:   []string{"--approval-mode", "auto_edit", "--include-directories", "/extra", "--resume", "latest", "do task"},
			want: []string{"--approval-mode", "auto_edit", "--include-directories", "/extra"},
		},
		{
			name: "opencode strips -s session id while preserving --log-level",
			spec: opencode.Resume,
			in:   []string{"-s", "oc-sess-9", "--log-level", "debug", "--model", "corp/sonnet", "prompt"},
			want: []string{"--log-level", "debug", "--model", "corp/sonnet"},
		},
		{
			name: "pi -a bool does not eat prompt while -e and -t keep values",
			spec: pi.Resume,
			in:   []string{"-a", "-e", "ext.ts", "-t", "read,bash", "--thinking", "high", "do task"},
			want: []string{"-a", "-e", "ext.ts", "-t", "read,bash", "--thinking", "high"},
		},
		{
			name: "cursor-agent keeps workspace and mode while stripping -H header",
			spec: cursor.Resume,
			in:   []string{"--workspace", "/repo", "-H", "X-Test: 1", "--mode", "plan", "--continue", "go"},
			want: []string{"--workspace", "/repo", "--mode", "plan"},
		},
		{
			name: "agy project and mode flags",
			spec: agy.Resume,
			in:   []string{"--project", "my-proj", "--mode", "auto", "--conversation", "conv-1", "hi"},
			want: []string{"--project", "my-proj", "--mode", "auto"},
		},
		{
			name: "agy treats --server and --sandbox as bool and preserves --hub-port value",
			spec: agy.Resume,
			in:   []string{"--server", "prompt1", "--sandbox", "prompt2", "--conversation", "conv-1", "--hub-port", "4400", "--remote-control"},
			want: []string{"--server", "--sandbox", "--hub-port", "4400", "--remote-control"},
		},
		{
			name: "agy consumes flag-shaped operands of --prompt, -i, -r, and --conversation",
			spec: agy.Resume,
			in:   []string{"--prompt", "--server", "-i", "--no-server", "-r", "--server", "--conversation", "--server", "--mode", "auto"},
			want: []string{"--mode", "auto"},
		},
		{
			name: "opencode consumes flag-shaped operands of -s and --session",
			spec: opencode.Resume,
			in:   []string{"-s", "--server", "--session", "--server", "--session-id", "--server", "--prompt", "--standalone", "--auto"},
			want: []string{"--auto"},
		},
		{
			name: "goose keeps --model after bare --resume",
			spec: goose.Resume,
			in:   []string{"session", "--resume", "--model", "gpt"},
			want: []string{"--model", "gpt"},
		},
		{
			name: "copilot allow-tool and log-dir flags",
			spec: copilot.Resume,
			in:   []string{"--allow-tool", "shell(git)", "--log-dir", "/logs", "--resume", "cop-1", "prompt"},
			want: []string{"--allow-tool", "shell(git)", "--log-dir", "/logs"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.spec.StripConflictingArgs(tc.in)
			if !slices.Equal(got, tc.want) {
				t.Errorf("StripConflictingArgs(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestDiscoverSessionID(t *testing.T) {
	now := time.Now()
	since := now.Add(-5 * time.Second)

	t.Run("claude runtime dir", func(t *testing.T) {
		rtDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(rtDir, "session_id"), []byte("claude-sid-123\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		d, _ := Lookup("claude")
		id, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{"AIDE_RUNTIME_DIR": rtDir}, since)
		if err != nil || id != "claude-sid-123" {
			t.Errorf("claude DiscoverSessionID = (%q, %v), want (claude-sid-123, nil)", id, err)
		}
	})

	t.Run("omp jsonl scan and since filter", func(t *testing.T) {
		agentDir := t.TempDir()
		projDir := t.TempDir()
		sessDir := filepath.Join(agentDir, "sessions")
		if err := os.MkdirAll(sessDir, 0o700); err != nil {
			t.Fatal(err)
		}
		oldFile := filepath.Join(sessDir, "old.jsonl")
		if err := os.WriteFile(oldFile, []byte(`{"id":"old-id","cwd":`+jsonQuote(projDir)+`}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		oldTime := now.Add(-1 * time.Hour)
		if err := os.Chtimes(oldFile, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
		newFile := filepath.Join(sessDir, "new.jsonl")
		if err := os.WriteFile(newFile, []byte(`{"id":"omp-new-456","cwd":`+jsonQuote(projDir)+`}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		d, _ := Lookup("omp")
		id, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{"PI_CODING_AGENT_DIR": agentDir, "AIDE_SESSION_CWD": projDir}, since)
		if err != nil || id != "omp-new-456" {
			t.Errorf("omp DiscoverSessionID = (%q, %v), want (omp-new-456, nil)", id, err)
		}
	})

	t.Run("codex rollout scan", func(t *testing.T) {
		codexHome := t.TempDir()
		projDir := t.TempDir()
		dir := filepath.Join(codexHome, "sessions", "2026", "11", "28")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(dir, "rollout-2026-11-28T10-00-00-550e8400-e29b-41d4-a716-446655440000.jsonl")
		if err := os.WriteFile(f, []byte(`{"type":"session_meta","payload":{"id":"550e8400-e29b-41d4-a716-446655440000","cwd":`+jsonQuote(projDir)+`}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		d, _ := Lookup("codex")
		id, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{"CODEX_HOME": codexHome, "AIDE_SESSION_CWD": projDir}, since)
		if err != nil || id != "550e8400-e29b-41d4-a716-446655440000" {
			t.Errorf("codex DiscoverSessionID = (%q, %v)", id, err)
		}
		// Unscoped call without CWD/project root must return empty (never scan profile-wide).
		if unscoped, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{"CODEX_HOME": codexHome}, since); err != nil || unscoped != "" {
			t.Errorf("codex unscoped DiscoverSessionID = (%q, %v), want (\"\", nil)", unscoped, err)
		}
	})

	t.Run("gemini json scan", func(t *testing.T) {
		gemHome := t.TempDir()
		projDir := t.TempDir()
		dir := filepath.Join(gemHome, "tmp", "proj", "chats")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gemHome, "tmp", "proj", ".project_root"), []byte(projDir+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "session-1.json"), []byte(`{"sessionId":"gem-abc-999"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		d, _ := Lookup("gemini")
		id, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{"GEMINI_HOME": gemHome, "AIDE_SESSION_CWD": projDir}, since)
		if err != nil || id != "gem-abc-999" {
			t.Errorf("gemini DiscoverSessionID = (%q, %v)", id, err)
		}
	})

	t.Run("agy brain dir scan", func(t *testing.T) {
		home := t.TempDir()
		projDir := t.TempDir()
		uuidDir := "8f2c1d4a-9b1e-4d3a-8c2f-0192837465ab"
		logDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", uuidDir, ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(`{"cwd":`+jsonQuote(projDir)+`}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Non-UUID dir must be ignored.
		if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli", "brain", "not-a-uuid"), 0o700); err != nil {
			t.Fatal(err)
		}
		d, _ := Lookup("agy")
		id, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{"HOME": home, "AIDE_SESSION_CWD": projDir}, since)
		if err != nil || id != uuidDir {
			t.Errorf("agy DiscoverSessionID = (%q, %v), want (%q, nil)", id, err, uuidDir)
		}
	})

	t.Run("agy brain dir scan and snapshot reject symlinks", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks require elevated privileges on windows")
		}
		d, _ := Lookup("agy")
		projDir := t.TempDir()
		const (
			uuidReal = "11111111-2222-3333-4444-555555555551"
			uuidLink = "11111111-2222-3333-4444-555555555552"
			uuidLog  = "11111111-2222-3333-4444-555555555553"
			uuidFile = "11111111-2222-3333-4444-555555555554"
		)
		writeTranscript := func(dir string) {
			t.Helper()
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(`{"cwd":`+jsonQuote(projDir)+`}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		// Outside target dir that symlinks attempt to reach.
		outside := t.TempDir()
		writeTranscript(filepath.Join(outside, "conv", ".system_generated", "logs"))
		writeTranscript(filepath.Join(outside, "logs"))
		outsideFile := filepath.Join(outside, "transcript.jsonl")
		if err := os.WriteFile(outsideFile, []byte(`{"cwd":`+jsonQuote(projDir)+`}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		// Case 1: mixed brain dir with real conv, symlinked conv dir, symlinked logs dir, and symlinked transcript file.
		home := t.TempDir()
		brain := filepath.Join(home, ".gemini", "antigravity-cli", "brain")
		writeTranscript(filepath.Join(brain, uuidReal, ".system_generated", "logs"))
		if err := os.Symlink(filepath.Join(outside, "conv"), filepath.Join(brain, uuidLink)); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(brain, uuidLog, ".system_generated"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, "logs"), filepath.Join(brain, uuidLog, ".system_generated", "logs")); err != nil {
			t.Fatal(err)
		}
		fileLogs := filepath.Join(brain, uuidFile, ".system_generated", "logs")
		if err := os.MkdirAll(fileLogs, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideFile, filepath.Join(fileLogs, "transcript.jsonl")); err != nil {
			t.Fatal(err)
		}

		env := map[string]string{"HOME": home, "AIDE_SESSION_CWD": projDir}
		if id, err := d.Resume.DiscoverSessionID(context.Background(), env, since); err != nil || id != uuidReal {
			t.Errorf("mixed brain DiscoverSessionID = (%q, %v), want (%q, nil)", id, err, uuidReal)
		}
		snaps := d.Resume.SnapshotSessionIDs(context.Background(), env)
		if slices.Contains(snaps, uuidLink) {
			t.Errorf("SnapshotSessionIDs included symlinked dir %q: %v", uuidLink, snaps)
		}
		if !slices.Contains(snaps, uuidReal) {
			t.Errorf("SnapshotSessionIDs missing real dir %q: %v", uuidReal, snaps)
		}

		// Case 2: symlinked brain/ directory itself.
		homeSymBrain := t.TempDir()
		outsideBrain := filepath.Join(outside, "brain")
		writeTranscript(filepath.Join(outsideBrain, uuidReal, ".system_generated", "logs"))
		if err := os.MkdirAll(filepath.Join(homeSymBrain, ".gemini", "antigravity-cli"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideBrain, filepath.Join(homeSymBrain, ".gemini", "antigravity-cli", "brain")); err != nil {
			t.Fatal(err)
		}
		envSymBrain := map[string]string{"HOME": homeSymBrain, "AIDE_SESSION_CWD": projDir}
		if id, err := d.Resume.DiscoverSessionID(context.Background(), envSymBrain, since); err != nil || id != "" {
			t.Errorf("symlinked brain DiscoverSessionID = (%q, %v), want (\"\", nil)", id, err)
		}
		if snaps := d.Resume.SnapshotSessionIDs(context.Background(), envSymBrain); len(snaps) != 0 {
			t.Errorf("symlinked brain SnapshotSessionIDs = %v, want empty", snaps)
		}

		// Case 3: symlinked .gemini/antigravity-cli ancestor.
		homeSymCLI := t.TempDir()
		outsideCLI := filepath.Join(outside, "cli")
		writeTranscript(filepath.Join(outsideCLI, "brain", uuidReal, ".system_generated", "logs"))
		if err := os.MkdirAll(filepath.Join(homeSymCLI, ".gemini"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideCLI, filepath.Join(homeSymCLI, ".gemini", "antigravity-cli")); err != nil {
			t.Fatal(err)
		}
		envSymCLI := map[string]string{"HOME": homeSymCLI, "AIDE_SESSION_CWD": projDir}
		if id, err := d.Resume.DiscoverSessionID(context.Background(), envSymCLI, since); err != nil || id != "" {
			t.Errorf("symlinked ancestor DiscoverSessionID = (%q, %v), want (\"\", nil)", id, err)
		}
		if snaps := d.Resume.SnapshotSessionIDs(context.Background(), envSymCLI); len(snaps) != 0 {
			t.Errorf("symlinked ancestor SnapshotSessionIDs = %v, want empty", snaps)
		}

		// Case 4: intra-root relative leaf symlink (target stays inside logsRoot,
		// so os.Root alone would allow it without O_NOFOLLOW / Lstat+SameFile).
		homeLeaf := t.TempDir()
		leafLogs := filepath.Join(homeLeaf, ".gemini", "antigravity-cli", "brain", uuidReal, ".system_generated", "logs")
		if err := os.MkdirAll(leafLogs, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(leafLogs, "real.jsonl"), []byte(`{"cwd":`+jsonQuote(projDir)+`}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("real.jsonl", filepath.Join(leafLogs, "transcript.jsonl")); err != nil {
			t.Fatal(err)
		}
		envLeaf := map[string]string{"HOME": homeLeaf, "AIDE_SESSION_CWD": projDir}
		if id, err := d.Resume.DiscoverSessionID(context.Background(), envLeaf, since); err != nil || id != "" {
			t.Errorf("intra-root leaf symlink DiscoverSessionID = (%q, %v), want (\"\", nil)", id, err)
		}
		// Direct openRootRegularNonBlocking check: reject intra-root link, accept regular control.
		leafRoot, err := os.OpenRoot(leafLogs)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = leafRoot.Close() }()
		if f, err := openRootRegularNonBlocking(leafRoot, "transcript.jsonl"); err == nil {
			_ = f.Close()
			t.Fatal("openRootRegularNonBlocking followed intra-root symlink transcript.jsonl")
		}
		if f, err := openRootRegularNonBlocking(leafRoot, "real.jsonl"); err != nil {
			t.Fatalf("openRootRegularNonBlocking rejected regular file control: %v", err)
		} else {
			_ = f.Close()
		}
		// Regular-file control via DiscoverSessionID in the same directory.
		if err := os.Remove(filepath.Join(leafLogs, "transcript.jsonl")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(leafLogs, "transcript.jsonl"), []byte(`{"cwd":`+jsonQuote(projDir)+`}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if id, err := d.Resume.DiscoverSessionID(context.Background(), envLeaf, since); err != nil || id != uuidReal {
			t.Errorf("regular-file control DiscoverSessionID = (%q, %v), want (%q, nil)", id, err, uuidReal)
		}
	})

	t.Run("cancelled context returns error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		d, _ := Lookup("codex")
		if _, err := d.Resume.DiscoverSessionID(ctx, map[string]string{"CODEX_HOME": t.TempDir(), "AIDE_SESSION_CWD": t.TempDir()}, since); err == nil {
			t.Error("expected error on cancelled context")
		}
	})

	t.Run("pi runtime session_id and session dir jsonl scan", func(t *testing.T) {
		d, ok := Lookup("pi")
		if !ok {
			t.Fatal("pi harness missing")
		}
		projDir := t.TempDir()
		// 1. AIDE_RUNTIME_DIR/session_id wins.
		rtDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(rtDir, "session_id"), []byte("pi-rt-123\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if id, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{"AIDE_RUNTIME_DIR": rtDir}, since); err != nil || id != "pi-rt-123" {
			t.Errorf("pi runtime session_id = (%q, %v), want pi-rt-123", id, err)
		}

		// 2. PI_CODING_AGENT_SESSION_DIR JSONL scan.
		sessDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(sessDir, "2026-11-29T01-00-00Z_550e8400-e29b-41d4-a716-446655440001.jsonl"), []byte(`{"id":"550e8400-e29b-41d4-a716-446655440001","cwd":`+jsonQuote(projDir)+`}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if id, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{"PI_CODING_AGENT_SESSION_DIR": sessDir, "AIDE_SESSION_CWD": projDir}, since); err != nil || id != "550e8400-e29b-41d4-a716-446655440001" {
			t.Errorf("pi PI_CODING_AGENT_SESSION_DIR = (%q, %v)", id, err)
		}

		// 3. HOME/.pi/agent/sessions fallback.
		home := t.TempDir()
		piSess := filepath.Join(home, ".pi", "agent", "sessions")
		if err := os.MkdirAll(piSess, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(piSess, "sess.jsonl"), []byte(`{"sessionId":"pi-home-777","cwd":`+jsonQuote(projDir)+`}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if id, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{"HOME": home, "AIDE_SESSION_CWD": projDir}, since); err != nil || id != "pi-home-777" {
			t.Errorf("pi HOME fallback = (%q, %v)", id, err)
		}
	})
}

func TestStripConflictingArgs_ExcludesSecretFlags(t *testing.T) {
	t.Parallel()

	aiderDesc, _ := Lookup("aider")
	codexDesc, _ := Lookup("codex")

	inAider := []string{
		"--model", "gpt-4o",
		"--openai-api-key", "sk-live-secret-1",
		"--anthropic-api-key=sk-ant-secret-2",
		"--api-key", "raw-key-3",
		"-H", "Authorization: Bearer tok-4",
		"--header=X-API-Key: tok-5",
		"--max-chat-history-tokens", "4096",
		"--remote-auth-token-env", "MY_TOKEN_VAR",
		"initial prompt",
	}
	gotAider := aiderDesc.Resume.StripConflictingArgs(inAider)
	wantAider := []string{"--model", "gpt-4o", "--max-chat-history-tokens", "4096", "--remote-auth-token-env", "MY_TOKEN_VAR"}
	if !slices.Equal(gotAider, wantAider) {
		t.Fatalf("aider StripConflictingArgs = %v, want %v", gotAider, wantAider)
	}

	extracted := ExtractSecretArgs(inAider)
	wantExtracted := []string{
		"--openai-api-key", "sk-live-secret-1",
		"--anthropic-api-key=sk-ant-secret-2",
		"--api-key", "raw-key-3",
		"-H", "Authorization: Bearer tok-4",
		"--header=X-API-Key: tok-5",
	}
	if !slices.Equal(extracted, wantExtracted) {
		t.Fatalf("ExtractSecretArgs = %v, want %v", extracted, wantExtracted)
	}

	inCodex := []string{"-c", "model=o3", "-c", "openai_api_key=sk-codex-secret", "-c", "api_key_env=OPENAI_API_KEY", "--custom-secret", "shh"}
	gotCodex := codexDesc.Resume.StripConflictingArgs(inCodex)
	wantCodex := []string{"-c", "model=o3", "-c", "api_key_env=OPENAI_API_KEY"}
	if !slices.Equal(gotCodex, wantCodex) {
		t.Fatalf("codex StripConflictingArgs = %v, want %v", gotCodex, wantCodex)
	}

	strippedCustom := StripSecretArgs([]string{"--model", "foo", "--openai-api-key", "sk-1", "AGE-SECRET-KEY-1ABC"})
	if !slices.Equal(strippedCustom, []string{"--model", "foo"}) {
		t.Fatalf("StripSecretArgs = %v, want [--model foo]", strippedCustom)
	}
}

func TestDiscoverSessionID_ConcurrentIsolationByCWDTimestampAndExcludes(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	since := now.Add(-10 * time.Second)

	projA := filepath.Join(t.TempDir(), "proj-a")
	projB := filepath.Join(t.TempDir(), "proj-b")
	if err := os.MkdirAll(projA, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projB, 0o700); err != nil {
		t.Fatal(err)
	}

	t.Run("codex ignores newer concurrent session in other cwd and older created session in same cwd", func(t *testing.T) {
		codexHome := t.TempDir()
		sessDir := filepath.Join(codexHome, "sessions", "2026", "12", "01")
		if err := os.MkdirAll(sessDir, 0o700); err != nil {
			t.Fatal(err)
		}
		// Session A: belongs to projA, created after since.
		fileA := filepath.Join(sessDir, "rollout-a.jsonl")
		metaA := `{"type":"session_meta","payload":{"id":"codex-a","cwd":` + jsonQuote(projA) + `,"timestamp":"` + now.Add(-4*time.Second).Format(time.RFC3339Nano) + `"}}` + "\n"
		if err := os.WriteFile(fileA, []byte(metaA), 0o600); err != nil {
			t.Fatal(err)
		}
		tA := now.Add(-3 * time.Second)
		_ = os.Chtimes(fileA, tA, tA)

		// Session B: belongs to projB, modified MORE recently than A.
		fileB := filepath.Join(sessDir, "rollout-b.jsonl")
		metaB := `{"type":"session_meta","payload":{"id":"codex-b","cwd":` + jsonQuote(projB) + `,"timestamp":"` + now.Add(-2*time.Second).Format(time.RFC3339Nano) + `"}}` + "\n"
		if err := os.WriteFile(fileB, []byte(metaB), 0o600); err != nil {
			t.Fatal(err)
		}
		tB := now.Add(-1 * time.Second)
		_ = os.Chtimes(fileB, tB, tB)

		// Session C: belongs to projA, modified newest, BUT created 1h before since.
		fileC := filepath.Join(sessDir, "rollout-c.jsonl")
		metaC := `{"type":"session_meta","payload":{"id":"codex-old-active","cwd":` + jsonQuote(projA) + `,"timestamp":"` + now.Add(-1*time.Hour).Format(time.RFC3339Nano) + `"}}` + "\n"
		if err := os.WriteFile(fileC, []byte(metaC), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(fileC, now, now)

		d, _ := Lookup("codex")
		id, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{
			"CODEX_HOME":       codexHome,
			"AIDE_SESSION_CWD": projA,
		}, since)
		if err != nil || id != "codex-a" {
			t.Fatalf("codex DiscoverSessionID = (%q, %v), want (codex-a, nil)", id, err)
		}

		// Excluding codex-a leaves no valid match for projA (must NOT return codex-b or codex-old-active).
		idExcl, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{
			"CODEX_HOME":               codexHome,
			"AIDE_SESSION_CWD":         projA,
			"AIDE_EXCLUDE_SESSION_IDS": "codex-a",
		}, since)
		if err != nil || idExcl != "" {
			t.Fatalf("codex DiscoverSessionID with exclude = (%q, %v), want (\"\", nil)", idExcl, err)
		}
	})

	t.Run("gemini filters by cwd and project_root marker", func(t *testing.T) {
		gemHome := t.TempDir()
		dirA := filepath.Join(gemHome, "tmp", "hash-a", "chats")
		dirB := filepath.Join(gemHome, "tmp", "hash-b", "chats")
		if err := os.MkdirAll(dirA, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dirB, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(gemHome, "tmp", "hash-a", ".project_root"), []byte(projA+"\n"), 0o600)
		_ = os.WriteFile(filepath.Join(gemHome, "tmp", "hash-b", ".project_root"), []byte(projB+"\n"), 0o600)

		fA := filepath.Join(dirA, "s1.json")
		fB := filepath.Join(dirB, "s2.json")
		_ = os.WriteFile(fA, []byte(`{"sessionId":"gem-a","startTime":"`+now.Add(-4*time.Second).Format(time.RFC3339Nano)+`"}`), 0o600)
		_ = os.WriteFile(fB, []byte(`{"sessionId":"gem-b","startTime":"`+now.Add(-1*time.Second).Format(time.RFC3339Nano)+`"}`), 0o600)
		tA := now.Add(-3 * time.Second)
		_ = os.Chtimes(fA, tA, tA)
		_ = os.Chtimes(fB, now, now)

		d, _ := Lookup("gemini")
		id, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{
			"GEMINI_HOME":      gemHome,
			"AIDE_SESSION_CWD": projA,
		}, since)
		if err != nil || id != "gem-a" {
			t.Fatalf("gemini DiscoverSessionID = (%q, %v), want (gem-a, nil)", id, err)
		}
	})

	t.Run("agy filters by transcript workspace and created_at", func(t *testing.T) {
		home := t.TempDir()
		idA := "550e8400-e29b-41d4-a716-4466554400aa"
		idB := "550e8400-e29b-41d4-a716-4466554400bb"
		logA := filepath.Join(home, ".gemini", "antigravity-cli", "brain", idA, ".system_generated", "logs")
		logB := filepath.Join(home, ".gemini", "antigravity-cli", "brain", idB, ".system_generated", "logs")
		_ = os.MkdirAll(logA, 0o700)
		_ = os.MkdirAll(logB, 0o700)
		_ = os.WriteFile(filepath.Join(logA, "transcript.jsonl"), []byte(`{"created_at":"`+now.Add(-4*time.Second).Format(time.RFC3339Nano)+`","cwd":`+jsonQuote(projA)+`}`+"\n"), 0o600)
		_ = os.WriteFile(filepath.Join(logB, "transcript.jsonl"), []byte(`{"created_at":"`+now.Add(-1*time.Second).Format(time.RFC3339Nano)+`","cwd":`+jsonQuote(projB)+`}`+"\n"), 0o600)
		tA := now.Add(-3 * time.Second)
		_ = os.Chtimes(filepath.Join(home, ".gemini", "antigravity-cli", "brain", idA), tA, tA)
		_ = os.Chtimes(filepath.Join(home, ".gemini", "antigravity-cli", "brain", idB), now, now)

		d, _ := Lookup("agy")
		id, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{
			"HOME":             home,
			"AIDE_SESSION_CWD": projA,
		}, since)
		if err != nil || id != idA {
			t.Fatalf("agy DiscoverSessionID = (%q, %v), want (%q, nil)", id, err, idA)
		}
	})

	t.Run("unconditional strict cwd rejects unknown-cwd files and ambiguous concurrent sessions", func(t *testing.T) {
		codexHome := t.TempDir()
		sessDir := filepath.Join(codexHome, "sessions", "2026", "12", "01")
		if err := os.MkdirAll(sessDir, 0o700); err != nil {
			t.Fatal(err)
		}
		// Unknown-CWD file MUST be rejected even without any special env flag.
		unknownFile := filepath.Join(sessDir, "unknown.jsonl")
		_ = os.WriteFile(unknownFile, []byte(`{"type":"session_meta","payload":{"id":"codex-unknown"}}`+"\n"), 0o600)

		d, _ := Lookup("codex")
		if id, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{
			"CODEX_HOME":       codexHome,
			"AIDE_SESSION_CWD": projA,
		}, since); err != nil || id != "" {
			t.Fatalf("unknown-cwd file = (%q, %v), want (\"\", nil)", id, err)
		}

		// Two simultaneous unclaimed post-since sessions in the SAME cwd are ambiguous:
		// discovery unconditionally refuses to guess, and once the sibling is excluded it resolves.
		earlyFile := filepath.Join(sessDir, "early.jsonl")
		lateFile := filepath.Join(sessDir, "late.jsonl")
		_ = os.WriteFile(earlyFile, []byte(`{"type":"session_meta","payload":{"id":"codex-early","cwd":`+jsonQuote(projA)+`,"timestamp":"`+now.Add(-8*time.Second).Format(time.RFC3339Nano)+`"}}`+"\n"), 0o600)
		_ = os.WriteFile(lateFile, []byte(`{"type":"session_meta","payload":{"id":"codex-late","cwd":`+jsonQuote(projA)+`,"timestamp":"`+now.Add(-2*time.Second).Format(time.RFC3339Nano)+`"}}`+"\n"), 0o600)
		_ = os.Chtimes(earlyFile, now.Add(-5*time.Second), now.Add(-5*time.Second))
		_ = os.Chtimes(lateFile, now, now)

		if id, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{
			"CODEX_HOME":       codexHome,
			"AIDE_SESSION_CWD": projA,
		}, since); err != nil || id != "" {
			t.Fatalf("2 ambiguous unclaimed sessions = (%q, %v), want (\"\", nil)", id, err)
		}

		if id, err := d.Resume.DiscoverSessionID(context.Background(), map[string]string{
			"CODEX_HOME":               codexHome,
			"AIDE_SESSION_CWD":         projA,
			"AIDE_EXCLUDE_SESSION_IDS": "codex-late",
		}, since); err != nil || id != "codex-early" {
			t.Fatalf("after excluding sibling = (%q, %v), want (codex-early, nil)", id, err)
		}

		snap := d.Resume.SnapshotSessionIDs(context.Background(), map[string]string{"CODEX_HOME": codexHome})
		if !slices.Contains(snap, "codex-early") || !slices.Contains(snap, "codex-late") {
			t.Fatalf("SnapshotSessionIDs = %v, missing expected IDs", snap)
		}
	})
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestHandoffArgs_All12Harnesses(t *testing.T) {
	const handoffPath = "/tmp/aide-123/handoff-abc.md"
	const src = "claude"

	tests := []struct {
		name        string
		wantPassive bool
		wantNil     bool
		wantPrefix  []string // exact match when wantPassive, or prefix before prompt text
	}{
		{"claude", true, false, []string{"--append-system-prompt-file", handoffPath}},
		{"pi", true, false, []string{"--append-system-prompt", handoffPath}},
		{"omp", true, false, []string{"--append-system-prompt", handoffPath}},
		{"aider", true, false, []string{"--read", handoffPath}},
		{"opencode", false, false, []string{"--prompt"}},
		{"agy", false, false, []string{"-i"}},
		{"gemini", false, false, []string{"-i"}},
		{"copilot", false, false, []string{"-i"}},
		{"codex", false, false, nil},
		{"goose", false, true, nil},
		{"amp", false, true, nil},
		{"cursor-agent", false, true, nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d, ok := Lookup(tc.name)
			if !ok {
				t.Fatalf("Lookup(%q) failed", tc.name)
			}
			if d.HandoffPassive != tc.wantPassive {
				t.Fatalf("HandoffPassive = %v, want %v", d.HandoffPassive, tc.wantPassive)
			}
			if tc.wantNil {
				if d.HandoffArgs != nil {
					t.Fatalf("expected nil HandoffArgs for %q", tc.name)
				}
				return
			}
			if d.HandoffArgs == nil {
				t.Fatalf("expected non-nil HandoffArgs for %q", tc.name)
			}
			args := d.HandoffArgs(handoffPath, src)
			if tc.wantPassive {
				if !slices.Equal(args, tc.wantPrefix) {
					t.Fatalf("HandoffArgs = %v, want %v", args, tc.wantPrefix)
				}
				return
			}
			if len(args) != len(tc.wantPrefix)+1 {
				t.Fatalf("HandoffArgs len = %d (%v), want %d", len(args), args, len(tc.wantPrefix)+1)
			}
			if !slices.Equal(args[:len(tc.wantPrefix)], tc.wantPrefix) {
				t.Fatalf("HandoffArgs prefix = %v, want %v", args[:len(tc.wantPrefix)], tc.wantPrefix)
			}
			prompt := args[len(args)-1]
			if !containsAll(prompt, handoffPath, src, "without running any tools") {
				t.Fatalf("prompt %q missing expected path/source/passive guard", prompt)
			}
		})
	}
}

func TestStripConflictingArgs_PromptAndInteractiveShortI(t *testing.T) {
	opencode, _ := Lookup("opencode")
	agy, _ := Lookup("agy")
	gemini, _ := Lookup("gemini")
	copilot, _ := Lookup("copilot")
	codex, _ := Lookup("codex")

	if got := opencode.Resume.StripConflictingArgs([]string{"--standalone", "--prompt", "hello world", "--model", "x"}); !slices.Equal(got, []string{"--standalone", "--model", "x"}) {
		t.Errorf("opencode --prompt strip = %v", got)
	}
	for _, tc := range []struct {
		name string
		d    Descriptor
	}{
		{"agy", agy},
		{"gemini", gemini},
		{"copilot", copilot},
	} {
		got := tc.d.Resume.StripConflictingArgs([]string{"-i", "initial prompt", "--model", "m"})
		if !slices.Equal(got, []string{"--model", "m"}) {
			t.Errorf("%s -i strip = %v, want [--model m]", tc.name, got)
		}
	}
	// Codex preserves -i <image>.
	if got := codex.Resume.StripConflictingArgs([]string{"-i", "shot.png", "--model", "o3"}); !slices.Equal(got, []string{"-i", "shot.png", "--model", "o3"}) {
		t.Errorf("codex -i preserved = %v, want [-i shot.png --model o3]", got)
	}
}

func TestSessionDirHelpers(t *testing.T) {
	env := map[string]string{
		"HOME":                "/home/u",
		"CLAUDE_CONFIG_DIR":   "/home/u/.claude-work",
		"CODEX_HOME":          "/home/u/.codex-work",
		"PI_CODING_AGENT_DIR": "/home/u/.pi-work",
		"GEMINI_HOME":         "/home/u/.gemini-work",
	}
	if got := ClaudeConfigDir(env); got != "/home/u/.claude-work" {
		t.Errorf("ClaudeConfigDir = %q", got)
	}
	if got := CodexSessionsDir(env); got != "/home/u/.codex-work/sessions" {
		t.Errorf("CodexSessionsDir = %q", got)
	}
	if got := PiSessionsDir(env); got != "/home/u/.pi-work/sessions" {
		t.Errorf("PiSessionsDir = %q", got)
	}
	if got := OMPSessionsDir(map[string]string{"HOME": "/home/u"}); got != "/home/u/.omp/agent/sessions" {
		t.Errorf("OMPSessionsDir default = %q", got)
	}
	if got := GeminiTmpDir(env); got != "/home/u/.gemini-work/tmp" {
		t.Errorf("GeminiTmpDir = %q", got)
	}
	if got := AgyBrainDir(env); got != "/home/u/.gemini/antigravity-cli/brain" {
		t.Errorf("AgyBrainDir = %q", got)
	}
	if got := AgyLogDir(env); got != "/home/u/.gemini/antigravity-cli/log" {
		t.Errorf("AgyLogDir = %q", got)
	}
	if isValidSessionToken(".") || isValidSessionToken("..") || isValidSessionToken("../x") {
		t.Errorf("isValidSessionToken should reject dot segments")
	}
}

func TestAgyProcessSessionTrackingAndHistoryFallback(t *testing.T) {
	t.Parallel()
	agy, ok := Lookup("agy")
	if !ok {
		t.Fatal("agy descriptor missing")
	}
	if !agy.Resume.HasProcessTracking() {
		t.Fatal("agy should support PID-bound process session tracking")
	}

	home := t.TempDir()
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "log")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}

	const (
		convOld      = "97a14e90-40d2-498d-84a2-53c04c759f7e"
		convSubagent = "2b70ea05-491f-477b-a05e-c3af528ed196"
		convResumed  = "f67e61ce-44ef-4afc-b55e-5f999bc16a27"
		convOtherTab = "d1c12a68-eb8c-4af1-8e82-165b5b4fabd2"
	)

	// Sibling pane log with prefix-colliding PID 46010 vs 4601.
	otherLog := "I1201 22:36:25.942888 83 server.go:2812] Starting language server process with pid 46010\n" +
		"I1201 22:36:26.420926 106 conversation_manager.go:1282] Streaming conversation " + convOtherTab + "\n"
	if err := os.WriteFile(filepath.Join(logDir, "cli-20261201_223625.log"), []byte(otherLog), 0o600); err != nil {
		t.Fatal(err)
	}

	// Target pane log (pid 4601): initial conv -> subagent stream (ignored) -> /resume to convResumed.
	myLog := "I1201 22:37:28.997968 66 server.go:2812] Starting language server process with pid 4601\n" +
		"I1201 22:37:29.378266 107 conversation_manager.go:1282] Streaming conversation " + convOld + "\n" +
		"I1201 22:37:30.000000 107 server.go:1287] Starting conversation update stream for " + convSubagent + "\n" +
		"I1201 22:37:34.262292 2738 conversation_manager.go:1282] Streaming conversation " + convResumed + "\n"
	if err := os.WriteFile(filepath.Join(logDir, "cli-20261201_223728.log"), []byte(myLog), 0o600); err != nil {
		t.Fatal(err)
	}

	// Symlink escape in log dir must be ignored.
	outside := filepath.Join(t.TempDir(), "evil.log")
	_ = os.WriteFile(outside, []byte("Starting language server process with pid 9999\nStreaming conversation "+convOtherTab+"\n"), 0o600)
	_ = os.Symlink(outside, filepath.Join(logDir, "cli-20261201_223900.log"))

	env := map[string]string{"HOME": home}
	since := time.Now().Add(-10 * time.Second)
	if got := agy.Resume.TrackProcessSessionID(context.Background(), env, 4601, since); got != convResumed {
		t.Fatalf("TrackProcessSessionID(4601) = %q, want %q", got, convResumed)
	}
	if got := agy.Resume.TrackProcessSessionID(context.Background(), env, 46010, since); got != convOtherTab {
		t.Fatalf("TrackProcessSessionID(46010) = %q, want %q", got, convOtherTab)
	}
	if got := agy.Resume.TrackProcessSessionID(context.Background(), env, 9999, since); got != "" {
		t.Fatalf("symlinked log should be ignored, got %q", got)
	}

	// History.jsonl fallback when PID log isn't matched.
	workDir := filepath.Join(home, "repo")
	nowMS := time.Now().UnixMilli()
	hist := `{"display":"hi","timestamp":` + strconv.FormatInt(nowMS, 10) + `,"workspace":` + strconv.Quote(workDir) + `,"conversationId":""}` + "\n" +
		`{"display":"next","timestamp":` + strconv.FormatInt(nowMS+100, 10) + `,"workspace":` + strconv.Quote(workDir) + `,"conversationId":"` + convResumed + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(home, ".gemini", "antigravity-cli", "history.jsonl"), []byte(hist), 0o600); err != nil {
		t.Fatal(err)
	}
	discEnv := map[string]string{"HOME": home, "AIDE_SESSION_CWD": workDir}
	if got, err := agy.Resume.DiscoverSessionID(context.Background(), discEnv, since); err != nil || got != convResumed {
		t.Fatalf("DiscoverSessionID(history fallback) = (%q, %v), want (%q, nil)", got, err, convResumed)
	}

	// Ambiguous history (2 distinct IDs in same workspace) returns "".
	hist2 := hist + `{"display":"other","timestamp":` + strconv.FormatInt(nowMS+200, 10) + `,"workspace":` + strconv.Quote(workDir) + `,"conversationId":"` + convOtherTab + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(home, ".gemini", "antigravity-cli", "history.jsonl"), []byte(hist2), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := agy.Resume.DiscoverSessionID(context.Background(), discEnv, since); err != nil || got != "" {
		t.Fatalf("DiscoverSessionID(ambiguous history) = (%q, %v), want (\"\", nil)", got, err)
	}

	// Preserve user-supplied --log-file across StripConflictingArgs.
	if got := agy.Resume.StripConflictingArgs([]string{"--log-file", "/tmp/custom.log", "--conversation", convOld}); !slices.Equal(got, []string{"--log-file", "/tmp/custom.log"}) {
		t.Errorf("agy StripConflictingArgs = %v, want [--log-file /tmp/custom.log]", got)
	}
}

func TestExtractLogFileArg(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		args      []string
		wantPath  string
		wantFound bool
	}{
		{name: "absent", args: []string{"--model", "x"}, wantPath: "", wantFound: false},
		{name: "separate flag", args: []string{"--log-file", "/tmp/a.log", "--model", "x"}, wantPath: "/tmp/a.log", wantFound: true},
		{name: "equals flag", args: []string{"--log-file=/tmp/b.log"}, wantPath: "/tmp/b.log", wantFound: true},
		{name: "repeated last wins", args: []string{"--log-file", "/tmp/first.log", "--log-file=/tmp/second.log", "--log-file", "/tmp/third.log"}, wantPath: "/tmp/third.log", wantFound: true},
		{name: "stops at double dash", args: []string{"--model", "x", "--", "--log-file", "/tmp/ignored.log"}, wantPath: "", wantFound: false},
		{name: "flag before double dash kept", args: []string{"--log-file=/tmp/kept.log", "--", "--log-file=/tmp/ignored.log"}, wantPath: "/tmp/kept.log", wantFound: true},
		{name: "empty equals value", args: []string{"--log-file="}, wantPath: "", wantFound: true},
		{name: "trailing flag without value", args: []string{"--log-file", "/tmp/prev.log", "--log-file"}, wantPath: "", wantFound: true},
		{name: "value of preceding -i flag ignored", args: []string{"-i", "--log-file=/tmp/not-a-log"}, wantPath: "", wantFound: false},
		{name: "value of preceding --prompt flag ignored", args: []string{"--prompt", "--log-file"}, wantPath: "", wantFound: false},
		{name: "real --log-file after value flag still found", args: []string{"-i", "hello", "--log-file", "/tmp/real.log"}, wantPath: "/tmp/real.log", wantFound: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotPath, gotFound := ExtractLogFileArg(tc.args)
			if gotPath != tc.wantPath || gotFound != tc.wantFound {
				t.Errorf("ExtractLogFileArg(%v) = (%q, %v), want (%q, %v)", tc.args, gotPath, gotFound, tc.wantPath, tc.wantFound)
			}
		})
	}
}

func TestPrepareAgyLogFile(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), "home")
	cwd := filepath.Join(t.TempDir(), "repo")
	fixedNow := time.Date(2026, 12, 22, 8, 47, 8, 0, time.UTC)

	t.Run("managed unique paths across session pid generation", func(t *testing.T) {
		orig := []string{"--model", "pro"}
		origCopy := slices.Clone(orig)

		a1, p1, m1 := PrepareAgyLogFile(home, cwd, "AIDE-1234-abcd", 101, 1, fixedNow, orig)
		a2, p2, m2 := PrepareAgyLogFile(home, cwd, "AIDE-1234-abcd", 101, 2, fixedNow, orig)
		a3, p3, m3 := PrepareAgyLogFile(home, cwd, "AIDE-1234-abcd", 102, 1, fixedNow, orig)
		a4, p4, m4 := PrepareAgyLogFile(home, cwd, "ZZZZ-9999-xxxx", 101, 1, fixedNow, orig)

		if !slices.Equal(orig, origCopy) {
			t.Fatalf("input args mutated: %v -> %v", origCopy, orig)
		}
		for i, managed := range []bool{m1, m2, m3, m4} {
			if !managed {
				t.Fatalf("case %d: managed = false, want true", i+1)
			}
		}
		wantDir := filepath.Join(home, ".gemini", "antigravity-cli", "log")
		wantP1 := filepath.Join(wantDir, "cli-20261222_084708-aide1234-p101-g1.log")
		if p1 != wantP1 {
			t.Fatalf("p1 = %q, want %q", p1, wantP1)
		}
		if !slices.Equal(a1, []string{"--log-file", p1, "--model", "pro"}) {
			t.Fatalf("a1 = %v", a1)
		}
		if p1 == p2 || p1 == p3 || p1 == p4 || p2 == p3 || p2 == p4 || p3 == p4 {
			t.Fatalf("expected all generated log paths to be unique: %q %q %q %q", p1, p2, p3, p4)
		}
		_ = a2
		_ = a3
		_ = a4
	})

	t.Run("empty session id generates 8 hex char random token", func(t *testing.T) {
		_, p1, m1 := PrepareAgyLogFile(home, cwd, "---", 0, 0, time.Time{}, nil)
		if !m1 {
			t.Fatal("expected managed=true")
		}
		base := filepath.Base(p1)
		re := regexp.MustCompile(`^cli-\d{8}_\d{6}-[0-9a-f]{8}-p\d+-g1\.log$`)
		if !re.MatchString(base) {
			t.Fatalf("unexpected generated filename %q", base)
		}
	})

	t.Run("user log file preserved and expanded", func(t *testing.T) {
		tildeArgs := []string{"--log-file", "~/logs/../logs/agy.log"}
		gotArgs, gotPath, managed := PrepareAgyLogFile(home, cwd, "sess", 1, 1, fixedNow, tildeArgs)
		wantTilde := filepath.Join(home, "logs", "agy.log")
		if managed || gotPath != wantTilde || !slices.Equal(gotArgs, tildeArgs) {
			t.Fatalf("tilde: got (%v, %q, %v), want path %q managed=false", gotArgs, gotPath, managed, wantTilde)
		}

		relArgs := []string{"--log-file=sub/../out.log"}
		gotArgs, gotPath, managed = PrepareAgyLogFile(home, cwd, "sess", 1, 1, fixedNow, relArgs)
		wantRel := filepath.Join(cwd, "out.log")
		if managed || gotPath != wantRel || !slices.Equal(gotArgs, relArgs) {
			t.Fatalf("relative: got (%v, %q, %v), want path %q managed=false", gotArgs, gotPath, managed, wantRel)
		}

		emptyArgs := []string{"--log-file="}
		gotArgs, gotPath, managed = PrepareAgyLogFile(home, cwd, "sess", 1, 1, fixedNow, emptyArgs)
		if managed || gotPath != "" || !slices.Equal(gotArgs, emptyArgs) {
			t.Fatalf("empty: got (%v, %q, %v), want empty path managed=false", gotArgs, gotPath, managed)
		}

		noHomeTilde := []string{"--log-file", "~/agy.log"}
		gotArgs, gotPath, managed = PrepareAgyLogFile("", cwd, "sess", 1, 1, fixedNow, noHomeTilde)
		if managed || gotPath != "" || !slices.Equal(gotArgs, noHomeTilde) {
			t.Fatalf("tilde without home: got (%v, %q, %v), want empty path managed=false", gotArgs, gotPath, managed)
		}
	})

	t.Run("subcommands skipped", func(t *testing.T) {
		for _, sub := range []string{
			"acp", "agent", "agents", "agentview", "changelog", "conversations",
			"help", "install", "login", "logout", "mcp", "mic-serve", "models",
			"plugin", "plugins", "remote-control", "server", "update", "usage",
		} {
			args := []string{sub, "--verbose"}
			gotArgs, gotPath, managed := PrepareAgyLogFile(home, cwd, "sess", 1, 1, fixedNow, args)
			if managed || gotPath != "" || !slices.Equal(gotArgs, args) {
				t.Errorf("subcommand %q: got (%v, %q, %v), want unchanged", sub, gotArgs, gotPath, managed)
			}
		}
		for _, args := range [][]string{
			{"--dangerously-skip-permissions", "models"},
			{"--model", "pro", "login"},
			{"--model=pro", "mcp"},
			{"--log-level", "debug", "usage"},
		} {
			gotArgs, gotPath, managed := PrepareAgyLogFile(home, cwd, "sess", 1, 1, fixedNow, args)
			if managed || gotPath != "" || !slices.Equal(gotArgs, args) {
				t.Errorf("subcommand after flags %v: got (%v, %q, %v), want unchanged", args, gotArgs, gotPath, managed)
			}
		}
		// Value of value-taking flag matching a subcommand name must NOT skip injection.
		promptArgs := []string{"--prompt", "login"}
		_, gotPath, managed := PrepareAgyLogFile(home, cwd, "sess", 1, 1, fixedNow, promptArgs)
		if !managed || gotPath == "" {
			t.Errorf("flag value 'login' falsely treated as subcommand: path=%q managed=%v", gotPath, managed)
		}
		// Token after "--" matching a subcommand name must NOT skip injection.
		ddArgs := []string{"--", "models"}
		_, gotPath, managed = PrepareAgyLogFile(home, cwd, "sess", 1, 1, fixedNow, ddArgs)
		if !managed || gotPath == "" {
			t.Errorf("token after '--' falsely treated as subcommand: path=%q managed=%v", gotPath, managed)
		}
	})
}

func TestPrepareAgyLogFile_EmptyHomeReturnsUnchanged(t *testing.T) {
	t.Setenv("HOME", "/ambient/home")
	args := []string{"--model", "pro"}
	now := time.Date(2026, 12, 22, 8, 47, 8, 0, time.UTC)
	for _, badHome := range []string{"", "   ", "relative/home"} {
		gotArgs, gotPath, managed := PrepareAgyLogFile(badHome, "/repo", "sess", 1, 1, now, args)
		if managed || gotPath != "" || !slices.Equal(gotArgs, args) {
			t.Errorf("homeDir=%q: got (%v, %q, %v), want unchanged with empty path and managed=false", badHome, gotArgs, gotPath, managed)
		}
	}
}

func TestEnsureSafeAgyLogDir_AndSymlinkRejection(t *testing.T) {
	t.Parallel()

	t.Run("creates nested dirs with 0700", func(t *testing.T) {
		home := t.TempDir()
		got, err := EnsureSafeAgyLogDir(home)
		if err != nil {
			t.Fatalf("EnsureSafeAgyLogDir: %v", err)
		}
		want := filepath.Join(home, ".gemini", "antigravity-cli", "log")
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		for _, rel := range []string{
			".gemini",
			filepath.Join(".gemini", "antigravity-cli"),
			filepath.Join(".gemini", "antigravity-cli", "log"),
		} {
			info, serr := os.Lstat(filepath.Join(home, rel))
			if serr != nil {
				t.Fatalf("Lstat(%q): %v", rel, serr)
			}
			if !info.IsDir() || info.Mode().Perm() != 0o700 {
				t.Errorf("%q mode = %v, want dir 0700", rel, info.Mode())
			}
		}
		// Idempotent on second call.
		if _, err := EnsureSafeAgyLogDir(home); err != nil {
			t.Fatalf("second EnsureSafeAgyLogDir: %v", err)
		}
		// CheckSafeAgyLogDir succeeds on existing real dirs and missing dirs without creating them.
		if err := CheckSafeAgyLogDir(home); err != nil {
			t.Fatalf("CheckSafeAgyLogDir(existing): %v", err)
		}
		fresh := t.TempDir()
		if err := CheckSafeAgyLogDir(fresh); err != nil {
			t.Fatalf("CheckSafeAgyLogDir(missing): %v", err)
		}
		if _, err := os.Lstat(filepath.Join(fresh, ".gemini")); !os.IsNotExist(err) {
			t.Fatal("CheckSafeAgyLogDir created .gemini")
		}
	})

	t.Run("rejects empty and relative homeDir", func(t *testing.T) {
		for _, bad := range []string{"", "   ", "relative/home"} {
			if _, err := EnsureSafeAgyLogDir(bad); err == nil {
				t.Errorf("EnsureSafeAgyLogDir(%q) = nil, want error", bad)
			}
			if err := CheckSafeAgyLogDir(bad); err == nil {
				t.Errorf("CheckSafeAgyLogDir(%q) = nil, want error", bad)
			}
		}
	})

	t.Run("fails closed when any component is a symlink", func(t *testing.T) {
		// Case 1: .gemini is a symlink.
		home1 := t.TempDir()
		outside1 := t.TempDir()
		if err := os.Symlink(outside1, filepath.Join(home1, ".gemini")); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsureSafeAgyLogDir(home1); err == nil {
			t.Error("expected error when .gemini is a symlink")
		}
		if err := CheckSafeAgyLogDir(home1); err == nil {
			t.Error("expected CheckSafeAgyLogDir error when .gemini is a symlink")
		}
		if _, err := os.Lstat(filepath.Join(outside1, "antigravity-cli")); !os.IsNotExist(err) {
			t.Error("EnsureSafeAgyLogDir created antigravity-cli through symlinked .gemini")
		}

		// Case 2: .gemini/antigravity-cli is a symlink.
		home2 := t.TempDir()
		outside2 := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home2, ".gemini"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside2, filepath.Join(home2, ".gemini", "antigravity-cli")); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsureSafeAgyLogDir(home2); err == nil {
			t.Error("expected error when .gemini/antigravity-cli is a symlink")
		}
		if err := CheckSafeAgyLogDir(home2); err == nil {
			t.Error("expected CheckSafeAgyLogDir error when .gemini/antigravity-cli is a symlink")
		}
		if _, err := os.Lstat(filepath.Join(outside2, "log")); !os.IsNotExist(err) {
			t.Error("EnsureSafeAgyLogDir created log through symlinked antigravity-cli")
		}

		// Case 3: .gemini/antigravity-cli/log is a symlink.
		home3 := t.TempDir()
		outside3 := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home3, ".gemini", "antigravity-cli"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside3, filepath.Join(home3, ".gemini", "antigravity-cli", "log")); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsureSafeAgyLogDir(home3); err == nil {
			t.Error("expected error when .gemini/antigravity-cli/log is a symlink")
		}
		if err := CheckSafeAgyLogDir(home3); err == nil {
			t.Error("expected CheckSafeAgyLogDir error when .gemini/antigravity-cli/log is a symlink")
		}
	})

	t.Run("trackAgyProcessSessionID rejects symlinked agy log ancestor and user log parent", func(t *testing.T) {
		agy, ok := Lookup("agy")
		if !ok {
			t.Fatal("agy descriptor missing")
		}
		const convID = "44444444-5555-6666-7777-888888888888"
		since := time.Now().Add(-10 * time.Second)
		canonTemp := func(t *testing.T) string {
			t.Helper()
			dir := t.TempDir()
			resolved, err := filepath.EvalSymlinks(dir)
			if err != nil {
				t.Fatalf("EvalSymlinks(%q): %v", dir, err)
			}
			return resolved
		}

		// Positive control: canonicalized non-symlinked dir returns convID.
		cleanDir := canonTemp(t)
		cleanLog := filepath.Join(cleanDir, "clean.log")
		if err := os.WriteFile(cleanLog, []byte(
			"Starting language server process with pid 8181\n"+
				"Streaming conversation "+convID+"\n",
		), 0o600); err != nil {
			t.Fatal(err)
		}
		envClean := map[string]string{
			"HOME":               cleanDir,
			AgyTrackedLogFileEnv: cleanLog,
		}
		if got := agy.Resume.TrackProcessSessionID(context.Background(), envClean, 8181, since); got != convID {
			t.Fatalf("positive control returned %q, want %q", got, convID)
		}

		// Symlinked .gemini/antigravity-cli under HOME.
		home := canonTemp(t)
		outsideCLI := canonTemp(t)
		outsideLogDir := filepath.Join(outsideCLI, "log")
		if err := os.MkdirAll(outsideLogDir, 0o700); err != nil {
			t.Fatal(err)
		}
		logName := "cli-20261222_084708-test-p1-g1.log"
		if err := os.WriteFile(filepath.Join(outsideLogDir, logName), []byte(
			"Starting language server process with pid 8181\n"+
				"Streaming conversation "+convID+"\n",
		), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(home, ".gemini"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideCLI, filepath.Join(home, ".gemini", "antigravity-cli")); err != nil {
			t.Fatal(err)
		}
		envManaged := map[string]string{
			"HOME":               home,
			AgyTrackedLogFileEnv: filepath.Join(home, ".gemini", "antigravity-cli", "log", logName),
		}
		if got := agy.Resume.TrackProcessSessionID(context.Background(), envManaged, 8181, since); got != "" {
			t.Fatalf("symlinked .gemini/antigravity-cli returned %q, want empty", got)
		}
		// Fallback scan (no explicit log env) must also reject the symlinked ancestor.
		envFallback := map[string]string{"HOME": home}
		if got := agy.Resume.TrackProcessSessionID(context.Background(), envFallback, 8181, since); got != "" {
			t.Fatalf("fallback scan followed symlinked .gemini/antigravity-cli and returned %q", got)
		}

		// Symlinked parent dir for explicit user --log-file outside AgyLogDir.
		realDir := canonTemp(t)
		userLog := filepath.Join(realDir, "user.log")
		if err := os.WriteFile(userLog, []byte(
			"Starting language server process with pid 8181\n"+
				"Streaming conversation "+convID+"\n",
		), 0o600); err != nil {
			t.Fatal(err)
		}
		symParent := filepath.Join(canonTemp(t), "sym-parent")
		if err := os.Symlink(realDir, symParent); err != nil {
			t.Fatal(err)
		}
		envUser := map[string]string{
			"HOME":               canonTemp(t),
			AgyTrackedLogFileEnv: filepath.Join(symParent, "user.log"),
		}
		if got := agy.Resume.TrackProcessSessionID(context.Background(), envUser, 8181, since); got != "" {
			t.Fatalf("symlinked user log parent returned %q, want empty", got)
		}

		// Intra-$HOME symlink: ~/.gemini/antigravity-cli/log -> ../../.config/aide/secrets
		intraHome := canonTemp(t)
		secretsDir := filepath.Join(intraHome, ".config", "aide", "secrets")
		if err := os.MkdirAll(secretsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(secretsDir, logName), []byte(
			"Starting language server process with pid 8181\n"+
				"Streaming conversation "+convID+"\n",
		), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(intraHome, ".gemini", "antigravity-cli"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..", "..", ".config", "aide", "secrets"), filepath.Join(intraHome, ".gemini", "antigravity-cli", "log")); err != nil {
			t.Fatal(err)
		}
		envIntra := map[string]string{
			"HOME":               intraHome,
			AgyTrackedLogFileEnv: filepath.Join(intraHome, ".gemini", "antigravity-cli", "log", logName),
		}
		if got := agy.Resume.TrackProcessSessionID(context.Background(), envIntra, 8181, since); got != "" {
			t.Fatalf("intra-$HOME symlinked log dir returned %q, want empty", got)
		}
		// Fallback scan must also reject intra-$HOME symlinked log dir.
		if got := agy.Resume.TrackProcessSessionID(context.Background(), map[string]string{"HOME": intraHome}, 8181, since); got != "" {
			t.Fatalf("fallback scan followed intra-$HOME symlinked log dir and returned %q", got)
		}

		// Intermediate symlink: <dir>/logs/sub/agy.log where logs -> outside.
		outsideNested := canonTemp(t)
		subDir := filepath.Join(outsideNested, "sub")
		if err := os.MkdirAll(subDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(subDir, "agy.log"), []byte(
			"Starting language server process with pid 8181\n"+
				"Streaming conversation "+convID+"\n",
		), 0o600); err != nil {
			t.Fatal(err)
		}
		projDir := canonTemp(t)
		if err := os.Symlink(outsideNested, filepath.Join(projDir, "logs")); err != nil {
			t.Fatal(err)
		}
		envInter := map[string]string{
			"HOME":               canonTemp(t),
			AgyTrackedLogFileEnv: filepath.Join(projDir, "logs", "sub", "agy.log"),
		}
		if got := agy.Resume.TrackProcessSessionID(context.Background(), envInter, 8181, since); got != "" {
			t.Fatalf("intermediate symlinked user log dir returned %q, want empty", got)
		}
	})
}

func TestTrackAgyProcessSessionID_ExplicitLogFile(t *testing.T) {
	t.Parallel()
	agy, ok := Lookup("agy")
	if !ok {
		t.Fatal("agy descriptor missing")
	}

	home := t.TempDir()
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "log")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const (
		convExplicit = "11111111-2222-3333-4444-555555555555"
		convFallback = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	)

	// Decoy cli-*.log matching the same PID inside AgyLogDir; must NEVER be used when explicit log is set.
	decoy := filepath.Join(logDir, "cli-20261222_084708.log")
	if err := os.WriteFile(decoy, []byte(
		"Starting language server process with pid 7777\n"+
			"Streaming conversation "+convFallback+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}

	explicitDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	explicitPath := filepath.Join(explicitDir, "custom-name.txt")
	if err := os.WriteFile(explicitPath, []byte(
		"Starting language server process with pid 7777\n"+
			"Streaming conversation "+convExplicit+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	// Make explicit log older than since to confirm explicit mode does not filter by modTime.
	oldTime := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(explicitPath, oldTime, oldTime)

	since := time.Now().Add(-10 * time.Second)
	env := map[string]string{
		"HOME":               home,
		AgyTrackedLogFileEnv: explicitPath,
	}
	if got := agy.Resume.TrackProcessSessionID(context.Background(), env, 7777, since); got != convExplicit {
		t.Fatalf("explicit log tracking = %q, want %q", got, convExplicit)
	}

	// Missing explicit file must NOT fall back to decoy cli-*.log.
	envMissing := map[string]string{
		"HOME":               home,
		AgyTrackedLogFileEnv: filepath.Join(explicitDir, "missing.log"),
	}
	if got := agy.Resume.TrackProcessSessionID(context.Background(), envMissing, 7777, since); got != "" {
		t.Fatalf("missing explicit log fell back to %q, want empty", got)
	}

	// Relative explicit path must return "" without falling back.
	envRel := map[string]string{
		"HOME":               home,
		AgyTrackedLogFileEnv: "relative/agy.log",
	}
	if got := agy.Resume.TrackProcessSessionID(context.Background(), envRel, 7777, since); got != "" {
		t.Fatalf("relative explicit log returned %q, want empty", got)
	}

	// Symlink explicit file must be ignored without falling back.
	symPath := filepath.Join(explicitDir, "link.log")
	if err := os.Symlink(explicitPath, symPath); err != nil {
		t.Fatal(err)
	}
	envSym := map[string]string{
		"HOME":               home,
		AgyTrackedLogFileEnv: symPath,
	}
	if got := agy.Resume.TrackProcessSessionID(context.Background(), envSym, 7777, since); got != "" {
		t.Fatalf("symlink explicit log returned %q, want empty", got)
	}

	// FIFO explicit file must be ignored without blocking or falling back.
	if runtime.GOOS != "windows" {
		if mkfifo, err := exec.LookPath("mkfifo"); err == nil {
			fifoPath := filepath.Join(explicitDir, "pipe.log")
			if err := exec.Command(mkfifo, fifoPath).Run(); err != nil {
				t.Fatalf("mkfifo: %v", err)
			}
			envFIFO := map[string]string{
				"HOME":               home,
				AgyTrackedLogFileEnv: fifoPath,
			}
			done := make(chan string, 1)
			go func() {
				done <- agy.Resume.TrackProcessSessionID(context.Background(), envFIFO, 7777, since)
			}()
			select {
			case got := <-done:
				if got != "" {
					t.Fatalf("FIFO explicit log returned %q, want empty", got)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("FIFO explicit log tracking blocked")
			}
		}
	}
}

func TestScanAgyLogForPID_ContaminationAndResume(t *testing.T) {
	t.Parallel()
	const (
		convInitial = "12345678-1111-2222-3333-444444444444"
		convResumed = "87654321-5555-6666-7777-888888888888"
	)

	tests := []struct {
		name        string
		content     string
		pid         string
		wantID      string
		wantMatched bool
	}{
		{
			name: "clean single process with /resume switch",
			content: "Starting language server process with pid 5001\n" +
				"Launching CLI mode\n" +
				"Starting CLI program\n" +
				"Resuming conversation " + convInitial + "\n" +
				"Streaming conversation " + convInitial + "\n" +
				"Streaming conversation " + convResumed + "\n",
			pid:         "5001",
			wantID:      convResumed,
			wantMatched: true,
		},
		{
			name: "duplicate PID header fails closed",
			content: "Starting language server process with pid 5001\n" +
				"Streaming conversation " + convInitial + "\n" +
				"Starting language server process with pid 5002\n" +
				"Streaming conversation " + convResumed + "\n",
			pid:         "5001",
			wantID:      "",
			wantMatched: true,
		},
		{
			name: "duplicate Starting CLI program fails closed",
			content: "Starting language server process with pid 5001\n" +
				"Starting CLI program\n" +
				"Streaming conversation " + convInitial + "\n" +
				"Starting CLI program\n" +
				"Streaming conversation " + convResumed + "\n",
			pid:         "5001",
			wantID:      "",
			wantMatched: true,
		},
		{
			name: "duplicate Resuming conversation fails closed (cli-20261222_084708 pattern)",
			content: "Starting language server process with pid 5001\n" +
				"Launching CLI mode\n" +
				"Starting CLI program\n" +
				"Resuming conversation " + convInitial + "\n" +
				"Streaming conversation " + convInitial + "\n" +
				"Resuming conversation " + convResumed + "\n" +
				"Streaming conversation " + convResumed + "\n",
			pid:         "5001",
			wantID:      "",
			wantMatched: true,
		},
		{
			name: "duplicate Launching CLI mode fails closed",
			content: "Starting language server process with pid 5001\n" +
				"Launching CLI mode\n" +
				"Streaming conversation " + convInitial + "\n" +
				"Launching CLI mode\n" +
				"Streaming conversation " + convResumed + "\n",
			pid:         "5001",
			wantID:      "",
			wantMatched: true,
		},
		{
			name: "duplicate marker on same line fails closed",
			content: "Starting language server process with pid 5001 Starting language server process with pid 5002\n" +
				"Streaming conversation " + convInitial + "\n",
			pid:         "5001",
			wantID:      "",
			wantMatched: true,
		},
		{
			name: "PID header after line 15 not matched",
			content: "l0\nl1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\nl11\nl12\nl13\nl14\nl15\n" +
				"Starting language server process with pid 5001\n" +
				"Streaming conversation " + convInitial + "\n",
			pid:         "5001",
			wantID:      "",
			wantMatched: false,
		},
	}

	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()

	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			name := "case-" + strconv.Itoa(i) + ".log"
			if err := os.WriteFile(filepath.Join(dir, name), []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			gotID, gotMatched := scanAgyLogForPID(context.Background(), root, name, tc.pid)
			if gotID != tc.wantID || gotMatched != tc.wantMatched {
				t.Fatalf("scanAgyLogForPID = (%q, %v), want (%q, %v)", gotID, gotMatched, tc.wantID, tc.wantMatched)
			}
		})
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if len(sub) == 0 {
			continue
		}
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

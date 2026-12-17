package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/testutil"
	"github.com/spf13/cobra"
)

func execDoctor(t *testing.T, args ...string) (map[string]any, error) {
	t.Helper()
	if _, set := os.LookupEnv("AIDE_SANDBOX"); !set {
		t.Setenv("AIDE_SANDBOX", "") // tests may themselves run inside an aide session
	}
	cmd := doctorCmd()
	output.RegisterFlag(cmd)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs(append([]string{"--format", "json"}, args...))
	err := cmd.Execute()
	var got map[string]any
	if jerr := json.Unmarshal(out.Bytes(), &got); jerr != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", jerr, out.String())
	}
	return got, err
}

func findingIDs(r map[string]any) map[string]bool {
	ids := map[string]bool{}
	list, _ := r["findings"].([]any)
	for _, f := range list {
		m, _ := f.(map[string]any)
		id, _ := m["id"].(string)
		ids[id] = true
	}
	return ids
}

func TestDoctor_GoldenReport(t *testing.T) {
	t.Setenv("AIDE_SANDBOX", "")
	selectionEnv(t, "agents:\n  claude: {binary: golden-claude}\ndefault_profile: work\n")
	cfgDir := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o750); err != nil {
		t.Fatal(err)
	}
	workYAML := `agent: claude
capabilities: [go]
sandbox:
  readable_extra: ["~/data"]
  writable_extra: ["~/out"]
  network:
    mode: outbound
    allow_ports: [443]
`
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte(workYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	fakeAgentBin(t, home, "golden-claude", "claude")
	for _, d := range []string{"data", "out", "go"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	got, err := execDoctor(t)
	if err != nil {
		t.Fatalf("doctor: %v", err)
	}
	if got["schema_version"] != float64(1) {
		t.Errorf("schema_version = %v, want 1", got["schema_version"])
	}
	delete(got, "aide_version")
	testutil.AssertGolden(t, "doctor_capabilities.json", testutil.NormalizeGolden(t, goldenJSON(t, got), map[string]string{home: "$HOME"}))
}

func TestDoctor_ConfigErrorExitsNonZero(t *testing.T) {
	selectionEnv(t, `
profiles:
  default: {agent: nobody}
  other: {agent: claude, match: [{path: /x}]}
agents:
  claude: {binary: claude}
default_profile: default
`)
	got, err := execDoctor(t)
	if err == nil {
		t.Fatal("doctor: want an error exit with an error finding")
	}
	if !findingIDs(got)["config.unknown-agent"] {
		t.Errorf("findings = %v, want config.unknown-agent", got["findings"])
	}
	counts, _ := got["counts"].(map[string]any)
	if counts["errors"] != float64(1) {
		t.Errorf("counts = %v", counts)
	}
}

func TestDoctor_BrokenConfigIsAFinding(t *testing.T) {
	selectionEnv(t, "profiles: [not, a, map\n")
	repo, _ := os.Getwd()
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := execDoctor(t)
	if err == nil {
		t.Fatal("doctor: want an error exit for a config that does not load")
	}
	if !findingIDs(got)["config.load-failed"] {
		t.Errorf("findings = %v, want config.load-failed", got["findings"])
	}
	dir, _ := got["directory"].(map[string]any)
	if dir["profile"] != "" || !slices.Contains(names(dir["detected_capabilities"]), "go") {
		t.Errorf("directory = %v, want no profile but the project's markers (go)", dir)
	}
}

func TestDoctor_InsideSandbox(t *testing.T) {
	selectionEnv(t, "profiles:\n  work: {agent: claude}\ndefault_profile: work\n")
	for value, want := range map[string]bool{"on": true, "off": false} {
		t.Setenv("AIDE_SANDBOX", value)
		got, _ := execDoctor(t)
		if got["inside_sandbox"] != want {
			t.Errorf("AIDE_SANDBOX=%s: inside_sandbox = %v, want %v", value, got["inside_sandbox"], want)
		}
	}
}

func TestDoctor_StaticFallbackNonTTYAndSandbox(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("AIDE_SANDBOX", "on")
	selectionEnv(t, `
profiles:
  default: {agent: nobody}
agents:
  claude: {binary: claude}
default_profile: default
`)

	cmd := doctorCmd()
	output.RegisterFlag(cmd)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--no-ui"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "doctor found 1 error(s)") {
		t.Fatalf("doctor static err = %v, want error count", err)
	}
	text := out.String()
	if strings.Contains(text, "\x1b[") {
		t.Fatalf("doctor static with NO_COLOR=1 emitted ANSI escape:\n%q", text)
	}
	for _, want := range []string{"Doctor", "1 error", "This directory", "nobody"} {
		if !strings.Contains(text, want) {
			t.Errorf("doctor static output missing %q:\n%s", want, text)
		}
	}
}

func TestDoctor_MockedTUIRunnerExitCode(t *testing.T) {
	t.Setenv("AIDE_SANDBOX", "")
	t.Setenv("CI", "")
	t.Setenv("TERM", "xterm-256color")
	selectionEnv(t, "agents:\n  claude: {binary: claude}\nprofiles:\n  work: {agent: claude}\ndefault_profile: work\n")

	origR, origW, origRun := isReaderFileTTY, isWriterFileTTY, runDoctorTUI
	t.Cleanup(func() {
		isReaderFileTTY = origR
		isWriterFileTTY = origW
		runDoctorTUI = origRun
	})
	isReaderFileTTY = func(io.Reader) bool { return true }
	isWriterFileTTY = func(io.Writer) bool { return true }

	t.Run("exits non-zero when final report has errors", func(t *testing.T) {
		runDoctorTUI = func(_ *cobra.Command, _ *selectionFlags, _ doctor.Report) (doctor.Report, error) {
			return doctor.NewReport("dev", nil, []doctor.Finding{{
				ID: "config.unknown-agent", Severity: doctor.SeverityError, Message: "bad agent",
			}}), nil
		}
		cmd := doctorCmd()
		output.RegisterFlag(cmd)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{})
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "doctor found 1 error(s)") {
			t.Fatalf("err = %v, want doctor found 1 error(s)", err)
		}
	})

	t.Run("exits zero when TUI fixed all errors", func(t *testing.T) {
		runDoctorTUI = func(_ *cobra.Command, _ *selectionFlags, _ doctor.Report) (doctor.Report, error) {
			return doctor.NewReport("dev", nil, nil), nil
		}
		cmd := doctorCmd()
		output.RegisterFlag(cmd)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("unexpected err after TUI fix: %v", err)
		}
	})
}

func TestFormatFixPrompt_SanitizesTerminalControls(t *testing.T) {
	f := doctor.Finding{
		Message:      "bad\t\x1b[31mmsg\x1b[0m\nspoof\x1b]52;c;evil\x07",
		Source:       "src\u009f.yaml",
		Layer:        "layer\u009b31m\r",
		WidensAccess: true,
		Fix: doctor.Fix{
			Argv:        []string{"aide", "trust", "/tmp/a\x1b[2Jb"},
			SideEffects: []string{"side\x1bP1$r\x1b\\effect\x7f"},
		},
	}
	var buf bytes.Buffer
	formatFixPrompt(&buf, f)
	got := buf.String()
	for _, seq := range []string{"\x1b", "\x07", "\r", "\x7f", "\u009f", "\u009b"} {
		if strings.Contains(got, seq) {
			t.Errorf("formatFixPrompt leaked control %q in output:\n%q", seq, got)
		}
	}
	for _, want := range []string{"bad [31mmsg[0mspoof", "src.yaml", "layer31m", "aide trust", "sideP1$r\\effect", "Apply? [y/N] "} {
		if !strings.Contains(got, want) {
			t.Errorf("formatFixPrompt missing %q in output:\n%q", want, got)
		}
	}
}

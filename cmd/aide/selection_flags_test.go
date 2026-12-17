package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/jskswamy/aide/internal/launcher"
	"github.com/jskswamy/aide/internal/osc"
	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/prefs"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/trust"
)

const selectionTestConfig = `
agents:
  claude: {binary: claude}
  pi: {binary: pi}
profiles:
  work:
    agent: claude
    gateways:
      anthropic: {preset: anthropic, store: work, key: anthropic_api_key}
      openai: {preset: openai, store: work, key: openai_api_key}
    gateway_choice:
      claude: anthropic
      codex: none
      omp: anthropic
      opencode: anthropic
      pi: anthropic
  personal:
    agent: pi
    config_dir_name: personal
default_profile: work
`

func writeSplitTestConfig(t *testing.T, configDir, configYAML string) {
	t.Helper()
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.RemoveAll(filepath.Join(configDir, "profiles"))
	_ = os.Remove(filepath.Join(configDir, "sandbox.yaml"))
	_ = os.Remove(filepath.Join(configDir, "provisioning.yaml"))
	_ = os.Remove(filepath.Join(configDir, "config.yaml"))

	var raw map[string]any
	if err := yaml.Unmarshal([]byte(configYAML), &raw); err == nil && raw != nil {
		if profs, ok := raw["profiles"].(map[string]any); ok {
			if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o755); err != nil {
				t.Fatal(err)
			}
			for name, val := range profs {
				b, err := yaml.Marshal(val)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(configDir, "profiles", name+".yaml"), b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			delete(raw, "profiles")
		}
		sbx := map[string]any{}
		for _, k := range []string{"capabilities", "sandboxes", "custom_guards", "guard_types", "never_allow", "never_allow_env", "scrub_env"} {
			if v, ok := raw[k]; ok {
				sbx[k] = v
				delete(raw, k)
			}
		}
		if len(sbx) > 0 {
			b, err := yaml.Marshal(sbx)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		prov := map[string]any{}
		for _, k := range []string{"plugins", "mcp_servers", "hooks"} {
			if v, ok := raw[k]; ok {
				prov[k] = v
				delete(raw, k)
			}
		}
		if len(prov) > 0 {
			b, err := yaml.Marshal(prov)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(configDir, "provisioning.yaml"), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if len(raw) > 0 {
			b, err := yaml.Marshal(raw)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(configYAML), 0o600); err != nil {
		t.Fatal(err)
	}
}

// selectionEnv isolates HOME and the config, writes configYAML and
// makes the working directory a git repository with an origin remote.
// It returns the preferences file path.
func selectionEnv(t *testing.T, configYAML string) string {
	t.Helper()
	dir := isolatedConfigDir(t)
	writeSplitTestConfig(t, filepath.Join(dir, "xdg", "aide"), configYAML)
	repo := filepath.Join(dir, "repo")
	for _, args := range [][]string{{"init", "-q", repo}, {"-C", repo, "remote", "add", "origin", "git@github.com:org/repo.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	t.Chdir(repo)
	return prefs.DefaultPath(dir)
}

func runSelectionJSON(t *testing.T, cmd *cobra.Command, args ...string) map[string]any {
	t.Helper()
	output.RegisterFlag(cmd)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{"--format", "json"}, args...))
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\noutput: %s", err, out.String())
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, out.String())
	}
	return got
}

func names(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, x := range list {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// choiceFor is the gateway choice which reports for harness h.
func choiceFor(got map[string]any, h string) any { return choiceField(got, h, "choice") }

func choiceSourceFor(got map[string]any, h string) any { return choiceField(got, h, "source") }

func choiceField(got map[string]any, h, field string) any {
	views, _ := got["gateway_choices"].([]any)
	for _, v := range views {
		if m, _ := v.(map[string]any); m["agent"] == h {
			return m[field]
		}
	}
	return nil
}

func TestWhich_ReportsSelectionSources(t *testing.T) {
	selectionEnv(t, selectionTestConfig)
	got := runSelectionJSON(t, whichCmd())
	if got["context_name"] != "work" || got["profile_source"] != "default" ||
		got["agent_source"] != "profile" || got["credential_source"] != "profile" {
		t.Errorf("sources = %v/%v/%v for %v", got["profile_source"], got["agent_source"], got["credential_source"], got["context_name"])
	}
	// The provider credentials are gateways: the default is Claude's choice.
	if c := choiceFor(got, "claude"); c != "anthropic" {
		t.Errorf("claude choice = %v, want anthropic", c)
	}
	if sel := names(got["credential_selection"]); len(sel) != 0 {
		t.Errorf("credential_selection = %v, want none", sel)
	}
}

func TestWhich_HonorsSavedPreferenceAndFlags(t *testing.T) {
	path := selectionEnv(t, selectionTestConfig)
	if err := prefs.Update(path, func(f *prefs.File) error {
		f.Set(prefs.Key{Profile: "work", Remote: "github.com/org/repo"},
			prefs.Preference{Harness: "pi", Gateway: map[string]string{"pi": "openai"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	got := runSelectionJSON(t, whichCmd())
	if got["agent_name"] != "pi" || got["agent_source"] != "preference" {
		t.Errorf("saved preference not applied: agent %v from %v", got["agent_name"], got["agent_source"])
	}
	if c, src := choiceFor(got, "pi"), choiceSourceFor(got, "pi"); c != "openai" || src != "repo" {
		t.Errorf("pi choice = %v from %v, want saved openai from repo", c, src)
	}

	// --gateway <gw> sets the gateway choice only.
	got = runSelectionJSON(t, whichCmd(), "--agent", "claude", "--gateway", "anthropic")
	if got["agent_name"] != "claude" || got["agent_source"] != "flag" {
		t.Errorf("flags did not win: agent %v from %v", got["agent_name"], got["agent_source"])
	}
	if c, src := choiceFor(got, "claude"), choiceSourceFor(got, "claude"); c != "anthropic" || src != "flag" {
		t.Errorf("claude choice = %v from %v, want anthropic from flag", c, src)
	}

	got = runSelectionJSON(t, whichCmd(), "--profile", "personal")
	if got["context_name"] != "personal" || got["profile_source"] != "flag" || got["agent_name"] != "pi" || got["agent_source"] != "profile" {
		t.Errorf("--profile personal: got %v from %v, agent %v from %v", got["context_name"], got["profile_source"], got["agent_name"], got["agent_source"])
	}
}

func TestStatus_ReportsSelectionSources(t *testing.T) {
	selectionEnv(t, selectionTestConfig)
	got := runSelectionJSON(t, statusCmd(), "--profile", "work", "--gateway", "none")
	if got["profile_source"] != "flag" || got["agent_source"] != "profile" || got["credential_source"] != "flag" {
		t.Errorf("sources = %v/%v/%v", got["profile_source"], got["agent_source"], got["credential_source"])
	}
	if _, ok := got["credential_selection"]; ok {
		t.Errorf("login selects no credentials, got %v", got["credential_selection"])
	}
}

func TestStatus_HumanSelectionLine(t *testing.T) {
	selectionEnv(t, selectionTestConfig)
	cmd := statusCmd()
	output.RegisterFlag(cmd)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--profile", "personal"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "profile from flag, agent from profile, credentials from profile") {
		t.Errorf("missing selection line:\n%s", out.String())
	}
}

func TestSelectionFlags_RejectUnknownAuth(t *testing.T) {
	selectionEnv(t, selectionTestConfig)
	cmd := whichCmd()
	cmd.SetArgs([]string{"--auth", "oauth"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "login") {
		t.Fatalf("error = %v, want --auth guidance", err)
	}
}

func TestPrompt_ShowsSavedHarness(t *testing.T) {
	path := selectionEnv(t, selectionTestConfig)
	if err := prefs.Update(path, func(f *prefs.File) error {
		f.Set(prefs.Key{Profile: "work", Remote: "github.com/org/repo"}, prefs.Preference{Harness: "pi"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got := runSelectionJSON(t, promptCmd())
	line, _ := got["line"].(string)
	if pi := launcher.ResolveAgentIcon("pi", nil); pi == "" || !strings.Contains(line, pi) {
		t.Errorf("prompt %q should show pi's icon %q", line, pi)
	}
}

// The prompt shows the harness a launch runs: a saved agents: alias,
// and never a saved harness a launch refuses (it falls back to the one
// the launch would otherwise use).
func TestPrompt_AgreesWithLaunchSelection(t *testing.T) {
	const cfgYAML = `
agents:
  claude: {binary: claude}
  work-claude: {binary: claude, icon: "W"}
profiles:
  work:
    agent: claude
default_profile: work
`
	claude := launcher.ResolveAgentIcon("claude", nil)
	for name, tc := range map[string]struct{ saved, want string }{
		"alias":   {saved: "work-claude", want: "W"},
		"refused": {saved: "aide-no-such-harness", want: claude},
	} {
		t.Run(name, func(t *testing.T) {
			path := selectionEnv(t, cfgYAML)
			if err := prefs.Update(path, func(f *prefs.File) error {
				f.Set(prefs.Key{Profile: "work", Remote: "github.com/org/repo"}, prefs.Preference{Harness: tc.saved})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			got := runSelectionJSON(t, promptCmd())
			if line, _ := got["line"].(string); tc.want == "" || !strings.Contains(line, tc.want) {
				t.Errorf("prompt %q should show icon %q", line, tc.want)
			}
		})
	}
}

func TestProfileScopedCommandsAcceptProfile(t *testing.T) {
	for name, cmd := range map[string]*cobra.Command{
		"cap list":          capListCmd(),
		"cap audit":         capAuditCmd(),
		"env list":          envListCmd(),
		"hook list":         hookListCmd(),
		"plugin list":       pluginListCmd(),
		"mcp list":          mcpListCmd(),
		"sandbox show":      sandboxShowCmd(),
		"sandbox test":      sandboxTestCmd(),
		"sync":              syncCmd(),
		"adopt":             adoptCmd(),
		"statusline":        statuslineCmd(),
		"statusline claude": statuslineAgentCmd("claude"),
	} {
		if cmd.Flags().Lookup("profile") == nil {
			t.Errorf("%s has no --profile", name)
		}
	}
}

func TestEnvList_ProfileSelectsLikeContext(t *testing.T) {
	selectionEnv(t, `
profiles:
  work: {agent: claude, env: {WORK_ONLY: "1"}}
  personal: {agent: claude, env: {PERSONAL_ONLY: "1"}}
default_profile: work
`)
	run := func(args ...string) (string, error) {
		cmd := envListCmd()
		output.RegisterFlag(cmd)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	out, err := run("--profile", "personal")
	if err != nil || !strings.Contains(out, "PERSONAL_ONLY") || strings.Contains(out, "WORK_ONLY") {
		t.Errorf("env list --profile personal: %v\n%s", err, out)
	}
	if _, err := run("--profile", "personal", "--context", "work"); err == nil {
		t.Error("--profile and --context naming different profiles should conflict")
	}
	if out, err := run("--profile", "personal", "--context", "personal"); err != nil {
		t.Errorf("agreeing --profile and --context: %v\n%s", err, out)
	}
}

// writeProjectConfig writes .aide.yaml into the working directory and,
// when trusted, trusts it in the default store.
func writeProjectConfig(t *testing.T, body string, trusted bool) {
	t.Helper()
	if err := os.WriteFile(".aide.yaml", []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if trusted {
		abs, _ := filepath.Abs(".aide.yaml")
		if err := trust.DefaultStore().Trust(abs, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWhichStatus_UntrustedProjectConfigContributesNothing(t *testing.T) {
	selectionEnv(t, strings.Replace(selectionTestConfig,
		"anthropic: {preset: anthropic, store: work, key: anthropic_api_key}",
		"anthropic: {preset: anthropic, store: work, key: anthropic_api_key, agents: [claude]}", 1))
	writeProjectConfig(t, "agent: pi\nprofile: personal\n", false)

	for name, cmd := range map[string]*cobra.Command{"which": whichCmd(), "status": statusCmd()} {
		got := runSelectionJSON(t, cmd)
		agent := got["agent_name"]
		if agent == nil {
			agent = got["agent"]
		}
		if agent != "claude" || got["agent_source"] != "profile" {
			t.Errorf("%s: agent %v from %v, want claude from profile as at launch", name, agent, got["agent_source"])
		}
		for _, key := range []string{"warnings", "notices"} {
			for _, w := range names(got[key]) {
				if strings.Contains(w, "personal") || strings.Contains(w, `"pi"`) {
					t.Errorf("%s: untrusted .aide.yaml produced %s %q", name, key, w)
				}
			}
		}
	}

	// anthropic serves only claude: judged against the untrusted pi it
	// would be refused.
	if out, err := runProject(t, "set", "--gateway", "anthropic", "--agent", "claude"); err != nil {
		t.Errorf("project set judged against the untrusted agent: %v\n%s", err, out)
	}
}

func TestWhichStatus_ReportNotices(t *testing.T) {
	path := selectionEnv(t, selectionTestConfig)
	if err := prefs.Update(path, func(f *prefs.File) error {
		f.Set(prefs.Key{Profile: "work", Remote: "github.com/org/repo"}, prefs.Preference{Harness: "claude"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	writeProjectConfig(t, "agent: pi\nprofile: personal\n", true)

	which := runSelectionJSON(t, whichCmd())
	status := runSelectionJSON(t, statusCmd())
	for name, list := range map[string][]string{"which warnings": names(which["warnings"]), "status notices": names(status["notices"])} {
		joined := strings.Join(list, "\n")
		if !strings.Contains(joined, "--profile personal") {
			t.Errorf("%s lack the profile notice:\n%s", name, joined)
		}
		if !strings.Contains(joined, `harness "claude" saved`) {
			t.Errorf("%s lack the saved-harness notice:\n%s", name, joined)
		}
	}
}

// Every command that takes --context also takes --profile, and
// --context is hidden as the deprecated alias.
func TestContextFlagIsDeprecatedAliasEverywhere(t *testing.T) {
	n := 0
	walkCommands(buildTestRoot(), func(c *cobra.Command) {
		ctx := c.Flags().Lookup("context")
		if ctx == nil {
			return
		}
		n++
		if c.Flags().Lookup("profile") == nil {
			t.Errorf("%s has --context but no --profile", c.CommandPath())
		}
		if !ctx.Hidden {
			t.Errorf("%s: --context is not hidden", c.CommandPath())
		}
	})
	if n == 0 {
		t.Fatal("no command has --context; the walk found nothing")
	}
}

func TestContextFlagPrintsDeprecationOnStderr(t *testing.T) {
	selectionEnv(t, `
profiles:
  work: {agent: claude, env: {WORK_ONLY: "1"}}
default_profile: work
`)
	cmd := envListCmd()
	output.RegisterFlag(cmd)
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs([]string{"--context", "work", "--format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "--context is deprecated; use --profile") {
		t.Errorf("stderr = %q", errOut.String())
	}
	var v any
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		t.Errorf("stdout is not JSON: %v\n%s", err, out.String())
	}
}

// which/status/validate succeed cleanly when profiles omit config_dir_name
// because each profile defaults to its own isolated directory.
func TestWhichStatusValidate_ProfilesDefaultToIsolatedDirs(t *testing.T) {
	selectionEnv(t, `
profiles:
  work: {agent: claude}
  personal: {agent: claude}
default_profile: work
`)
	for name, cmd := range map[string]*cobra.Command{"which": whichCmd(), "status": statusCmd()} {
		got := runSelectionJSON(t, cmd)
		for _, key := range []string{"warnings", "notices"} {
			for _, w := range names(got[key]) {
				if strings.Contains(w, "launch would fail") {
					t.Errorf("%s: unexpected launch failure notice in %v", name, got)
				}
			}
		}
	}

	cmd := validateCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(nil)
	if err := cmd.Execute(); err != nil {
		t.Errorf("validate: err = %v, want nil\n%s", err, out.String())
	}
}

// sandbox show/test resolve the harness as a launch does: the saved
// repository harness wins over the profile's agent, and the profile
// env carries that harness's config dir.
func TestSandboxSelection_AppliesSavedHarness(t *testing.T) {
	path := selectionEnv(t, strings.Replace(selectionTestConfig, "  work:\n    agent: claude\n",
		"  work:\n    agent: claude\n    config_dir_name: work\n", 1))
	if err := prefs.Update(path, func(f *prefs.File) error {
		f.Set(prefs.Key{Profile: "work", Remote: "github.com/org/repo"}, prefs.Preference{Harness: "pi"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cmd := sandboxTestCmd()
	env, err := cmdEnv(cmd)
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	rc, err := sandboxSelection(cmd, env.Config(), env.CWD(), home, "")
	if err != nil {
		t.Fatal(err)
	}
	if rc.Context.Agent != "pi" {
		t.Errorf("agent = %q, want the saved pi", rc.Context.Agent)
	}
	if got := rc.Context.Env["PI_CODING_AGENT_DIR"]; got != filepath.Join(home, ".pi-work") {
		t.Errorf("PI_CODING_AGENT_DIR = %q, want ~/.pi-work", got)
	}
	if _, ok := rc.Context.Env["CLAUDE_CONFIG_DIR"]; ok {
		t.Errorf("profile env still carries CLAUDE_CONFIG_DIR: %v", rc.Context.Env)
	}
}

// Provisioning commands act on the profile's own agent; when the
// repository saved another harness they say so on stderr.
func TestProvisioningCommands_NoteSavedHarness(t *testing.T) {
	path := selectionEnv(t, selectionTestConfig)
	if err := prefs.Update(path, func(f *prefs.File) error {
		f.Set(prefs.Key{Profile: "work", Remote: "github.com/org/repo"}, prefs.Preference{Harness: "pi"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for name, cmd := range map[string]*cobra.Command{"mcp list": mcpListCmd(), "hook list": hookListCmd()} {
		var out, errOut bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetArgs(nil)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, errOut.String())
		}
		if !strings.Contains(errOut.String(), `saved harness is "pi"`) || !strings.Contains(errOut.String(), `"claude"`) {
			t.Errorf("%s: no saved-harness note on stderr:\n%s", name, errOut.String())
		}
		if strings.Contains(out.String(), "saved harness") {
			t.Errorf("%s: note went to stdout", name)
		}
	}
}

func TestGatewayOSC7577RoundTrip(t *testing.T) {
	selectionEnv(t, selectionTestConfig)
	root := buildRootCmd(nil)
	if err := root.ParseFlags([]string{"--profile", "work", "--gateway", "anthropic"}); err != nil {
		t.Fatalf("initial ParseFlags: %v", err)
	}
	gwVal, err := root.Flags().GetString("gateway")
	if err != nil || gwVal != "anthropic" {
		t.Fatalf("initial --gateway = (%q, %v), want anthropic", gwVal, err)
	}
	// Simulate Launcher.buildKeptCLIArgs + BuildKeptAideArgv + FormatOuter7577 round-trip.
	kept := []string{"--profile", "work", "--gateway", gwVal}
	st := session.State{AideSessionID: "bf5bfa3f-62e6-4e00-908d-164a58f2d906"}
	emittedArgv := sessionhost.BuildKeptAideArgv(st, kept)
	frame := osc.FormatOuter7577("outer-secret-token", 1234, 1700000000, emittedArgv, "/tmp/repo", false)
	payload := strings.TrimSuffix(strings.TrimPrefix(frame, "\x1b]7577;"), "\x1b\\")
	body, macHex, hasMAC := strings.Cut(payload, ":mac=")
	if !hasMAC || !osc.Verify7577(body, macHex, "outer-secret-token") {
		t.Fatalf("Verify7577(%q) failed", frame)
	}
	var parsedArgv []string
	for _, field := range strings.Split(body, ":") {
		if raw, ok := strings.CutPrefix(field, "argv="); ok {
			for _, enc := range strings.Split(raw, ",") {
				dec, err := base64.RawURLEncoding.DecodeString(enc)
				if err != nil {
					dec, err = base64.StdEncoding.DecodeString(enc)
				}
				if err != nil {
					t.Fatalf("decode argv part %q: %v", enc, err)
				}
				parsedArgv = append(parsedArgv, string(dec))
			}
		}
	}
	if len(parsedArgv) < 4 || parsedArgv[0] != "aide" {
		t.Fatalf("unexpected OSC 7577 argv: %v", parsedArgv)
	}
	for _, a := range parsedArgv {
		if a == "--credential" {
			t.Fatalf("OSC 7577 emitted nonexistent --credential flag: %v", parsedArgv)
		}
	}

	// Re-parse emitted argv[1:] into rootCmd to confirm zero unknown-flag errors.
	root2 := buildRootCmd(nil)
	if err := root2.ParseFlags(parsedArgv[1:]); err != nil {
		t.Fatalf("round-trip root2.ParseFlags(%v) failed: %v", parsedArgv[1:], err)
	}
	rawResume, _ := root2.Flags().GetString("resume")
	gotResume, remArgs := normalizeResumeArgs(root2, rawResume, root2.Flags().Args())
	if gotResume != st.AideSessionID || len(remArgs) != 0 {
		t.Errorf("round-trip --resume = (%q, rem=%v), want (%q, nil)", gotResume, remArgs, st.AideSessionID)
	}
	if gotGW, _ := root2.Flags().GetString("gateway"); gotGW != "anthropic" {
		t.Errorf("round-trip --gateway = %q, want anthropic", gotGW)
	}
}

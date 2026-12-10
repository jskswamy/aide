package dashboard_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/dashboard"
)

func TestHostEnvKeySource_ValueFreeSanitizeAndClassification(t *testing.T) {
	t.Parallel()

	secrets := []string{
		"sk-ant-supersecret999",
		"awssecretXYZ",
		"value=with=equals=123",
		"internal-bridge-tok",
		"sops-key-secret",
		"custom-never-allow-val",
		"scrubbed-val",
		"ctrl-secret-val",
	}
	fakeEnv := func() []string {
		return []string{
			"ANTHROPIC_API_KEY=" + secrets[0],
			"ANTHROPIC_BASE_URL=https://api.anthropic.com",
			"AWS_SECRET_ACCESS_KEY=" + secrets[1],
			"AWS_REGION=us-east-1",
			"CLAUDE_CONFIG_DIR=/tmp/claude",
			"SOPS_AGE_KEY_FILE=" + secrets[4],
			"OSC7577_TOKEN=" + secrets[3],
			"AIDE_GW_CORP_KEY=gw-secret",
			"CORP_SECRET_ALPHA=" + secrets[5],
			"CORP_PROD_VAR=" + secrets[5],
			"SCRUBBED_TOKEN=" + secrets[6],
			"SCRUBBED_ENDPOINT=" + secrets[6],
			"MY_CUSTOM_PASS=hunter2",
			"db_password=pw",
			"service_credential=cred",
			"MY_VAR=" + secrets[2],
			"EDITOR=vim",
			"BAD\x1b_TOKEN=" + secrets[7],
			"=BROKEN_EMPTY_KEY=should-be-skipped",
			"NO_EQUALS_ENTRY",
		}
	}

	allowSrc := dashboard.HostEnvKeySource{
		Polarity:      dashboard.PolarityAllow,
		NeverAllowEnv: []string{"CORP_SECRET_*", "CORP_PROD_VAR"},
		ScrubEnv:      []string{"SCRUBBED_*"},
		Environ:       fakeEnv,
		MaxItems:      30,
	}

	items := allowSrc.Suggest("")
	byKey := make(map[string]tui.SuggestionItem, len(items))
	for _, it := range items {
		byKey[it.Text] = it
		// Security invariant: no env value ever appears in Text, Badge, or BlockReason.
		for _, sec := range secrets {
			if strings.Contains(it.Text, sec) || strings.Contains(it.Badge, sec) || strings.Contains(it.BlockReason, sec) {
				t.Fatalf("item %+v leaked secret value %q", it, sec)
			}
		}
		if strings.ContainsAny(it.Text, "\x1b\n\r") {
			t.Fatalf("unsanitized control chars in key %q", it.Text)
		}
	}

	if _, ok := byKey["NO_EQUALS_ENTRY"]; ok {
		t.Fatal("expected entry without '=' to be ignored")
	}
	if _, ok := byKey[""]; ok {
		t.Fatal("expected empty key before '=' to be ignored")
	}
	if _, ok := byKey["BAD_TOKEN"]; !ok {
		t.Fatalf("expected sanitized BAD_TOKEN in suggestions, got keys: %v", byKey)
	}
	if _, ok := byKey["MY_VAR"]; !ok {
		t.Fatal("expected MY_VAR (split on first '=') to be present")
	}

	// Verify pinned, config-dir redirects, never_allow_env, and scrub_env are Blocked on Allow.
	wantBlockedAllow := []string{
		"ANTHROPIC_API_KEY",
		"ANTHROPIC_BASE_URL",
		"CLAUDE_CONFIG_DIR",
		"SOPS_AGE_KEY_FILE",
		"OSC7577_TOKEN",
		"AIDE_GW_CORP_KEY",
		"CORP_SECRET_ALPHA",
		"CORP_PROD_VAR",
		"SCRUBBED_TOKEN",
		"SCRUBBED_ENDPOINT",
	}
	for _, k := range wantBlockedAllow {
		it, ok := byKey[k]
		if !ok {
			t.Fatalf("missing expected suggestion %q", k)
		}
		if !it.Blocked || it.BlockReason == "" {
			t.Fatalf("Allow %q = %+v, want Blocked=true with non-empty BlockReason", k, it)
		}
	}

	// Verify config-dir redirects dynamically come from envscrub.ConfigDirRedirects().
	for _, redir := range envscrub.ConfigDirRedirects() {
		src := dashboard.HostEnvKeySource{
			Polarity: dashboard.PolarityAllow,
			Environ:  func() []string { return []string{redir + "=/tmp/dir"} },
		}
		got := src.Suggest(redir)
		if len(got) != 1 || !got[0].Blocked {
			t.Fatalf("ConfigDirRedirect %q on Allow = %+v, want Blocked=true", redir, got)
		}
	}

	// Permittable cloud vars are NOT blocked on Allow; AWS_REGION gets "cloud", AWS_SECRET_ACCESS_KEY gets "secret key".
	if awsReg := byKey["AWS_REGION"]; awsReg.Blocked || awsReg.Badge != "cloud" {
		t.Fatalf("AWS_REGION on Allow = %+v, want Blocked=false Badge=cloud", awsReg)
	}
	if awsSec := byKey["AWS_SECRET_ACCESS_KEY"]; awsSec.Blocked || awsSec.Badge != "secret key" {
		t.Fatalf("AWS_SECRET_ACCESS_KEY on Allow = %+v, want Blocked=false Badge='secret key'", awsSec)
	}

	// Secret regex /(TOKEN|KEY|SECRET|PASSWORD|PASS|CREDENTIAL)/i case-insensitive check.
	for _, k := range []string{"ANTHROPIC_API_KEY", "OSC7577_TOKEN", "MY_CUSTOM_PASS", "db_password", "service_credential", "SCRUBBED_TOKEN"} {
		if got := byKey[k].Badge; got != "secret key" {
			t.Fatalf("%q Badge = %q, want 'secret key'", k, got)
		}
	}
	if ed := byKey["EDITOR"]; ed.Blocked || ed.Badge != "" {
		t.Fatalf("EDITOR on Allow = %+v, want Blocked=false Badge=''", ed)
	}

	// Wildcard query AWS_* matches AWS_* keys while DirInput Enter submits literal AWS_*.
	wildItems := allowSrc.Suggest("AWS_*")
	if len(wildItems) != 2 || wildItems[0].Text != "AWS_REGION" || wildItems[1].Text != "AWS_SECRET_ACCESS_KEY" {
		t.Fatalf("Suggest(AWS_*) = %+v, want [AWS_REGION AWS_SECRET_ACCESS_KEY]", wildItems)
	}
	noColor := true
	di := tui.NewDirInput(tui.NewTheme(tui.ThemeOptions{NoColor: &noColor}), "/home/u", "/home/u")
	di.SetWidth(100)
	di.SetSuggestionSource(allowSrc)
	di.Focus("Allow env: ", "AWS_*")
	for _, r := range "AWS_*" {
		di, _, _ = di.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	view := di.View(100)
	for _, sec := range secrets {
		if strings.Contains(view, sec) {
			t.Fatalf("DirInput view leaked secret %q:\n%s", sec, view)
		}
	}
	if strings.Contains(view, "[new path]") || strings.Contains(view, "[✓ exists]") {
		t.Fatalf("DirInput with HostEnvKeySource should hide filesystem path badges:\n%s", view)
	}
	_, sub, _ := di.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !sub.Submitted || sub.Value != "AWS_*" {
		t.Fatalf("Enter should submit literal AWS_*, got %+v", sub)
	}

	// PolarityBlock never marks keys Blocked and labels non-secret already-blocked keys as "already blocked".
	blockSrc := dashboard.HostEnvKeySource{
		Polarity:      dashboard.PolarityBlock,
		NeverAllowEnv: []string{"CORP_PROD_VAR"},
		ScrubEnv:      []string{"SCRUBBED_*"},
		Environ:       fakeEnv,
		MaxItems:      30,
	}
	for _, it := range blockSrc.Suggest("") {
		if it.Blocked {
			t.Fatalf("PolarityBlock marked %q Blocked=true: %+v", it.Text, it)
		}
		if it.Text == "CORP_PROD_VAR" || it.Text == "CLAUDE_CONFIG_DIR" || it.Text == "SCRUBBED_ENDPOINT" {
			if it.Badge != "already blocked" {
				t.Fatalf("PolarityBlock %q Badge = %q, want 'already blocked'", it.Text, it.Badge)
			}
		}
	}
}

func TestPathSegmentSource_ControlPlaneNeverAllowSymlinksAndPolarity(t *testing.T) {
	home := t.TempDir()
	projRoot := filepath.Join(home, "work", "app")
	cfgDir := filepath.Join(home, ".config", "aide")
	secretsDir := filepath.Join(cfgDir, "secrets")
	stateDir := filepath.Join(home, ".local", "state", "aide")
	shareDir := filepath.Join(home, ".local", "share", "aide")
	vaultDir := filepath.Join(home, "secret-vault")
	workDir := filepath.Join(home, "work")

	for _, dir := range []string{secretsDir, stateDir, shareDir, vaultDir, projRoot} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projRoot, ".aide.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Symlinks to read+write protected secretsDir and write-only protected cfgDir, plus a broken symlink.
	if err := os.Symlink(secretsDir, filepath.Join(home, "alias-secrets")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cfgDir, filepath.Join(home, "alias-config")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/nonexistent/target", filepath.Join(home, "broken-link")); err != nil {
		t.Fatal(err)
	}
	// Isolate XDG_* env vars so host environment doesn't interfere with temp home.
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))

	newSrc := func(pol dashboard.RulePolarity, write, includeFiles bool) dashboard.PathSegmentSource {
		return dashboard.PathSegmentSource{
			Polarity:     pol,
			Write:        write,
			HomeDir:      home,
			CWD:          projRoot,
			ConfigDir:    cfgDir,
			ProjectRoot:  projRoot,
			NeverAllow:   []string{"~/secret-vault/**"},
			IncludeFiles: includeFiles,
			MaxItems:     20,
		}
	}

	itemByText := func(items []tui.SuggestionItem, text string) tui.SuggestionItem {
		t.Helper()
		for _, it := range items {
			if it.Text == text {
				return it
			}
		}
		t.Fatalf("missing suggestion %q in %+v", text, items)
		return tui.SuggestionItem{}
	}

	// 1. Allow Write (Read & Write): blocks BOTH read+write (~/.config/aide/secrets, alias-secrets)
	//    and write-only (~/.config/aide, alias-config, .aide.yaml), plus never_allow (~/secret-vault).
	allowRW := newSrc(dashboard.PolarityAllow, true, true)
	cfgChildren := allowRW.Suggest("~/.config/aide/")
	secItem := itemByText(cfgChildren, "~/.config/aide/secrets/")
	if !secItem.Blocked || secItem.Badge != "aide-control" || !strings.Contains(secItem.BlockReason, "read & write") {
		t.Fatalf("Allow RW secrets/ = %+v, want aide-control read & write block", secItem)
	}

	homeAliases := allowRW.Suggest("~/alias")
	aliasSec := itemByText(homeAliases, "~/alias-secrets/")
	if !aliasSec.Blocked || !strings.Contains(aliasSec.BlockReason, "read & write") {
		t.Fatalf("Allow RW symlink alias-secrets/ = %+v, want ResolveNearest read & write block", aliasSec)
	}
	aliasCfg := itemByText(homeAliases, "~/alias-config/")
	if !aliasCfg.Blocked || !strings.Contains(aliasCfg.BlockReason, "writes") {
		t.Fatalf("Allow RW symlink alias-config/ = %+v, want ResolveNearest write block", aliasCfg)
	}

	projDotFiles := allowRW.Suggest(".")
	aideYaml := itemByText(projDotFiles, ".aide.yaml")
	if !aideYaml.Blocked || aideYaml.Badge != "aide-control" {
		t.Fatalf("Allow RW .aide.yaml = %+v, want aide-control block", aideYaml)
	}

	vaultItems := allowRW.Suggest("~/sec")
	vault := itemByText(vaultItems, "~/secret-vault/")
	if !vault.Blocked || !strings.Contains(vault.BlockReason, "never_allow") {
		t.Fatalf("Allow RW secret-vault/ = %+v, want never_allow block", vault)
	}

	workItems := allowRW.Suggest("~/wo")
	work := itemByText(workItems, "~/work/")
	if work.Blocked || work.Badge != "" {
		t.Fatalf("Allow RW ~/work/ = %+v, want unblocked with empty badge", work)
	}

	// 2. Allow Read-Only (Write=false): secrets/ stays blocked, ~/.config/aide/ and .aide.yaml are NOT blocked (writes blocked badge).
	allowRO := newSrc(dashboard.PolarityAllow, false, true)
	roSec := itemByText(allowRO.Suggest("~/.config/aide/"), "~/.config/aide/secrets/")
	if !roSec.Blocked {
		t.Fatalf("Allow RO secrets/ = %+v, want Blocked=true", roSec)
	}
	roCfg := itemByText(allowRO.Suggest("~/.config/"), "~/.config/aide/")
	if roCfg.Blocked || roCfg.Badge != "writes blocked" {
		t.Fatalf("Allow RO ~/.config/aide/ = %+v, want Blocked=false Badge='writes blocked'", roCfg)
	}

	// 3. PolarityBlock: marks "already blocked" and distinguishes read+write vs write-only.
	blockSrc := newSrc(dashboard.PolarityBlock, false, true)
	blkSec := itemByText(blockSrc.Suggest("~/.config/aide/"), "~/.config/aide/secrets/")
	if blkSec.Blocked || blkSec.Badge != "already blocked (read+write)" {
		t.Fatalf("Block ~/.config/aide/secrets/ = %+v, want Blocked=false Badge='already blocked (read+write)'", blkSec)
	}
	blkState := itemByText(blockSrc.Suggest("~/.local/state/"), "~/.local/state/aide/")
	if blkState.Blocked || blkState.Badge != "already blocked (read+write)" {
		t.Fatalf("Block ~/.local/state/aide/ = %+v, want Blocked=false Badge='already blocked (read+write)'", blkState)
	}
	blkCfg := itemByText(blockSrc.Suggest("~/.config/"), "~/.config/aide/")
	if blkCfg.Blocked || blkCfg.Badge != "already blocked (write-only)" {
		t.Fatalf("Block ~/.config/aide/ = %+v, want Blocked=false Badge='already blocked (write-only)'", blkCfg)
	}
	blkVault := itemByText(blockSrc.Suggest("~/sec"), "~/secret-vault/")
	if blkVault.Blocked || blkVault.Badge != "already blocked" {
		t.Fatalf("Block ~/secret-vault/ = %+v, want Blocked=false Badge='already blocked'", blkVault)
	}

	// 4. Absolute path '/' expansion works cleanly.
	absItems := allowRW.Suggest(filepath.Join(home, "wo"))
	absWork := itemByText(absItems, filepath.Join(home, "work")+"/")
	if absWork.Blocked {
		t.Fatalf("Allow RW abs work/ = %+v, want unblocked", absWork)
	}

	// 5. Broken symlink & unreadable dir fail gracefully without panic.
	if s := allowRW.Suggest("~/broken-link/"); len(s) != 0 {
		t.Fatalf("expected 0 suggestions for broken symlink target, got %+v", s)
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		unreadable := filepath.Join(home, "no-perm")
		if err := os.MkdirAll(filepath.Join(unreadable, "inner"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(unreadable, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(unreadable, 0o755) })
		if s := allowRW.Suggest("~/no-perm/"); len(s) != 0 {
			t.Fatalf("expected 0 suggestions for unreadable dir, got %+v", s)
		}
	}

	// 6. Bounded File.ReadDir(256) cap respected via PathSegmentSource.
	huge := filepath.Join(workDir, "many")
	if err := os.MkdirAll(huge, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		if err := os.Mkdir(filepath.Join(huge, fmt.Sprintf("p-%03d", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	boundedSrc := dashboard.PathSegmentSource{
		Polarity: dashboard.PolarityAllow,
		HomeDir:  home,
		CWD:      projRoot,
		MaxItems: 300,
	}
	if got := boundedSrc.Suggest("~/work/many/"); len(got) > 256 {
		t.Fatalf("PathSegmentSource returned %d entries, expected <= 256", len(got))
	}

	// 7. folderStatusBadgeForSource + DirInput integration (Tab refuses blocked path).
	noColor := true
	di := tui.NewDirInput(tui.NewTheme(tui.ThemeOptions{NoColor: &noColor}), home, projRoot)
	di.SetWidth(100)
	di.SetSuggestionSource(allowRW)
	di.Focus("Allow RW: ", "~/dir")

	if b := dashboard.FolderStatusBadgeForTest(allowRW, "~/.config/aide/secrets/", home, projRoot); !strings.Contains(b, "aide-control") {
		t.Fatalf("FolderStatusBadgeForTest(secrets/) = %q, want aide-control", b)
	}
	if b := dashboard.FolderStatusBadgeForTest(blockSrc, "~/.config/aide/", home, projRoot); b != "[already blocked (write-only)]" {
		t.Fatalf("Block FolderStatusBadgeForTest(~/.config/aide/) = %q, want '[already blocked (write-only)]'", b)
	}
	if b := dashboard.FolderStatusBadgeForTest(allowRW, "~/work/**", home, projRoot); b != "[✓ base exists]" {
		t.Fatalf("FolderStatusBadgeForTest(~/work/**) = %q, want '[✓ base exists]'", b)
	}
	if b := dashboard.FolderStatusBadgeForTest(allowRW, "~/work/", home, projRoot); b != "[✓ exists]" {
		t.Fatalf("FolderStatusBadgeForTest(~/work/) = %q, want '[✓ exists]'", b)
	}

	for _, r := range "~/alias-secrets" {
		di, _, _ = di.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	di, _, _ = di.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if di.Value() != "~/alias-secrets" || di.Error() == "" {
		t.Fatalf("Tab on blocked symlink should refuse completion and set error, got val=%q err=%q", di.Value(), di.Error())
	}

	// 8. Starter/ancestor dirs ("~/" and "~/.config/") are Tab-navigable for drill-down,
	//    while "~/.config/aide/secrets/" stays Blocked=true.
	diNav := tui.NewDirInput(tui.NewTheme(tui.ThemeOptions{NoColor: &noColor}), home, projRoot)
	diNav.SetWidth(100)
	diNav.SetSuggestionSource(allowRW)
	diNav.Focus("Allow RW: ", "~/dir")
	// Empty prompt first suggestion is "~/": Tab must complete into "~/" without error!
	diNav, _, _ = diNav.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if diNav.Value() != "~/" || diNav.Error() != "" {
		t.Fatalf("Tab on starter ~/ should complete without error, got val=%q err=%q", diNav.Value(), diNav.Error())
	}
	// Reset to empty prompt, Down to "~/.config/", Tab must complete into "~/.config/" without error!
	diNav.SetValue("")
	diNav, _, _ = diNav.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	diNav, _, _ = diNav.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if diNav.Value() != "~/.config/" || diNav.Error() != "" {
		t.Fatalf("Tab on starter ~/.config/ should complete without error, got val=%q err=%q", diNav.Value(), diNav.Error())
	}
	// Typing "~/.config/aide/" shows secrets/ as Blocked=true.
	diNav.SetValue("~/.config/aide/")
	secSug := itemByText(diNav.SuggestionItems(), "~/.config/aide/secrets/")
	if !secSug.Blocked {
		t.Fatalf("expected ~/.config/aide/secrets/ to stay Blocked=true in suggestions: %+v", secSug)
	}
}

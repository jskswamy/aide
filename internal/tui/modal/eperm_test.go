package modal_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/modal"
	zone "github.com/lrstanley/bubblezone/v2"
)

func TestScanEPERMCapabilityMappingsAndScrollbackLimit(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	reg := capability.Builtins()
	th := tui.NewTheme()

	cases := []struct {
		name      string
		line      string
		wantCap   string
		wantWrite bool
	}{
		{
			name:    "ssh",
			line:    "EPERM: operation not permitted: " + filepath.Join(home, ".ssh", "id_ed25519"),
			wantCap: "ssh",
		},
		{
			name:    "kube",
			line:    "open " + filepath.Join(home, ".kube", "config") + ": Operation not permitted",
			wantCap: "k8s",
		},
		{
			name:      "aws_rofs",
			line:      "write " + filepath.Join(home, ".aws", "credentials") + ": Read-only file system",
			wantCap:   "aws",
			wantWrite: true,
		},
		{
			name:    "docker",
			line:    "EPERM: operation not permitted: " + filepath.Join(home, ".docker", "config.json"),
			wantCap: "docker",
		},
		{
			name:    "gpg",
			line:    "Permission denied: " + filepath.Join(home, ".gnupg", "pubring.kbx"),
			wantCap: "gpg",
		},
		{
			name:    "tilde_ssh",
			line:    "EACCES: ~/.ssh/id_rsa",
			wantCap: "ssh",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res := modal.ScanEPERM(tc.line, 60, reg, nil, nil, home)
			if res.Primary == nil {
				t.Fatalf("expected Primary suggestion for %q", tc.line)
			}
			if res.Primary.Kind != modal.EPERMKindCapability {
				t.Fatalf("Kind = %q, want capability", res.Primary.Kind)
			}
			if res.Primary.Write != tc.wantWrite {
				t.Fatalf("Write = %v, want %v", res.Primary.Write, tc.wantWrite)
			}
			banner := strings.ToLower(res.RenderBanner(th, 100, false))
			if !strings.Contains(banner, tc.wantCap) || !strings.Contains(banner, "tab") {
				t.Fatalf("banner %q missing %q or tab hint", banner, tc.wantCap)
			}
		})
	}

	// Past 60-line scrollback must NOT be flagged.
	var sb strings.Builder
	sb.WriteString("EPERM: operation not permitted: " + filepath.Join(home, ".ssh", "id_ed25519") + "\n")
	for i := 1; i <= 85; i++ {
		fmt.Fprintf(&sb, "CLEAN_FILLER_%d\n", i)
	}
	resOld := modal.ScanEPERM(sb.String(), modal.DefaultEPERMScanLines, reg, nil, nil, home)
	if resOld.Primary != nil || len(resOld.Suggestions) != 0 {
		t.Fatalf("expected stale EPERM >60 lines back to be ignored, got %+v", resOld)
	}
	if resOld.RenderBanner(th, 80, false) != "" {
		t.Fatal("expected empty banner for stale EPERM")
	}

	// Clean output yields no banner.
	resClean := modal.ScanEPERM("ALL_CLEAN_OUTPUT\nready\n", 60, reg, nil, nil, home)
	if resClean.Primary != nil || resClean.RenderBanner(th, 80, false) != "" {
		t.Fatalf("expected clean output to produce no banner, got %+v", resClean)
	}
}

func TestScanEPERMPathFallbackMultiAndNeverAllow(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	reg := capability.Builtins()
	th := tui.NewTheme()

	customDir := filepath.Join(home, "acme-proto")
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	customFile := filepath.Join(customDir, "schema.json")
	vt := "EPERM: " + filepath.Join(home, ".ssh", "id_rsa") + "\nEACCES: permission denied, open '" + customFile + "'"

	res := modal.ScanEPERM(vt, 60, reg, nil, nil, home)
	if len(res.Suggestions) != 2 || res.Primary == nil {
		t.Fatalf("expected 2 suggestions and non-nil Primary, got %+v", res)
	}
	// Bottom-up scan makes the most recent (customFile) Primary.
	if res.Primary.Kind != modal.EPERMKindPath || res.Primary.GrantPath != customDir {
		t.Fatalf("expected EPERMKindPath with GrantPath %q, got %+v", customDir, res.Primary)
	}

	st := session.State{AideSessionID: "550e8400-e29b-41d4-a716-446655440000", Harness: "claude", CWD: home}
	draft := modal.NewDraftState(st, nil, nil, home)
	applied, desc := res.QuickStage(draft)
	if !applied || !strings.Contains(desc, customDir) || draft.ChangeCount() != 1 {
		t.Fatalf("QuickStage failed: applied=%v desc=%q count=%d", applied, desc, draft.ChangeCount())
	}
	// Idempotent second QuickStage must be a no-op.
	applied2, _ := res.QuickStage(draft)
	if applied2 || draft.ChangeCount() != 1 {
		t.Fatalf("second QuickStage should be no-op: applied=%v count=%d", applied2, draft.ChangeCount())
	}
	if !strings.Contains(res.RenderBanner(th, 80, true), "staged") {
		t.Fatalf("expected staged banner after QuickStage")
	}

	// NeverAllow blocks quick-stage.
	never := []string{filepath.Join(home, ".ssh")}
	resBlocked := modal.ScanEPERM("EPERM: "+filepath.Join(home, ".ssh", "id_ed25519"), 60, reg, nil, never, home)
	if resBlocked.Primary != nil || len(resBlocked.Suggestions) != 1 || resBlocked.Suggestions[0].BlockedBy != "never_allow" {
		t.Fatalf("expected never_allow block, got %+v", resBlocked)
	}
	if ok, _ := resBlocked.QuickStage(draft); ok {
		t.Fatal("QuickStage must refuse never_allow path")
	}
	if !strings.Contains(resBlocked.RenderBanner(th, 80, false), "never_allow") {
		t.Fatal("expected never_allow warning in banner")
	}
}

func TestScanEPERMSiblingPrefixBoundary(t *testing.T) {
	t.Parallel()
	reg := capability.Builtins()
	customHome := t.TempDir()

	for _, home := range []string{customHome, ""} {
		for _, tc := range []string{
			"open ~/.ssh2/key: Permission denied",
			"open ~/.ssh_backup/id_rsa: Operation not permitted",
			"open ~/.kube_evil/secret: Permission denied",
			"open ~/.aws_old/credentials: EACCES",
		} {
			res := modal.ScanEPERM(tc, 60, reg, nil, nil, home)
			if res.Primary == nil {
				t.Fatalf("home=%q line=%q: expected Primary suggestion, got nil", home, tc)
			}
			if res.Primary.Kind != modal.EPERMKindPath {
				t.Fatalf("home=%q line=%q: Kind = %q (caps=%v), want %q",
					home, tc, res.Primary.Kind, res.Primary.Capabilities, modal.EPERMKindPath)
			}
		}
	}
}

func TestEPERMIsAlreadyStaged(t *testing.T) {
	t.Parallel()
	reg := capability.Builtins()
	home := t.TempDir()
	draft := modal.NewDraftState(session.State{Profile: "default"}, nil, nil, home)

	resCap := modal.ScanEPERM("EPERM: "+filepath.Join(home, ".ssh", "id_ed25519"), 60, reg, nil, nil, home)
	if resCap.IsAlreadyStaged(draft) {
		t.Fatal("expected IsAlreadyStaged=false before QuickStage")
	}
	if ok, _ := resCap.QuickStage(draft); !ok {
		t.Fatal("QuickStage failed")
	}
	if !resCap.IsAlreadyStaged(draft) {
		t.Fatal("expected IsAlreadyStaged=true after QuickStage")
	}

	resPath := modal.ScanEPERM("write /opt/acme-proto/out.txt: EACCES", 60, reg, nil, nil, home)
	if resPath.IsAlreadyStaged(draft) {
		t.Fatal("expected path IsAlreadyStaged=false before QuickStage")
	}
	if ok, _ := resPath.QuickStage(draft); !ok {
		t.Fatal("path QuickStage failed")
	}
	if !resPath.IsAlreadyStaged(draft) {
		t.Fatal("expected path IsAlreadyStaged=true after QuickStage")
	}
}

func TestScanEPERM_ControlPlaneBlocked(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	projRoot := t.TempDir()
	reg := capability.Builtins()
	th := tui.NewTheme()
	vars := session.PathVars{Home: home, ProjectRoot: projRoot}

	cfgFile := filepath.Join(home, ".config", "aide", "config.yaml")
	vt := "open " + cfgFile + ": operation not permitted"
	res := modal.ScanEPERMWithVars(vt, 60, reg, nil, nil, vars)
	if res.Primary != nil {
		t.Fatalf("expected Primary == nil for aide-control path, got %+v", res.Primary)
	}
	if len(res.Suggestions) != 1 || res.Suggestions[0].BlockedBy != "aide-control (immutable guard)" {
		t.Fatalf("expected BlockedBy='aide-control (immutable guard)', got %+v", res.Suggestions)
	}
	banner := res.RenderBanner(th, 120, false)
	joinedBanner := strings.ReplaceAll(stripANSISeqs(banner), "\n", "")
	if !strings.Contains(joinedBanner, "! Blocked by aide-control (immutable guard):") || !strings.Contains(joinedBanner, cfgFile) {
		t.Fatalf("unexpected banner %q", banner)
	}
	if strings.Contains(banner, "quick-stage") {
		t.Fatalf("banner must not offer quick-stage for aide-control path: %q", banner)
	}

	draft := modal.NewDraftState(session.State{Profile: "default", ProjectRoot: projRoot}, nil, nil, home)
	if ok, _ := res.QuickStage(draft); ok {
		t.Fatal("QuickStage must refuse aide-control blocked suggestion")
	}

	// Project .aide.yaml and ~/.local/state/aide are also blocked by aide-control.
	for _, p := range []string{
		filepath.Join(projRoot, ".aide.yaml"),
		filepath.Join(home, ".local", "state", "aide", "sessions.json"),
	} {
		r := modal.ScanEPERMWithVars("open "+p+": operation not permitted", 60, reg, nil, nil, vars)
		if r.Primary != nil || len(r.Suggestions) != 1 || r.Suggestions[0].BlockedBy != "aide-control (immutable guard)" {
			t.Fatalf("path %q: expected aide-control block, got %+v", p, r)
		}
	}
}

func TestEPERM_GrantPathOnCapMatch_SuggestCapabilityName_And_RenderBannerWithZones(t *testing.T) {
	tui.EnsureZoneManager()
	home := t.TempDir()
	reg := capability.Builtins()
	th := tui.NewTheme()

	// 1. Capability match still populates GrantPath so [P] and [C] work.
	wantSSHDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(wantSSHDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sshFile := filepath.Join(wantSSHDir, "id_ed25519")
	if err := os.WriteFile(sshFile, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	resCap := modal.ScanEPERM("EPERM: operation not permitted: "+sshFile, 60, reg, nil, nil, home)
	if resCap.Primary == nil || resCap.Primary.Kind != modal.EPERMKindCapability {
		t.Fatalf("expected capability primary, got %+v", resCap.Primary)
	}
	if resCap.Primary.GrantPath != wantSSHDir {
		t.Fatalf("GrantPath = %q, want %q", resCap.Primary.GrantPath, wantSSHDir)
	}

	// QuickStagePath stages just the directory, not the capability.
	draft := modal.NewDraftState(session.State{Profile: "default"}, nil, nil, home)
	ok, desc := resCap.QuickStagePath(draft)
	if !ok || desc != "+read:"+wantSSHDir {
		t.Fatalf("QuickStagePath = (%v, %q), want (true, %q)", ok, desc, "+read:"+wantSSHDir)
	}
	if draft.IsCapabilityEffective("ssh") {
		t.Fatal("QuickStagePath must not enable ssh capability")
	}
	if !resCap.IsAlreadyStaged(draft) {
		t.Fatal("expected IsAlreadyStaged=true after QuickStagePath")
	}

	// Banner renders tilde paths and all three clickable action badges.
	bannerCap := zone.Scan(resCap.RenderBannerWithZones(th, 100, false, home, "z-"))
	for _, want := range []string{
		"Permission denied (read): ~/.ssh/id_ed25519",
		"[Tab] Enable 'ssh' cap",
		"[P] Allow read ~/.ssh",
		"[C] New custom cap",
	} {
		if !strings.Contains(bannerCap, want) {
			t.Fatalf("capability banner missing %q:\n%s", want, bannerCap)
		}
	}

	// 2. SuggestCapabilityName slug derivation & collision handling.
	cases := []struct {
		path string
		want string
	}{
		{filepath.Join(home, ".dolt"), "dolt"},
		{filepath.Join(home, "Downloads", "dataset"), "dataset"},
		{filepath.Join(home, "My_App.v2"), "my-app-v2"},
		{"/", "custom-path"},
		{".", "custom-path"},
		{"", "custom-path"},
		{filepath.Join(home, ".ssh"), "ssh-custom"},
	}
	for _, tc := range cases {
		if got := modal.SuggestCapabilityName(tc.path, reg); got != tc.want {
			t.Errorf("SuggestCapabilityName(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}

	// 3. IsAlreadyStagedWithRegistry detects custom capability covering GrantPath.
	dsPath := filepath.Join(home, "Downloads", "dataset")
	resPath := modal.ScanEPERM("write "+filepath.Join(dsPath, "data.csv")+": EACCES", 60, reg, nil, nil, home)
	if resPath.Primary == nil || resPath.Primary.Kind != modal.EPERMKindPath || !resPath.Primary.Write {
		t.Fatalf("expected write path primary, got %+v", resPath.Primary)
	}
	bannerPath := zone.Scan(resPath.RenderBannerWithZones(th, 100, false, home, "zp-"))
	for _, want := range []string{
		"Permission denied (write): ~/Downloads/dataset/data.csv",
		"[Tab] Allow write ~/Downloads/dataset",
		"[C] Save as custom capability",
	} {
		if !strings.Contains(bannerPath, want) {
			t.Fatalf("path banner missing %q:\n%s", want, bannerPath)
		}
	}

	draft2 := modal.NewDraftState(session.State{Profile: "default"}, nil, nil, home)
	regWithCustom := capability.Builtins()
	regWithCustom["dataset"] = capability.Capability{Name: "dataset", Writable: []string{"~/Downloads/dataset"}}
	if err := draft2.AddCapability("dataset"); err != nil {
		t.Fatal(err)
	}
	if !resPath.IsAlreadyStagedWithRegistry(draft2, regWithCustom) {
		t.Fatal("expected IsAlreadyStagedWithRegistry=true when staged custom cap covers GrantPath")
	}
	// Read-only custom capability must NOT satisfy a write EPERM.
	regRO := capability.Builtins()
	regRO["dataset"] = capability.Capability{Name: "dataset", Readable: []string{"~/Downloads/dataset"}}
	if resPath.IsAlreadyStagedWithRegistry(draft2, regRO) {
		t.Fatal("expected IsAlreadyStagedWithRegistry=false when staged cap only grants read for write EPERM")
	}

	// Left-gutter banner without nested rounded callout box at >=54 cols vs borderless compact at <54 cols, and green staged banner.
	noColor := false
	thColor := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	boxed := resCap.RenderBannerWithZones(thColor, 80, false, home, "zb-")
	if strings.Contains(boxed, "╭") || !strings.Contains(boxed, "▎") || !strings.Contains(boxed, "Sandbox Permission Denied (read)") {
		t.Fatalf("expected left-gutter EPERM banner without nested box at width 80:\n%s", boxed)
	}
	compact := resCap.RenderBannerWithZones(thColor, 36, false, home, "zc-")
	if strings.Contains(compact, "╭") {
		t.Fatalf("expected borderless compact banner at width 36:\n%s", compact)
	}
	stagedGreen := resCap.RenderBannerWithZones(thColor, 80, true, home, "zs-")
	if (!strings.Contains(stagedGreen, "\x1b[1;38;5;2m") && !strings.Contains(stagedGreen, "\x1b[1;32m")) || !strings.Contains(stagedGreen, "staged") {
		t.Fatalf("expected green StatusOK staged banner, got %q", stagedGreen)
	}
}

func TestEPERMRenderBannerWithZones_SanitizesControlChars(t *testing.T) {
	t.Parallel()
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	sugg := modal.EPERMSuggestion{
		Kind:         modal.EPERMKindCapability,
		Path:         "/tmp/secret\r\x1b[8mconceal",
		GrantPath:    "/tmp/grant\r\x1b]8;;https://evil\x1b\\",
		PrimaryCap:   "ssh\x1b_Gi=1,a=q\x1b\\",
		Capabilities: []string{"ssh\x1b[31m", "gpg\r"},
	}
	res := modal.EPERMScanResult{
		Suggestions: []modal.EPERMSuggestion{sugg},
		Primary:     &sugg,
	}

	for _, rendered := range []string{
		res.RenderBannerWithZones(th, 80, false, "/home/u", ""),
		res.RenderBannerWithZones(th, 40, false, "/home/u", ""),
		res.RenderBannerWithZones(th, 80, true, "/home/u", "", "+read:/tmp/\r\x1b[8m"),
	} {
		for _, forbidden := range []string{"\r", "\x1b[8m", "\x1b[31m", "\x1b]8;", "\x1b_"} {
			if strings.Contains(rendered, forbidden) {
				t.Fatalf("RenderBannerWithZones leaked control sequence %q:\n%q", forbidden, rendered)
			}
		}
	}

	blocked := modal.EPERMScanResult{
		Suggestions: []modal.EPERMSuggestion{
			{
				Path:      "/etc/shadow\r\x1b[8m",
				BlockedBy: "never_allow\x1b[31m",
			},
		},
	}
	blockedOut := blocked.RenderBannerWithZones(th, 80, false, "/home/u", "")
	for _, forbidden := range []string{"\r", "\x1b[8m", "\x1b[31m"} {
		if strings.Contains(blockedOut, forbidden) {
			t.Fatalf("blocked RenderBannerWithZones leaked control sequence %q:\n%q", forbidden, blockedOut)
		}
	}
}

func TestScanEPERM_RejectsRootAndDoubleSlashPaths(t *testing.T) {
	t.Parallel()
	reg := capability.Builtins()
	home := t.TempDir()
	vt := strings.Join([]string{
		"open '/': operation not permitted",
		"EPERM: //server/share/foo",
		"write /tmp/../: read-only file system",
	}, "\n")
	res := modal.ScanEPERM(vt, 60, reg, nil, nil, home)
	if res.Primary != nil || len(res.Suggestions) != 0 {
		t.Fatalf("expected no EPERM suggestions for root or // paths, got %+v", res)
	}
}

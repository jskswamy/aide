package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/rtk"
	"github.com/jskswamy/aide/internal/usage"
)

// fakeRtk puts a fake rtk first on PATH. With --format json it prints a
// summary; otherwise it echoes its args and rtk's three path vars.
func fakeRtk(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *"--format json"*) printf '{"summary":{"total_commands":1,"total_input":10,"total_output":5,"total_saved":5,"total_time_ms":1}}\n' ;;
  *) printf 'ARGS=%s\nDB=%s TEE=%s\n' "$*" "$RTK_DB_PATH" "$RTK_TEE_DIR" ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "rtk"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
}

func execRtkGain(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := rtkGainCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	err = cmd.RunE(cmd, args)
	return out.String(), errOut.String(), err
}

func rtkProfileDB(t *testing.T, home, profile string) string {
	t.Helper()
	db := filepath.Join(rtk.ProfileDir(home, runtime.GOOS, profile), "history.db")
	if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(db, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestRtkCmd_Registered(t *testing.T) {
	for _, c := range buildTestRoot().Commands() {
		if c.Name() == "rtk" {
			return
		}
	}
	t.Error("no 'rtk' command registered on the root command")
}

func TestRtkGain_Table(t *testing.T) {
	_, home := setupUsageFixture(t)
	fakeRtk(t)
	rtkProfileDB(t, home, "forge")
	out, _, err := execRtkGain(t)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "forge") || !strings.Contains(out, "Total") || !strings.Contains(out, "50.0%") {
		t.Errorf("table = %q", out)
	}
}

func TestRtkGain_ProfilePassthrough(t *testing.T) {
	_, home := setupUsageFixture(t)
	fakeRtk(t)
	db := rtkProfileDB(t, home, "forge")
	dir := filepath.Dir(db)

	out, _, err := execRtkGain(t, "--profile", "forge", "--graph")
	if err != nil {
		t.Fatal(err)
	}
	if want := "ARGS=gain --graph\nDB=" + db + " TEE=" + filepath.Join(dir, "tee") + "\n"; out != want {
		t.Errorf("out = %q, want %q", out, want)
	}
	out, _, err = execRtkGain(t, "--profile=forge", "--", "--history")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "ARGS=gain --history\n") {
		t.Errorf("out = %q, want rtk to get gain --history", out)
	}
}

func TestRtkGain_UnknownProfile(t *testing.T) {
	setupUsageFixture(t)
	fakeRtk(t)
	if _, _, err := execRtkGain(t, "--profile", "nope"); err == nil || err.Error() != `unknown profile "nope"` {
		t.Errorf("err = %v", err)
	}
}

func TestRtkGain_NoHistoryYet(t *testing.T) {
	_, home := setupUsageFixture(t)
	fakeRtk(t)
	if err := os.MkdirAll(rtk.DataDir(home, runtime.GOOS), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := execRtkGain(t, "--profile", "forge"); err == nil || err.Error() != `no rtk history for profile "forge" yet` {
		t.Errorf("err = %v", err)
	}
}

func TestRtkGain_FlagNeedsProfile(t *testing.T) {
	setupUsageFixture(t)
	fakeRtk(t)
	if _, _, err := execRtkGain(t, "--graph"); err == nil || err.Error() != "--graph needs --profile" {
		t.Errorf("err = %v", err)
	}
}

func TestRtkGain_NotOnPath(t *testing.T) {
	_, home := setupUsageFixture(t)
	rtkProfileDB(t, home, "forge")
	t.Setenv("PATH", t.TempDir())
	_, stderr, err := execRtkGain(t)
	var nf *usage.NotFoundError
	if !errors.As(err, &nf) || nf.ExitCode() != 1 {
		t.Fatalf("err = %v (%T), want *usage.NotFoundError", err, err)
	}
	if stderr != rtkBackend.InstallHint+"\n" {
		t.Errorf("stderr = %q, want the install hint once", stderr)
	}
}

func TestRtkGain_NoDataDir(t *testing.T) {
	_, home := setupUsageFixture(t)
	fakeRtk(t)
	_, stderr, err := execRtkGain(t)
	want := "no rtk data dir at " + rtk.DataDir(home, runtime.GOOS) + "; run rtk gain once outside aide"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
	if stderr != "aide rtk gain: "+want+"\n" {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestRtkGain_ProfileNoDataDir(t *testing.T) {
	_, home := setupUsageFixture(t)
	fakeRtk(t)
	_, _, err := execRtkGain(t, "--profile", "forge")
	want := "no rtk data dir at " + rtk.DataDir(home, runtime.GOOS) + "; run rtk gain once outside aide"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

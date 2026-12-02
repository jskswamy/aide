package rtk

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func mkdb(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func labels(srcs []Source) []string {
	var out []string
	for _, s := range srcs {
		out = append(out, s.Label)
	}
	return out
}

func TestSources(t *testing.T) {
	home := t.TempDir()
	data := DataDir(home, "linux")
	mkdb(t, filepath.Join(data, "profiles", "work", "history.db"))
	mkdb(t, filepath.Join(data, "profiles", "old", "history.db"))
	if err := os.MkdirAll(filepath.Join(data, "profiles", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	mkdb(t, filepath.Join(data, "history.db"))

	srcs, err := Sources(home, "linux")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := labels(srcs), []string{"old", "work", "outside aide"}; !slices.Equal(got, want) {
		t.Fatalf("labels = %v, want %v", got, want)
	}
	if want := filepath.Join(data, "profiles", "work", "recall.db"); srcs[1].RecallDB != want {
		t.Errorf("work RecallDB = %q, want %q", srcs[1].RecallDB, want)
	}
}

func TestSources_Unreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	home := t.TempDir()
	data := DataDir(home, "linux")
	locked := filepath.Join(data, "profiles", "locked")
	mkdb(t, filepath.Join(locked, "history.db"))
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	srcs, err := Sources(home, "linux")
	if err != nil {
		t.Fatal(err)
	}
	if len(srcs) != 1 || srcs[0].Label != "locked" || srcs[0].Err == "" {
		t.Errorf("sources = %+v, want one error source for locked", srcs)
	}
}

func TestSources_NoDataDir(t *testing.T) {
	home := t.TempDir()
	_, err := Sources(home, "linux")
	want := fmt.Sprintf("no rtk data dir at %s; run rtk gain once outside aide", DataDir(home, "linux"))
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

func TestCollect_SumsAndRecomputesPct(t *testing.T) {
	a := Source{Label: "a", DBPath: "/a/history.db", RecallDB: "/a/recall.db"}
	b := Source{Label: "b", DBPath: "/b/history.db", RecallDB: "/b/recall.db"}
	out := map[string]string{
		"/a/history.db": `{"summary":{"total_commands":2,"total_input":100,"total_output":50,"total_saved":50,"total_time_ms":10}}`,
		"/b/history.db": `{"summary":{"total_commands":1,"total_input":300,"total_output":270,"total_saved":30,"total_time_ms":5}}`,
	}
	var aArgs, aEnv []string
	run := func(args, env []string, stdout, _ io.Writer) error {
		db := envValue(env, "RTK_DB_PATH")
		if db == "/a/history.db" {
			aArgs, aEnv = args, env
		}
		_, err := io.WriteString(stdout, out[db])
		return err
	}
	rows, total := Collect([]Source{a, b}, run, []string{"HOME=/h", "RTK_DB_PATH=/shell"})
	if len(rows) != 2 || rows[0].Err != "" || rows[1].Err != "" {
		t.Fatalf("rows = %+v", rows)
	}
	if want := (Summary{Commands: 3, Input: 400, Output: 320, Saved: 80, TimeMs: 15}); total != want {
		t.Errorf("total = %+v, want %+v", total, want)
	}
	if total.SavingsPct() != 20 {
		t.Errorf("SavingsPct = %v, want 20", total.SavingsPct())
	}
	if !slices.Equal(aArgs, []string{"gain", "--format", "json"}) {
		t.Errorf("args = %v", aArgs)
	}
	if envValue(aEnv, "RTK_RECALL_DB") != "/a/recall.db" || envValue(aEnv, "HOME") != "/h" || strings.Contains(strings.Join(aEnv, " "), "/shell") {
		t.Errorf("env = %v, want baseEnv with A's RTK_DB_PATH/RTK_RECALL_DB replacing the shell's", aEnv)
	}
}

func TestCollect_RowErrors(t *testing.T) {
	srcs := []Source{
		{Label: "locked", Err: "permission denied"},
		{Label: "busy", DBPath: "/busy"},
		{Label: "odd", DBPath: "/odd"},
		{Label: "ok", DBPath: "/ok"},
	}
	ran := map[string]bool{}
	run := func(_ []string, env []string, stdout, stderr io.Writer) error {
		db := envValue(env, "RTK_DB_PATH")
		ran[db] = true
		switch db {
		case "/busy":
			_, _ = io.WriteString(stderr, "\nError: database is locked\nmore\n")
			return errors.New("exit status 1")
		case "/odd":
			_, _ = io.WriteString(stdout, "{}")
		default:
			_, _ = io.WriteString(stdout, `{"summary":{"total_commands":1,"total_input":10,"total_saved":5}}`)
		}
		return nil
	}
	rows, total := Collect(srcs, run, nil)
	wantErr := []string{"permission denied", "Error: database is locked", "rtk output has no summary", ""}
	for i, r := range rows {
		if r.Err != wantErr[i] {
			t.Errorf("row %s Err = %q, want %q", r.Label, r.Err, wantErr[i])
		}
	}
	if ran[""] {
		t.Error("a source with Err must not run rtk")
	}
	if want := (Summary{Commands: 1, Input: 10, Saved: 5}); total != want {
		t.Errorf("total = %+v, want only the healthy row %+v", total, want)
	}
}

func TestSummary_ZeroInput(t *testing.T) {
	if got := (Summary{}).SavingsPct(); got != 0 {
		t.Errorf("SavingsPct = %v, want 0", got)
	}
}

func envValue(env []string, key string) string {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			return v
		}
	}
	return ""
}

func TestWriteTable_ErrorReasonBelowTable(t *testing.T) {
	var buf strings.Builder
	rows := []Row{
		{Label: "work", Summary: Summary{Commands: 2, Input: 100, Saved: 25}},
		{Label: "personal", Err: strings.Repeat("x", 200)},
	}
	WriteTable(&buf, rows, Summary{Commands: 2, Input: 100, Saved: 25})
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	for _, l := range lines[:4] { // header, two rows, Total
		if len(l) > 80 {
			t.Errorf("table line too wide (%d): %q", len(l), l)
		}
	}
	if !strings.Contains(lines[2], "personal") || !strings.Contains(lines[2], "unreadable") {
		t.Errorf("error row = %q", lines[2])
	}
	if !strings.Contains(lines[3], "Total") || !strings.Contains(lines[3], "25.0%") {
		t.Errorf("total row = %q", lines[3])
	}
	if want := "personal: " + strings.Repeat("x", 200); lines[len(lines)-1] != want {
		t.Errorf("last line = %q, want the reason", lines[len(lines)-1])
	}
}

func TestSources_SymlinkedHistoryIsAnError(t *testing.T) {
	home := t.TempDir()
	data := DataDir(home, "linux")
	personal := filepath.Join(data, "profiles", "personal", "history.db")
	mkdb(t, personal)
	work := filepath.Join(data, "profiles", "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	// An agent can plant this inside its own writable profile dir.
	if err := os.Symlink(personal, filepath.Join(work, "history.db")); err != nil {
		t.Fatal(err)
	}
	srcs, err := Sources(home, "linux")
	if err != nil {
		t.Fatal(err)
	}
	if len(srcs) != 2 || srcs[1].Label != "work" || srcs[1].Err != "history.db is not a regular file" {
		t.Errorf("sources = %+v, want work as an error row so personal is not counted twice", srcs)
	}
}

func TestWriteTable_ProfileColumnLeftAligned(t *testing.T) {
	var buf strings.Builder
	WriteTable(&buf, []Row{{Label: "work", Summary: Summary{Commands: 1, Input: 10, Saved: 5}}, {Label: OutsideAide}}, Summary{})
	lines := strings.Split(buf.String(), "\n")
	col := strings.Index(lines[0], "Profile")
	for i, label := range []string{"work", OutsideAide, "Total"} {
		if got := strings.Index(lines[i+1], label); got != col {
			t.Errorf("line %q: %q starts at column %d, want %d (left-aligned under Profile)", lines[i+1], label, got, col)
		}
	}
}

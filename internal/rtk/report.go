package rtk

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
)

// OutsideAide labels rtk's shared database: history from before aide
// tracked profiles, and commands run outside aide.
const OutsideAide = "outside aide"

// Summary is the part of rtk gain --format json that adds up across
// databases.
type Summary struct {
	Commands int64 `json:"total_commands"`
	Input    int64 `json:"total_input"`
	Output   int64 `json:"total_output"`
	Saved    int64 `json:"total_saved"`
	TimeMs   int64 `json:"total_time_ms"`
}

// SavingsPct is saved / input as a percentage, 0 when nothing came in.
func (s Summary) SavingsPct() float64 {
	if s.Input == 0 {
		return 0
	}
	return float64(s.Saved) / float64(s.Input) * 100
}

// Add sums o into s.
func (s *Summary) Add(o Summary) {
	s.Commands += o.Commands
	s.Input += o.Input
	s.Output += o.Output
	s.Saved += o.Saved
	s.TimeMs += o.TimeMs
}

// Source is one database to report; Err is set when it could not even
// be checked.
type Source struct {
	Label, DBPath, RecallDB string
	Err                     string
}

// Sources lists every profile database under rtk's data dir, sorted by
// dir name, then rtk's shared database. Only a missing file is absent;
// anything else that stops a check becomes a Source with Err.
func Sources(home, goos string) ([]Source, error) {
	data := DataDir(home, goos)
	if _, err := os.Stat(data); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no rtk data dir at %s; run rtk gain once outside aide", data)
	}
	var srcs []Source
	profiles := filepath.Join(data, "profiles")
	entries, err := os.ReadDir(profiles)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		srcs = append(srcs, Source{Label: "profiles", Err: err.Error()})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, e := range entries {
		if e.IsDir() {
			srcs = appendSource(srcs, e.Name(), filepath.Join(profiles, e.Name()))
		}
	}
	return appendSource(srcs, OutsideAide, data), nil
}

func appendSource(srcs []Source, label, dir string) []Source {
	s := Source{Label: label, DBPath: filepath.Join(dir, "history.db"), RecallDB: filepath.Join(dir, "recall.db")}
	// Lstat: a symlink planted in a profile's writable dir must not make
	// its row report (and the total count again) another database.
	info, err := os.Lstat(s.DBPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return srcs
	case err != nil:
		s.Err = err.Error()
	case !info.Mode().IsRegular():
		s.Err = "history.db is not a regular file"
	}
	return append(srcs, s)
}

// Runner runs rtk with args and the child's whole env.
type Runner func(args, env []string, stdout, stderr io.Writer) error

// Row is one source's result.
type Row struct {
	Label   string
	Summary Summary
	Err     string
}

// Collect runs rtk gain --format json for every source and sums the
// rows that read. baseEnv is the child's env before the source's
// RTK_DB_PATH and RTK_RECALL_DB replace any inherited value.
func Collect(srcs []Source, run Runner, baseEnv []string) ([]Row, Summary) {
	var rows []Row
	var total Summary
	for _, s := range srcs {
		row := Row{Label: s.Label, Err: s.Err}
		if row.Err == "" {
			row.Summary, row.Err = gain(s, run, baseEnv)
		}
		if row.Err == "" {
			total.Add(row.Summary)
		}
		rows = append(rows, row)
	}
	return rows, total
}

func gain(s Source, run Runner, baseEnv []string) (Summary, string) {
	env := WithEnv(baseEnv, map[string]string{"RTK_DB_PATH": s.DBPath, "RTK_RECALL_DB": s.RecallDB})
	var stdout, stderr bytes.Buffer
	if err := run([]string{"gain", "--format", "json"}, env, &stdout, &stderr); err != nil {
		if line := firstLine(stderr.String()); line != "" {
			return Summary{}, line
		}
		return Summary{}, err.Error()
	}
	var out struct {
		Summary *Summary `json:"summary"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		return Summary{}, "unexpected rtk output: " + err.Error()
	}
	if out.Summary == nil {
		return Summary{}, "rtk output has no summary"
	}
	return *out.Summary, ""
}

// WithEnv is env with each key in set replaced (or added).
func WithEnv(env []string, set map[string]string) []string {
	out := make([]string, 0, len(env)+len(set))
	for _, kv := range env {
		if k, _, _ := strings.Cut(kv, "="); !hasKey(set, k) {
			out = append(out, kv)
		}
	}
	for k, v := range set {
		out = append(out, k+"="+v)
	}
	return out
}

func hasKey(m map[string]string, k string) bool {
	_, ok := m[k]
	return ok
}

func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

// WriteTable prints one line per row and a Total line, then the reason
// for each row that could not be read.
func WriteTable(w io.Writer, rows []Row, total Summary) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	// AlignRight pads every cell on the left; padding labels to one
	// width keeps the Profile column left-aligned.
	width := len("Total")
	for _, r := range rows {
		width = max(width, len(r.Label))
	}
	pad := func(s string) string { return fmt.Sprintf("%-*s", width, s) }
	fmt.Fprintf(tw, "%s\tCommands\tTokens in\tTokens saved\tSavings %%\t\n", pad("Profile"))
	var failed []Row
	for _, r := range rows {
		if r.Err != "" {
			fmt.Fprintf(tw, "%s\tunreadable\t-\t-\t-\t\n", pad(r.Label))
			failed = append(failed, r)
			continue
		}
		writeLine(tw, pad(r.Label), r.Summary)
	}
	writeLine(tw, pad("Total"), total)
	_ = tw.Flush()
	if len(failed) > 0 {
		fmt.Fprintln(w)
		for _, r := range failed {
			fmt.Fprintf(w, "%s: %s\n", r.Label, r.Err)
		}
	}
}

func writeLine(w io.Writer, label string, s Summary) {
	fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%.1f%%\t\n", label, s.Commands, s.Input, s.Saved, s.SavingsPct())
}

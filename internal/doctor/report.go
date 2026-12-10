package doctor

import (
	"sort"
)

// SchemaVersion is bumped when a JSON field is renamed or removed.
const SchemaVersion = 1

// Report is what aide doctor prints, as text or JSON.
type Report struct {
	SchemaVersion int         `json:"schema_version"`
	AideVersion   string      `json:"aide_version"`
	InsideSandbox bool        `json:"inside_sandbox"`
	Directory     *Directory  `json:"directory"` // nil when the config did not load
	Counts        Counts      `json:"counts"`
	Findings      []Finding   `json:"findings"`
	FixResults    []FixResult `json:"fix_results"`
	// Why --fix must not write; not part of the JSON.
	LegacyLayout, GatewayMigration bool `json:"-"`
}

// Counts tallies findings by severity.
type Counts struct {
	Errors   int `json:"errors"`
	Warnings int `json:"warnings"`
	Tips     int `json:"tips"`
}

// Directory is what launch would use in the current directory.
type Directory struct {
	CWD           string          `json:"cwd"`
	Profile       string          `json:"profile"`
	MatchReason   string          `json:"match_reason"`
	Agent         string          `json:"agent"`
	SecretStore   string          `json:"secret_store,omitempty"`
	Capabilities  []DirCapability `json:"capabilities"`
	Guards        []string        `json:"guards"`
	Network       string          `json:"network"`
	ProjectConfig []ProjectFile   `json:"project_config"`
	// Detected are capabilities whose project markers are present.
	Detected []string `json:"detected_capabilities"`
}

// DirCapability is an active capability and the variants it uses.
type DirCapability struct {
	Name     string   `json:"name"`
	Variants []string `json:"variants"`
}

// ProjectFile is one .aide.yaml layer and its trust state.
type ProjectFile struct {
	Layer string `json:"layer"` // "local" or "inherited"
	Path  string `json:"path"`
	State string `json:"state"` // "trusted", "untrusted" or "denied"
}

var severityRank = map[Severity]int{SeverityError: 0, SeverityWarning: 1, SeverityTip: 2}

// NewReport counts and orders findings: this directory's profile first,
// then other profiles; within each, worst first.
func NewReport(version string, dir *Directory, findings []Finding) Report {
	r := Report{SchemaVersion: SchemaVersion, AideVersion: version, Directory: dir, Findings: append([]Finding{}, findings...), FixResults: []FixResult{}}
	for i := range r.Findings {
		fx := &r.Findings[i].Fix
		fx.Argv, fx.SideEffects, fx.Steps = nonNil(fx.Argv), nonNil(fx.SideEffects), nonNil(fx.Steps)
	}
	for _, f := range r.Findings {
		switch f.Severity {
		case SeverityError:
			r.Counts.Errors++
		case SeverityWarning:
			r.Counts.Warnings++
		case SeverityTip:
			r.Counts.Tips++
		}
	}
	sort.SliceStable(r.Findings, func(i, j int) bool {
		a, b := r.Findings[i], r.Findings[j]
		if r.here(a) != r.here(b) {
			return r.here(a)
		}
		if severityRank[a.Severity] != severityRank[b.Severity] {
			return severityRank[a.Severity] < severityRank[b.Severity]
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		return a.Subject < b.Subject
	})
	return r
}

// HasErrors reports whether aide doctor should exit non-zero, as
// validate does: errors only; warnings and tips never.
func (r Report) HasErrors() bool { return r.Counts.Errors > 0 }

// IsHere reports whether f concerns the current directory: its profile or
// agent, or nothing more specific (such as a config that failed to load).
func (r Report) IsHere(f Finding) bool { return r.here(f) }

// here reports whether f concerns the current directory: its profile
// or agent, or nothing more specific (such as a config that failed to
// load).
func (r Report) here(f Finding) bool {
	if r.Directory == nil || f.Profile == "" && f.ID != "config.agent-not-on-path" {
		return true
	}
	return f.Profile == r.Directory.Profile || f.ID == "config.agent-not-on-path" && f.Subject == r.Directory.Agent
}

// nonNil keeps JSON lists as [] rather than null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

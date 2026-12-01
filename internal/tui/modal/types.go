// Package modal implements the shared BubbleTea sub-models, draft state,
// EPERM VT scanner, diff/resume preview helpers, and injectable dependency
// contracts for aide's mid-session centered modal.
package modal

import (
	"context"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
)

// PathKind classifies a filesystem path rule in a DraftState.
type PathKind string

const (
	// PathKindRead grants read-only access to a path.
	PathKindRead PathKind = "read"
	// PathKindWrite grants read-write access to a path.
	PathKindWrite PathKind = "write"
	// PathKindDeny explicitly denies access to a path.
	PathKindDeny PathKind = "deny"
)

// DirectoryGrantIntent records pending agent permission-store synchronization
// (e.g., provision.DirectoryGranter) to execute only after explicit human
// confirmation when Scope != ScopeSession.
type DirectoryGrantIntent struct {
	Path   string
	Write  bool
	Revoke bool
}

// TrustFileReview describes a .aide.yaml layer for Tab 2 trust inspection.
type TrustFileReview struct {
	Path      string
	Source    string
	Status    string // "trusted" | "untrusted" | "denied"
	Target    string
	SHA256    string
	Summary   string
	DiffLines []string
	RawBytes  []byte
}

// TrustApproval records human intent to trust a reviewed .aide.yaml on apply.
type TrustApproval struct {
	Path     string
	SHA256   string
	Contents []byte
}

// DraftState holds the shared mutable ChangeSet and staging metadata across
// Tabs 1–4 and the confirmation gate.
type DraftState struct {
	Baseline        session.State
	Inspect         *sessionctl.InspectResponse
	ChangeSet       session.ChangeSet
	DirectoryGrants []DirectoryGrantIntent
	TrustApprovals  map[string]TrustApproval
	NeverAllow      []string
	HomeDir         string
	ProjectRoot     string
	RuntimeDir      string
}

// UsageScope selects whether usage reporting is scoped to the active profile
// or aggregated across all profiles.
type UsageScope string

const (
	// UsageScopeProfile reports usage for the active profile only.
	UsageScopeProfile UsageScope = "profile"
	// UsageScopeAll reports usage across all configured profiles.
	UsageScopeAll UsageScope = "all"
)

// UsageDay summarizes one day of ccusage output.
type UsageDay struct {
	Date         string
	Models       []string
	InputTokens  int64
	OutputTokens int64
	CacheTokens  int64
	TotalTokens  int64
	TotalCostUSD float64
}

// UsageReport holds parsed ccusage daily summary data or a graceful fallback
// reason when ccusage is unavailable or fails.
type UsageReport struct {
	Scope        UsageScope
	ProfileName  string
	TotalCostUSD float64
	InputTokens  int64
	OutputTokens int64
	CacheTokens  int64
	TotalTokens  int64
	Days         []UsageDay
	Warnings     []string
	Unavailable  string
}

// DiagnoseResult captures the output path or error from a zero-restart
// diagnostic report write.
type DiagnoseResult struct {
	Path string
	Err  error
}

// SessionEntry represents one discovered active aide instance in Tab 4.
type SessionEntry struct {
	Meta        sessionctl.Meta
	IsSelf      bool
	HasStaged   bool
	StagedCount int
	InspectErr  string
}

// ResumePreview describes the exact restart/resume command and conversation
// continuity warning displayed by the confirmation gate.
type ResumePreview struct {
	Command           string
	AideCmd           string
	HarnessCmd        string
	Harness           string
	HarnessSessionID  string
	FreshConversation bool
	Warning           string
}

// RuntimeDeps provides injectable backend lookups for Tab 2 (Runtime & Route).
type RuntimeDeps struct {
	ListTrustReviews func(ctx context.Context) ([]TrustFileReview, error)
	ListSecretStores func() ([]string, error)
	ListSecretKeys   func(store string) ([]string, error)
}

// UsageDeps provides injectable usage and diagnostic actions for Tab 3.
type UsageDeps struct {
	LoadUsage   func(ctx context.Context, scope UsageScope, profile string) (UsageReport, error)
	RunDiagnose func(ctx context.Context) (DiagnoseResult, error)
}

// SessionsDeps provides injectable discovery and peer inspection for Tab 4.
type SessionsDeps struct {
	SelfPID     int
	StateDir    string
	Draft       *DraftState
	Discover    func(stateDir string) ([]sessionctl.Meta, error)
	InspectPeer func(ctx context.Context, sockPath string) (sessionctl.InspectResponse, error)
}

// CustomCapabilitySpec describes a new custom capability created from an EPERM path in the modal.
type CustomCapabilitySpec struct {
	Name        string
	Description string
	Path        string
	Write       bool
}

// Deps aggregates all injectable dependencies for the full modal runner
// assembled in M5b.
type Deps struct {
	Inspect                *sessionctl.InspectResponse
	StateDir               string
	HomeDir                string
	RuntimeDir             string
	ConfigDir              string
	HostPID                int
	Runtime                RuntimeDeps
	Usage                  UsageDeps
	Sessions               SessionsDeps
	ApproveTrust           func(ctx context.Context, approvals []TrustApproval) error
	ApplyDirectoryGrants   func(ctx context.Context, grants []DirectoryGrantIntent) error
	CreateCustomCapability func(ctx context.Context, spec CustomCapabilitySpec) (capability.Capability, error)
	ValidateRestart        func(ctx context.Context, cs *session.ChangeSet) error
	OpenDashboard          func(ctx context.Context) error
	ReloadState            func(ctx context.Context) (map[string]capability.Capability, *sessionctl.InspectResponse)
}

// TabModel is the common interface implemented by modal Tabs 1–4 so the M5b
// modal shell can host tabs uniformly.
type TabModel interface {
	Init() tea.Cmd
	UpdateTab(msg tea.Msg) (TabModel, tea.Cmd)
	View(width, height int) string
	IsCapturingInput() bool
}

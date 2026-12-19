// Package modal implements the shared BubbleTea sub-models, draft state,
// EPERM VT scanner, diff/resume preview helpers, and injectable dependency
// contracts for aide's mid-session centered modal.
package modal

import (
	"context"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/transcript"
	"github.com/jskswamy/aide/internal/tui/convsearch"
	"github.com/jskswamy/aide/internal/usage"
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
	Baseline           session.State
	Inspect            *sessionctl.InspectResponse
	CapabilityRegistry map[string]capability.Capability
	StagedCapabilities map[string]session.NewCapabilitySpec
	ChangeSet          session.ChangeSet
	DirectoryGrants    []DirectoryGrantIntent
	TrustApprovals     map[string]TrustApproval
	NeverAllow         []string
	HomeDir            string
	ProjectRoot        string
	RuntimeDir         string
	// PendingResume holds a requested ResumeTarget awaiting explicit user
	// confirmation to discard staged permission/runtime edits.
	PendingResume       *session.ResumeTarget
	PendingDiscardCount int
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

// RuntimeDeps provides injectable backend lookups for Tab 2 (Agent & Provider).
type RuntimeDeps struct {
	ListTrustReviews func(ctx context.Context) ([]TrustFileReview, error)
	ListSecretStores func() ([]string, error)
	ListSecretKeys   func(store string) ([]string, error)
}

// UsageDeps provides injectable usage and diagnostic actions for Tab 3.
type UsageDeps struct {
	StateDir        string
	ConfigDir       string
	RefreshInterval time.Duration
	LoadUsage       usage.LoadUsageFunc
	RunDiagnose     func(ctx context.Context) (DiagnoseResult, error)
	Now             func() time.Time
	IsInFlight      func(cacheDir string) bool
	StatSnapshot    func(cacheDir string, scope usage.Scope) (time.Time, int64, bool)
}

// SessionsDeps provides injectable discovery, peer inspection, and Switch UI hooks for Tab 2.
type SessionsDeps struct {
	SelfPID            int
	StateDir           string
	Draft              *DraftState
	AvailableHarnesses []string
	DefaultHarness     string
	CurrentSession     *convsearch.CurrentSessionEntry
	Discover           func(stateDir string) ([]sessionctl.Meta, error)
	InspectPeer        func(ctx context.Context, sockPath string) (sessionctl.InspectResponse, error)
	LoadLocalHistory   func(ctx context.Context) transcript.ListResult
	LoadOpenCode       func(ctx context.Context) ([]transcript.SessionEntry, error)
	ValidateWorkspace  func(targetCWD string) (string, error)
	RankerSession      func() *agentquery.Session
	AskFunc            convsearch.AskFunc
	WarmFunc           func(targetHarness string) tea.Cmd
	LiveFunc           func() agentquery.LiveSnapshot
	CloseRanker        func()
}

// HandoffSource identifies a prior conversation to transfer into a target
// harness on cross-directory or cross-harness relaunch.
type HandoffSource struct {
	Harness   string
	SessionID string
	Workspace string
}

// RelaunchTarget describes a cross-directory conversation continuation request
// returned by the modal when the user selects a history entry from another directory.
type RelaunchTarget struct {
	Profile          string
	Harness          string
	HarnessSessionID string
	TargetCWD        string
	FreshSession     bool
	HandoffSource    *HandoffSource
}

// AgentQueryDeps provides injectable Permission Assistant hooks for Tab 1 (`?:ask agent`).
type AgentQueryDeps struct {
	Config  *config.Config
	Harness string
	Session func(scope session.Scope) (*agentquery.Session, agentquery.PostureSnapshot, error)
}

// StatusDeps provides injectable posture snapshot, live doctor, show_info, and
// diagnose callbacks for Tab 5 (Status & Health).
type StatusDeps struct {
	ShowInfoMode  config.ShowInfoMode
	BuildSnapshot func(ctx context.Context, draft *DraftState) *status.Snapshot
	LoadDoctor    func(ctx context.Context, draft *DraftState) (doctor.Report, error)
	CycleShowInfo func(ctx context.Context) (config.ShowInfoMode, error)
	RunDiagnose   func(ctx context.Context) (string, error)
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
	Status                 StatusDeps
	AgentQuery             AgentQueryDeps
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

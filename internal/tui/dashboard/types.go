// Package dashboard implements aide's full-screen standalone configuration
// and onboarding BubbleTea TUI (`aide config`, `aide setup`, `aide init --ui`, and
// embedded Ctrl+O handoff from the mid-session modal).
package dashboard

import (
	"context"
	"io"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/gateway"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/usageview"
	"github.com/jskswamy/aide/internal/usage"
)

// Area identifies one of the 5 dashboard sections.
type Area string

const (
	// AreaAuto selects AreaOnboarding when config.yaml is absent and
	// AreaHome (or AreaProfiles when embedded) otherwise.
	AreaAuto Area = ""
	// AreaHome hosts the self-explanatory top-level configuration home menu.
	AreaHome Area = "home"
	// AreaOnboarding hosts the 4-step Onboarding / Init Wizard.
	AreaOnboarding Area = "onboarding"
	// AreaProfiles hosts Profiles & Match Rules management.
	AreaProfiles Area = "profiles"
	// AreaCapabilities hosts Capabilities, never_allow, Guards, and Network.
	AreaCapabilities Area = "capabilities"
	// AreaProvision hosts Provisioning Sync and interactive Doctor.
	AreaProvision Area = "provision"
	// AreaUsage hosts cross-profile ccusage Spend & Token reporting.
	AreaUsage Area = "usage"
)

// ProvisionSnapshot holds a computed provisioning sync plan and metadata.
type ProvisionSnapshot struct {
	ProfileName  string
	AgentName    string
	AgentDir     string
	RequiresTTY  bool
	ForceSecrets bool
	ConfigPath   string
	ContextCfg   config.Context
	StatePath    string
	ManagedState *provision.ManagedState
	Provisioner  provision.Provisioner
	ProvContext  provision.Context
	Desired      provision.Desired
	Plan         provision.Plan
	DiffLines    []tui.DiffLine
	Warnings     []string
}

// Config configures a standalone or embedded dashboard session.
type Config struct {
	ConfigDir    string
	StateDir     string
	CWD          string
	HomeDir      string
	Version      string
	Cols         int
	Rows         int
	InitialArea  Area
	ForceInit    bool
	Embedded     bool
	UseAltScreen bool
	Input        io.Reader
	Output       io.Writer
	ResizeCh     <-chan [2]int
	ProfileHint  string
	Deps         Deps
}

// Deps provides injectable backend callbacks for testing and host integration.
// Nil fields fall back to genuine built-in backend implementations.
type Deps struct {
	// Area 1: Onboarding / Secrets / Gateway
	DiscoverAgeKey     func() (*secrets.AgeIdentity, error)
	DiscoverRecipients func() ([]secrets.AgeRecipient, error)
	GenerateAgeKey     func(targetPath string) (secrets.AgeRecipient, error)
	ScanAgents         func() []string
	SyncGateway        func(ctx context.Context, opts gateway.SyncOptions) (*gateway.SyncResult, error)

	// Area 4: Provisioning & Doctor
	LoadProvisionPlan func(ctx context.Context, cwd, configDir, homeDir, profile string, forceSecrets bool) (ProvisionSnapshot, error)
	ApplyProvision    func(ctx context.Context, snap ProvisionSnapshot) (provision.ApplyResult, error)
	LoadDoctor        func(ctx context.Context, cwd, configDir, homeDir string) (doctor.Report, error)
	RunDoctorFix      func(ctx context.Context, argv []string) (string, int, error)

	// Area 5: Usage & Spend
	LoadUsage         usage.LoadUsageFunc
	LoadUsageProfiles usageview.LoadProfilesFunc
	SetupUsage        func(cfg *config.Config, home string, in io.Reader, out io.Writer, force, interactive bool) error
}

type configReloadedMsg struct{}

type onboardAgeLoadedMsg struct {
	identity   *secrets.AgeIdentity
	recipients []secrets.AgeRecipient
	err        error
}

type onboardAppliedMsg struct {
	summary string
	err     error
}

type provisionLoadedMsg struct {
	snap ProvisionSnapshot
	err  error
}

type provisionAppliedMsg struct {
	res provision.ApplyResult
	err error
}

type doctorLoadedMsg struct {
	report doctor.Report
	err    error
}

type doctorFixDoneMsg struct {
	results     []doctor.FixResult
	report      doctor.Report
	confirmKind provConfirmKind
	queue       []doctor.Finding
	idx         int
	err         error
}

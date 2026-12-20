// Package dashboard implements aide's full-screen standalone configuration
// and setup BubbleTea SPA (`aide config`, `aide setup`, `aide init --ui`, and
// embedded handoff from the mid-session modal).
package dashboard

import (
	"context"
	"io"
	"strings"

	tea "charm.land/bubbletea/v2"
	"filippo.io/age/plugin"
	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/permchat"
	"github.com/jskswamy/aide/internal/tui/statusview"
	"github.com/jskswamy/aide/internal/tui/usageview"
	"github.com/jskswamy/aide/internal/usage"
)

// Area identifies legacy top-level dashboard sections mapped onto SPA Routes.
type Area string

const (
	// AreaAuto resolves to the default SPA route (or First-Run Setup when uninitialized).
	AreaAuto Area = ""
	// AreaHome maps to RouteProfileOverview.
	AreaHome Area = "home"
	// AreaOnboarding opens the First-Run Setup modal over RouteProfileOverview.
	AreaOnboarding Area = "onboarding"
	// AreaProfiles maps to RouteProfileGeneral.
	AreaProfiles Area = "profiles"
	// AreaCapabilities maps to RouteProfileTools.
	AreaCapabilities Area = "capabilities"
	// AreaProvision maps to RouteSystemHealth.
	AreaProvision Area = "provision"
	// AreaUsage maps to RouteSystemUsage.
	AreaUsage Area = "usage"
)

// Route identifies one of the 9 manual SPA settings routes or the decoupled
// Chat-first route (RouteProfileChat).
type Route string

const (
	// RouteProfileOverview displays a plain-English property sheet for the active profile.
	RouteProfileOverview Route = "profile/overview"
	// RouteProfileChat hosts the full-width Chat-first configuration assistant
	// (decoupled from the manual settings sidebar).
	RouteProfileChat Route = "profile/chat"
	// RouteProfileGeneral configures the active profile's agent, settings folder, default status, and auto-switch rules.
	RouteProfileGeneral Route = "profile/general"
	// RouteProfileTools manages enabled built-in and custom tools & integrations.
	RouteProfileTools Route = "profile/tools"
	// RouteProfileProviders manages AI providers, endpoints, and encrypted keys.
	RouteProfileProviders Route = "profile/providers"
	// RouteProfileAccess configures folder, environment variable, and built-in isolation protections.
	RouteProfileAccess Route = "profile/access"
	// RouteSharedBlocked manages global folders and environment variables always blocked across all profiles.
	RouteSharedBlocked Route = "shared/blocked"
	// RouteSharedPresets manages reusable named isolation presets shared across profiles.
	RouteSharedPresets Route = "shared/presets"
	// RouteSystemHealth displays profile health checks, sync plan/apply, and preferences/multiplexer settings.
	RouteSystemHealth Route = "system/health"
	// RouteSystemUsage displays usage & cost reporting synced to the active profile.
	RouteSystemUsage Route = "system/usage"
)

// FocusPane tracks keyboard focus between the navigation sidebar/drawer and the active view canvas.
type FocusPane int

const (
	// FocusSidebar focuses the 9-route navigation sidebar (or narrow drawer).
	FocusSidebar FocusPane = iota
	// FocusCanvas focuses the active route's main workspace.
	FocusCanvas
)

// AccessTab selects a sub-section within Access & Isolation.
type AccessTab int

const (
	// AccessFolders shows allowed and blocked folder rules.
	AccessFolders AccessTab = iota
	// AccessEnv shows allowed and blocked environment variable key rules.
	AccessEnv
	// AccessProtections shows plain-English protection toggles, network mode, and subprocess controls.
	AccessProtections
	accessTabCount
)

// HealthTab selects a sub-section within Health & Sync.
type HealthTab int

const (
	// HealthTabDoctor shows scoped health findings, fix jumps, and auto-fixes.
	HealthTabDoctor HealthTab = iota
	// HealthTabSync shows profile skills/MCP/hooks sync plan & apply.
	HealthTabSync
	// HealthTabPrefs shows global preferences, statusline, and multiplexer settings.
	HealthTabPrefs
	healthTabCount
)

// ToolCategory filters tools inside Tools & Integrations.
type ToolCategory int

const (
	// ToolCatAll displays every non-retired tool.
	ToolCatAll ToolCategory = iota
	// ToolCatEnabled displays tools enabled on the active profile.
	ToolCatEnabled
	// ToolCatCloud displays cloud provider and cluster tools.
	ToolCatCloud
	// ToolCatDev displays language toolchains and developer utilities.
	ToolCatDev
	// ToolCatSystem displays system, container, SSH, multiplexer, and network tools.
	ToolCatSystem
	// ToolCatCustom displays user-defined custom tools.
	ToolCatCustom
	toolCatCount
)

type routeGroup string

const (
	routeGroupProfile     routeGroup = "PROFILE"
	routeGroupAllProfiles routeGroup = "ALL PROFILES"
	routeGroupSystem      routeGroup = "SYSTEM"
)

type routeSpec struct {
	id    Route
	group routeGroup
	label string
}

var spaRoutes = []routeSpec{
	{id: RouteProfileOverview, group: routeGroupProfile, label: "Overview"},
	{id: RouteProfileGeneral, group: routeGroupProfile, label: "General & Auto-Switch"},
	{id: RouteProfileTools, group: routeGroupProfile, label: "Tools & Integrations"},
	{id: RouteProfileProviders, group: routeGroupProfile, label: "AI Providers & Keys"},
	{id: RouteProfileAccess, group: routeGroupProfile, label: "Access & Isolation"},
	{id: RouteSharedBlocked, group: routeGroupAllProfiles, label: "Always Blocked"},
	{id: RouteSharedPresets, group: routeGroupAllProfiles, label: "Isolation Presets"},
	{id: RouteSystemHealth, group: routeGroupSystem, label: "Health & Sync"},
	{id: RouteSystemUsage, group: routeGroupSystem, label: "Usage & Cost"},
}

// AllRoutes returns all 9 manual SPA routes in sidebar display order.
func AllRoutes() []Route {
	out := make([]Route, len(spaRoutes))
	for i, r := range spaRoutes {
		out[i] = r.id
	}
	return out
}

// IsValid reports whether r is one of the recognized SPA routes (including the
// decoupled Chat-first route RouteProfileChat).
func (r Route) IsValid() bool {
	if r == RouteProfileChat {
		return true
	}
	for _, spec := range spaRoutes {
		if spec.id == r {
			return true
		}
	}
	return false
}

// RouteForDoctorFinding deterministically maps a Doctor Finding.ID to the
// plain-English SPA route where the finding can be resolved.
func RouteForDoctorFinding(id string) (Route, bool) {
	switch {
	case id == "project.parse-failed":
		return "", false
	case strings.HasPrefix(id, "credential."),
		strings.HasPrefix(id, "gateway."),
		strings.HasPrefix(id, "secret."),
		strings.HasPrefix(id, "config.secret-"),
		id == "config.template-invalid":
		return RouteProfileProviders, true
	case strings.HasPrefix(id, "sandbox."),
		strings.HasPrefix(id, "config.sandbox-"):
		return RouteProfileAccess, true
	case strings.HasPrefix(id, "capability."),
		strings.HasPrefix(id, "cap."):
		return RouteProfileTools, true
	case strings.HasPrefix(id, "provision."),
		strings.HasPrefix(id, "skillshare."):
		return RouteSystemHealth, true
	case id == "config.unknown-agent",
		id == "config.no-match-rules",
		id == "config.agent-not-on-path",
		id == "agent.not-found",
		strings.HasPrefix(id, "profile."),
		strings.HasPrefix(id, "project."),
		strings.HasPrefix(id, "selection."):
		return RouteProfileGeneral, true
	default:
		return "", false
	}
}

// RouteForStatusSection maps a statusview.TargetSection jump target to its SPA Route.
func RouteForStatusSection(sec statusview.TargetSection) Route {
	switch sec {
	case statusview.SectionGeneral:
		return RouteProfileGeneral
	case statusview.SectionProviders:
		return RouteProfileProviders
	case statusview.SectionAccess:
		return RouteProfileAccess
	case statusview.SectionTools:
		return RouteProfileTools
	case statusview.SectionHealth:
		return RouteSystemHealth
	default:
		return RouteProfileOverview
	}
}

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
	ConfigDir      string
	StateDir       string
	CWD            string
	ProjectRoot    string
	HomeDir        string
	Version        string
	Cols           int
	Rows           int
	InitialRoute   Route
	InitialArea    Area // Legacy compatibility alias when InitialRoute is empty.
	OpenSetupModal bool
	ForceOverwrite bool
	ForceInit      bool // Legacy compatibility alias for ForceOverwrite.
	Manual         bool // Open Manual Settings directly (skip Chat-first landing).
	Embedded       bool
	UseAltScreen   bool
	NoColor        *bool // Optional explicit NO_COLOR override; nil reads os.Getenv("NO_COLOR").
	Input          io.Reader
	Output         io.Writer
	ResizeCh       <-chan [2]int
	ProfileHint    string
	AgentOverride  string // Optional --agent override for Ask Agent chat in aide config.
	Deps           Deps
}

// Deps provides injectable backend callbacks for testing and host integration.
// Nil fields fall back to genuine built-in backend implementations.
type Deps struct {
	// TrustStore overrides the trust store used to gate project .aide.yaml layers.
	TrustStore *trust.Store

	// First-Run Setup / Secrets / AI Providers
	DiscoverAgeKey     func() (*secrets.AgeIdentity, error)
	DiscoverRecipients func() ([]secrets.AgeRecipient, error)
	DiscoverYubiKey    func() ([]string, error)
	GenerateAgeKey     func(targetPath string) (secrets.AgeRecipient, error)
	ScanAgents         func() []string
	LookPath           func(file string) (string, error)
	PrepareSecretKeys  func(storePath string, kv map[string][]byte, recipients []string, ui *plugin.ClientUI) ([]byte, [32]byte, bool, error)

	// Health & Sync
	LoadProvisionPlan       func(ctx context.Context, cwd, configDir, homeDir, profile string, forceSecrets bool) (ProvisionSnapshot, error)
	LoadProvisionPlanWithUI func(ctx context.Context, cwd, configDir, homeDir, profile string, forceSecrets bool, ui *plugin.ClientUI) (ProvisionSnapshot, error)
	ApplyProvision          func(ctx context.Context, snap ProvisionSnapshot) (provision.ApplyResult, error)
	LoadDoctor              func(ctx context.Context, cwd, configDir, homeDir string) (doctor.Report, error)
	RunDoctorFix            func(ctx context.Context, argv []string) (string, int, error)
	OpenEditor              func(file string, line int) tea.Cmd
	LoadRecentDiagnose      func(cwd, stateDir string) *status.DiagnoseSummary

	// Usage & Cost
	LoadUsage         usage.LoadUsageFunc
	LoadUsageProfiles usageview.LoadProfilesFunc
	SetupUsage        func(cfg *config.Config, home string, in io.Reader, out io.Writer, force, interactive bool) error

	// Permission Assistant (`?:ask agent`)
	AgentQuery         func(cfg *config.Config, profileName, projectRoot, homeDir string, posture agentquery.PostureSnapshot) (*agentquery.Session, error)
	PostureBuilder     func(cfg *config.Config, profileName, projectRoot, homeDir string) agentquery.PostureSnapshot
	OnProfileSwitch    func(profile string)
	ExtractLockedStore func(err error) (permchat.LockedStoreInfo, bool)
	UnlockStore        func(ctx context.Context, storePath string) error
}

type configReloadedMsg struct{}

type onboardApplyRequestedMsg struct{}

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
	recent *status.DiagnoseSummary
	err    error
}

type doctorFixDoneMsg struct {
	results []doctor.FixResult
	report  doctor.Report
	hasRep  bool
	err     error
}

type navigateRouteMsg struct {
	route   Route
	focus   FocusPane
	profile string
}

type ruleDomain int

const (
	ruleDomainFolder ruleDomain = iota
	ruleDomainEnv
)

type openModalRequestMsg struct {
	kind spaModalKind
}

type openReviewModalMsg struct{}

type openMatchModalMsg struct {
	isGit   bool
	editIdx int
	initial string
}

type openDeleteToolConfirmMsg struct {
	toolName string
	profiles []string
}

type openAddProviderModalMsg struct{}

type openTokenModalMsg struct {
	gwName string
}

type openNewPresetModalMsg struct {
	renameTarget string
}

type openPermChatMsg struct{}

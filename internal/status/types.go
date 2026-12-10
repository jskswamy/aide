// Package status defines the canonical read-only status snapshot DTOs shared
// across CLI status/which commands, pre-launch HUD, mid-session modal, and
// TUI status views.
package status

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/display"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/ui"
)

// PostureAlert highlights a security or operational posture condition that
// deserves immediate operator attention.
type PostureAlert struct {
	Severity string `json:"severity"` // "error" | "warning"
	Code     string `json:"code"`
	Message  string `json:"message"`
	NextStep string `json:"next_step,omitempty"`
}

// LiveSessionInfo summarizes an active aide session discovered from sessionctl.
type LiveSessionInfo struct {
	PID           int    `json:"pid"`
	AideSessionID string `json:"aide_session_id"`
	Profile       string `json:"profile,omitempty"`
	Harness       string `json:"harness"`
	CWD           string `json:"cwd,omitempty"`
	StartTime     int64  `json:"start_time"`
	Current       bool   `json:"current,omitempty"`
	Generation    int    `json:"generation,omitempty"`
}

// DiagnoseSummary describes a recent post-mortem report from the diagnose cache.
type DiagnoseSummary struct {
	Path           string    `json:"path"`
	Timestamp      time.Time `json:"timestamp"`
	Classification string    `json:"classification,omitempty"`
	Summary        string    `json:"summary,omitempty"`
	Excerpt        string    `json:"excerpt,omitempty"`
}

// ProjectLayerStatus describes one discovered .aide.yaml layer and its trust state.
type ProjectLayerStatus struct {
	Layer  string `json:"layer"`
	Path   string `json:"path"`
	State  string `json:"state"`
	Target string `json:"target,omitempty"`
}

// GuardDetail aliases ui.GuardDisplay for callers inspecting active or skipped guards.
type GuardDetail = ui.GuardDisplay

// Snapshot is the canonical resolved posture for a directory, profile, and
// optional live session.
type Snapshot struct {
	CWD                  string                 `json:"cwd,omitempty"`
	ProjectRoot          string                 `json:"project_root,omitempty"`
	Profile              string                 `json:"profile,omitempty"`
	ProfileIcon          string                 `json:"profile_icon,omitempty"`
	MatchReason          string                 `json:"match_reason,omitempty"`
	ProfileSource        string                 `json:"profile_source,omitempty"`
	Agent                string                 `json:"agent,omitempty"`
	AgentIcon            string                 `json:"agent_icon,omitempty"`
	AgentBinaryPath      string                 `json:"agent_binary_path,omitempty"`
	AgentFound           bool                   `json:"agent_found,omitempty"`
	Harness              string                 `json:"harness,omitempty"`
	HarnessSource        string                 `json:"harness_source,omitempty"`
	HarnessConfigDir     string                 `json:"harness_config_dir,omitempty"`
	AvailableHarnesses   []ui.HarnessOption     `json:"available_harnesses,omitempty"`
	AuthMode             string                 `json:"auth_mode,omitempty"`
	CredentialSource     string                 `json:"credential_source,omitempty"`
	CredentialSelection  []string               `json:"credential_selection,omitempty"`
	Credentials          []ui.CredentialInfo    `json:"credentials,omitempty"`
	GatewayChoices       []ui.CredentialInfo    `json:"gateway_choices,omitempty"`
	AvailableGateways    []ui.GatewayOption     `json:"available_gateways,omitempty"`
	CredentialError      string                 `json:"credential_error,omitempty"`
	SecretStore          string                 `json:"secret_store,omitempty"`
	SecretKeyCount       int                    `json:"secret_key_count,omitempty"`
	SecretKeys           []string               `json:"secret_keys,omitempty"`
	ProjectLayers        []ui.TrustInfo         `json:"project_layers,omitempty"`
	ProjectLayerStatuses []ProjectLayerStatus   `json:"project_layer_statuses,omitempty"`
	InheritedGrants      []ui.InheritedGrant    `json:"inherited_grants,omitempty"`
	SandboxDisabled      bool                   `json:"sandbox_disabled,omitempty"`
	SandboxResolveErr    string                 `json:"sandbox_resolve_err,omitempty"`
	PolicyLoadErr        string                 `json:"policy_load_err,omitempty"`
	IsolationTier        *sandbox.IsolationTier `json:"isolation_tier,omitempty"`
	NetworkMode          string                 `json:"network_mode,omitempty"`
	AllowPorts           []int                  `json:"allow_ports,omitempty"`
	ActiveGuards         []ui.GuardDisplay      `json:"active_guards,omitempty"`
	SkippedGuards        []ui.GuardDisplay      `json:"skipped_guards,omitempty"`
	OptInGuardsOff       []string               `json:"opt_in_guards_off,omitempty"`
	GuardHints           []string               `json:"guard_hints,omitempty"`
	ExtraWritable        []string               `json:"extra_writable,omitempty"`
	ExtraReadable        []string               `json:"extra_readable,omitempty"`
	ExtraDenied          []string               `json:"extra_denied,omitempty"`
	NeverAllowPaths      []string               `json:"never_allow_paths,omitempty"`
	Capabilities         []ui.CapabilityDisplay `json:"capabilities,omitempty"`
	DisabledCaps         []ui.CapabilityDisplay `json:"disabled_caps,omitempty"`
	SuggestedCaps        []ui.CapabilityDisplay `json:"suggested_caps,omitempty"`
	EnvItems             []ui.EnvItem           `json:"env_items,omitempty"`
	CredentialWarnings   []string               `json:"credential_warnings,omitempty"`
	CompositionWarnings  []string               `json:"composition_warnings,omitempty"`
	AutoApprove          bool                   `json:"auto_approve,omitempty"`
	ProvisionDrift       provision.DriftKind    `json:"provision_drift,omitempty"`
	ProvisionDriftMsg    string                 `json:"provision_drift_msg,omitempty"`
	PreLaunchNotices     []string               `json:"pre_launch_notices,omitempty"`
	LiveSessions         []LiveSessionInfo      `json:"live_sessions,omitempty"`
	RecentDiagnose       *DiagnoseSummary       `json:"recent_diagnose,omitempty"`
	PostureAlerts        []PostureAlert         `json:"posture_alerts,omitempty"`
	InsideSandbox        bool                   `json:"inside_sandbox,omitempty"`
	DegradedFromEnv      bool                   `json:"degraded_from_env,omitempty"`
}

// HasFreshGrant reports whether any active capability carries a fresh consent grant.
func (s *Snapshot) HasFreshGrant() bool {
	if s == nil {
		return false
	}
	for _, c := range s.Capabilities {
		if c.FreshGrant {
			return true
		}
	}
	return false
}

// ToBannerData converts s to ui.BannerData while preserving JSON compatibility
// with `aide which --format json`.
func (s *Snapshot) ToBannerData() *ui.BannerData {
	if s == nil {
		return &ui.BannerData{}
	}

	data := &ui.BannerData{
		ContextName:         s.Profile,
		MatchReason:         s.MatchReason,
		AgentName:           s.Agent,
		AgentPath:           s.AgentBinaryPath,
		SecretName:          s.SecretStore,
		SecretKeys:          slices.Clone(s.SecretKeys),
		ContextIcon:         s.ProfileIcon,
		AgentIcon:           s.AgentIcon,
		EnvItems:            slices.Clone(s.EnvItems),
		Credentials:         slices.Clone(s.Credentials),
		AuthMode:            s.AuthMode,
		Harness:             s.Harness,
		GatewayChoices:      slices.Clone(s.GatewayChoices),
		ProfileSource:       s.ProfileSource,
		HarnessSource:       s.HarnessSource,
		CredentialSource:    s.CredentialSource,
		CredentialSelection: slices.Clone(s.CredentialSelection),
		InheritedGrants:     slices.Clone(s.InheritedGrants),
		Yolo:                s.AutoApprove,
		AutoApprove:         s.AutoApprove,
		Capabilities:        slices.Clone(s.Capabilities),
		DisabledCaps:        slices.Clone(s.DisabledCaps),
		SuggestedCaps:       slices.Clone(s.SuggestedCaps),
		CompWarnings:        slices.Clone(s.CompositionWarnings),
		ExtraWritable:       slices.Clone(s.ExtraWritable),
		ExtraReadable:       slices.Clone(s.ExtraReadable),
		ExtraDenied:         slices.Clone(s.ExtraDenied),
		HarnessConfigDir:    s.HarnessConfigDir,
		AvailableHarnesses:  slices.Clone(s.AvailableHarnesses),
		AvailableGateways:   slices.Clone(s.AvailableGateways),
	}

	if len(s.Capabilities) > 0 {
		data.NeverAllow = slices.Clone(s.NeverAllowPaths)
	}
	if s.IsolationTier != nil {
		tier := *s.IsolationTier
		data.IsolationTier = &tier
	}

	var trustFiles []ui.TrustInfo
	for _, tf := range s.ProjectLayers {
		if tf.Status != "" && tf.Status != "trusted" {
			trustFiles = append(trustFiles, tf)
		}
	}
	if len(trustFiles) > 0 {
		data.TrustFiles = trustFiles
		data.Trust = &data.TrustFiles[0]
	}

	if s.SandboxDisabled {
		data.Sandbox = &ui.SandboxInfo{Disabled: true}
	} else if s.SandboxResolveErr == "" && (s.NetworkMode != "" || len(s.ActiveGuards) > 0 || len(s.SkippedGuards) > 0 || len(s.OptInGuardsOff) > 0 || len(s.GuardHints) > 0) {
		si := &ui.SandboxInfo{
			Network:   display.NetworkDisplayName(s.NetworkMode),
			Active:    slices.Clone(s.ActiveGuards),
			Skipped:   slices.Clone(s.SkippedGuards),
			Available: slices.Clone(s.OptInGuardsOff),
			Hints:     slices.Clone(s.GuardHints),
		}
		if len(s.AllowPorts) > 0 {
			portStrs := make([]string, len(s.AllowPorts))
			for i, p := range s.AllowPorts {
				portStrs[i] = strconv.Itoa(p)
			}
			si.Ports = strings.Join(portStrs, ", ")
		}
		data.Sandbox = si
	}

	data.Warnings = slices.Clone(s.PreLaunchNotices)
	for _, extra := range []string{s.CredentialError, s.ProvisionDriftMsg} {
		if extra != "" && !slices.Contains(data.Warnings, extra) {
			data.Warnings = append(data.Warnings, extra)
		}
	}

	return data
}

package sessionctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/session"
)

// SchemaVersion is the schema version for sessionctl metadata and API payloads.
const SchemaVersion = 1

// TimeFromStartTimestamp converts a Meta.StartTime value (microseconds since
// epoch from ProcessStartTime/UnixMicro, or seconds in synthetic records) into
// a UTC time.Time safe for JSON marshaling.
func TimeFromStartTimestamp(ts int64) time.Time {
	if ts <= 0 {
		return time.Time{}
	}
	if ts >= 1_000_000_000_000_000_000 {
		return time.Unix(0, ts).UTC()
	}
	if ts >= 1_000_000_000_000 {
		return time.UnixMicro(ts).UTC()
	}
	return time.Unix(ts, 0).UTC()
}

// Panes records multiplexer pane/block identifiers captured from the outer
// environment prior to envscrub. All 6 JSON keys are always emitted (no omitempty).
type Panes struct {
	RexBlock    string `json:"rex_block"`
	HerdrPane   string `json:"herdr_pane"`
	TmuxPane    string `json:"tmux_pane"`
	WeztermPane string `json:"wezterm_pane"`
	ZellijPane  string `json:"zellij_pane"`
	KittyWindow string `json:"kitty_window"`
}

// CapturePanesFromEnv extracts all 6 multiplexer pane identifiers from getenv.
// When getenv is nil, os.Getenv is used.
func CapturePanesFromEnv(getenv func(string) string) Panes {
	if getenv == nil {
		getenv = os.Getenv
	}
	herdr := getenv("HERDR_PANE_ID")
	if herdr == "" {
		herdr = getenv("HERDR_PANE")
	}
	return Panes{
		RexBlock:    getenv("REX_BLOCK"),
		HerdrPane:   herdr,
		TmuxPane:    getenv("TMUX_PANE"),
		WeztermPane: getenv("WEZTERM_PANE"),
		ZellijPane:  getenv("ZELLIJ_PANE_ID"),
		KittyWindow: getenv("KITTY_WINDOW_ID"),
	}
}

// IsEmpty reports whether all 6 multiplexer pane identifiers are empty.
func (p Panes) IsEmpty() bool {
	return p.RexBlock == "" &&
		p.HerdrPane == "" &&
		p.TmuxPane == "" &&
		p.WeztermPane == "" &&
		p.ZellijPane == "" &&
		p.KittyWindow == ""
}

// Matches reports whether paneID is non-empty and matches any recorded pane identifier.
func (p Panes) Matches(paneID string) bool {
	if paneID == "" {
		return false
	}
	return paneID == p.RexBlock ||
		paneID == p.HerdrPane ||
		paneID == p.TmuxPane ||
		paneID == p.WeztermPane ||
		paneID == p.ZellijPane ||
		paneID == p.KittyWindow
}

// Meta is the per-instance discovery record written to ctl/<pid>/meta.json.
type Meta struct {
	SchemaVersion    int    `json:"schema_version"`
	PID              int    `json:"pid"`
	StartTime        int64  `json:"start_time"`
	AideSessionID    string `json:"aide_session_id"`
	Socket           string `json:"socket"`
	CWD              string `json:"cwd"`
	ProjectRoot      string `json:"project_root"`
	Profile          string `json:"profile,omitempty"`
	Harness           string `json:"harness"`
	HarnessSessionID  string `json:"harness_session_id,omitempty"`
	ConversationStore string `json:"conversation_store,omitempty"`
	TTY               string `json:"tty,omitempty"`
	Panes             Panes  `json:"panes"`
}

// CapabilitySummary describes an active, suggested, or available capability without secrets.
type CapabilitySummary struct {
	Name            string   `json:"name"`
	Description     string   `json:"description,omitempty"`
	Source          string   `json:"source,omitempty"`
	Variants        []string `json:"variants,omitempty"`
	DefaultVariants []string `json:"default_variants,omitempty"`
	ReadablePaths   []string `json:"readable_paths,omitempty"`
	WritablePaths   []string `json:"writable_paths,omitempty"`
	DetectionHint   string   `json:"detection_hint,omitempty"`
}

// GatewaySummary describes a configured gateway without secret values.
type GatewaySummary struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind,omitempty"`
	URL       string   `json:"url,omitempty"`
	Store     string   `json:"store,omitempty"`
	Key       string   `json:"key,omitempty"`
	Harnesses []string `json:"harnesses,omitempty"`
	Active    bool     `json:"active,omitempty"`
}

// GuardSummary describes a sandbox guard and whether it is currently active.
type GuardSummary struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Active bool   `json:"active"`
}

// TrustSummary describes the trust status of a .aide.yaml file.
type TrustSummary struct {
	Status string `json:"status"`
	Path   string `json:"path"`
}

// InspectPolicy summarizes the effective, secret-free runtime policy.
type InspectPolicy struct {
	Profile           string                 `json:"profile,omitempty"`
	MatchReason       string                 `json:"match_reason,omitempty"`
	Harness           string                 `json:"harness"`
	HarnessConfigDir  string                 `json:"harness_config_dir,omitempty"`
	Gateway           string                 `json:"gateway,omitempty"`
	AutoApprove       bool                   `json:"auto_approve"`
	SandboxDisabled   bool                   `json:"sandbox_disabled,omitempty"`
	IsolationTier     *sandbox.IsolationTier `json:"isolation_tier,omitempty"`
	NetworkMode       string                 `json:"network_mode"`
	AllowPorts        []int                  `json:"allow_ports,omitempty"`
	ActiveCaps        []CapabilitySummary    `json:"active_caps,omitempty"`
	DisabledCaps      []string               `json:"disabled_caps,omitempty"`
	SuggestedCaps     []CapabilitySummary    `json:"suggested_caps,omitempty"`
	ActiveGuards      []string               `json:"active_guards,omitempty"`
	SkippedGuards     []string               `json:"skipped_guards,omitempty"`
	GuardOverrides    []string               `json:"guard_overrides,omitempty"`
	Unguarded         []string               `json:"unguarded,omitempty"`
	AvailableGuards   []string               `json:"available_guards,omitempty"`
	InheritedGrants   []string               `json:"inherited_grants,omitempty"`
	ReadablePaths     []string               `json:"readable_paths,omitempty"`
	WritablePaths     []string               `json:"writable_paths,omitempty"`
	DeniedPaths       []string               `json:"denied_paths,omitempty"`
	NeverAllow        []string               `json:"never_allow,omitempty"`
	EnvNames          []string               `json:"env_names,omitempty"`
	BlockedEnvVars    []string               `json:"blocked_env_vars,omitempty"`
	CredWarnings      []string               `json:"cred_warnings,omitempty"`
	SecretRefNames    []string               `json:"secret_ref_names,omitempty"`
	TrustFiles        []TrustSummary         `json:"trust_files,omitempty"`
	ProvisionDrift    string                 `json:"provision_drift,omitempty"`
	ProvisionDriftMsg string                 `json:"provision_drift_msg,omitempty"`
	Generation        int                    `json:"generation,omitempty"`
	StartTime         time.Time              `json:"start_time,omitempty"`
	ShowInfo          string                 `json:"show_info,omitempty"`
	ConfigDrift       bool                   `json:"config_drift,omitempty"`
}

// InspectAvailable lists all available capabilities, gateways, harnesses, guards, and network modes.
type InspectAvailable struct {
	Capabilities         []CapabilitySummary `json:"capabilities,omitempty"`
	Gateways             []GatewaySummary    `json:"gateways,omitempty"`
	Harnesses            []string            `json:"harnesses,omitempty"`
	Guards               []GuardSummary      `json:"guards,omitempty"`
	NetworkModes         []string            `json:"network_modes,omitempty"`
	DefaultHarnessSwitch string              `json:"default_harness_switch,omitempty"`
}

// InspectResponse is returned by GET /v1/inspect.
type InspectResponse struct {
	SchemaVersion int                `json:"schema_version"`
	Meta          Meta               `json:"meta"`
	Generation    int                `json:"generation"`
	ChildPID      int                `json:"child_pid"`
	HostState     string             `json:"host_state"`
	State         session.State      `json:"state"`
	Staged        *session.ChangeSet `json:"staged,omitempty"`
	StagedHash    string             `json:"staged_hash,omitempty"`
	Effective     InspectPolicy      `json:"effective"`
	Available     InspectAvailable   `json:"available"`
}

// StageRequest is accepted by POST /v1/stage in either wrapped form
// ({"change_set": {...}, "open_modal": true}) or flat ChangeSet form
// ({"with_caps": [...], "open_modal": true}).
type StageRequest struct {
	ChangeSet session.ChangeSet `json:"change_set"`
	OpenModal bool              `json:"open_modal,omitempty"`
}

// UnmarshalJSON decodes either wrapped {"change_set": ...} or flat ChangeSet JSON
// with optional top-level "open_modal".
func (r *StageRequest) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if _, wrapped := raw["change_set"]; wrapped {
		type wrappedStage struct {
			ChangeSet session.ChangeSet `json:"change_set"`
			OpenModal bool              `json:"open_modal,omitempty"`
		}
		var ws wrappedStage
		if err := decodeStrictJSON(data, &ws); err != nil {
			return err
		}
		r.ChangeSet = ws.ChangeSet
		r.OpenModal = ws.OpenModal
		return nil
	}

	type flatStage struct {
		session.ChangeSet
		OpenModal bool `json:"open_modal,omitempty"`
	}
	var fs flatStage
	if err := decodeStrictJSON(data, &fs); err != nil {
		return err
	}
	r.ChangeSet = fs.ChangeSet
	r.OpenModal = fs.OpenModal
	return nil
}

// StageResponse is returned by POST /v1/stage.
type StageResponse struct {
	SchemaVersion int               `json:"schema_version"`
	PID           int               `json:"pid"`
	Staged        session.ChangeSet `json:"staged"`
	ChangeSetHash string            `json:"change_set_hash"`
	ModalOpened   bool              `json:"modal_opened,omitempty"`
}

// ApplyRequest represents the wrapped payload form for POST /v1/apply.
type ApplyRequest struct {
	ChangeSet          *session.ChangeSet `json:"change_set,omitempty"`
	ChangeSetHash      string             `json:"change_set_hash,omitempty"`
	ExpectedStagedHash string             `json:"expected_staged_hash,omitempty"`
	HMAC               string             `json:"hmac,omitempty"`
}

type expectedStagedHashCtxKey struct{}

// WithExpectedStagedHash attaches the expected server staged ChangeSet hash to
// ctx so Controller.Apply can reject apply requests when staging changed after
// the caller inspected it.
func WithExpectedStagedHash(ctx context.Context, hash string) context.Context {
	if hash == "" {
		return ctx
	}
	return context.WithValue(ctx, expectedStagedHashCtxKey{}, hash)
}

// ExpectedStagedHashFromContext returns the expected staged ChangeSet hash
// attached by WithExpectedStagedHash, or "".
func ExpectedStagedHashFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(expectedStagedHashCtxKey{}).(string)
	return v
}

// ApplyResponse is returned by POST /v1/apply.
type ApplyResponse struct {
	SchemaVersion int           `json:"schema_version"`
	PID           int           `json:"pid"`
	Generation    int           `json:"generation"`
	ChildPID      int           `json:"child_pid"`
	ChangeSetHash string        `json:"change_set_hash"`
	State         session.State `json:"state"`
}

// DiscardResponse is returned by POST /v1/discard.
type DiscardResponse struct {
	SchemaVersion int  `json:"schema_version"`
	PID           int  `json:"pid"`
	Discarded     bool `json:"discarded"`
}

// OpenModalRequest is accepted by POST /v1/open-modal to open the in-pane
// modal targeting a specific tab and optional sub-section.
type OpenModalRequest struct {
	Tab     string `json:"tab,omitempty"`
	Section string `json:"section,omitempty"`
}

// OpenModalResponse is returned by POST /v1/open-modal.
type OpenModalResponse struct {
	SchemaVersion int    `json:"schema_version"`
	PID           int    `json:"pid"`
	Opened        bool   `json:"opened"`
	State         string `json:"state,omitempty"`
	Tab           string `json:"tab,omitempty"`
	Section       string `json:"section,omitempty"`
}

// NormalizeModalTarget validates and canonicalizes modal tab and section names,
// resolving friendly aliases (e.g. "tools"->"permissions", "agent"->"runtime",
// "doctor"/"health"->tab="status", section="health").
func NormalizeModalTarget(tab, section string) (string, string, error) {
	rawTab := strings.ToLower(strings.TrimSpace(tab))
	rawSec := strings.ToLower(strings.TrimSpace(section))

	var normTab string
	switch rawTab {
	case "":
		normTab = ""
	case "permissions", "perm", "tools", "tool", "folders", "caps", "capabilities", "sandbox":
		normTab = "permissions"
	case "runtime", "rt", "agent", "provider", "providers", "gateway", "gateways":
		normTab = "runtime"
	case "usage", "cost":
		normTab = "usage"
	case "switch", "sessions", "session", "history":
		normTab = "switch"
	case "status", "posture":
		normTab = "status"
	case "doctor", "health":
		normTab = "status"
		if rawSec == "" {
			rawSec = "health"
		}
	case "ask", "chat", "assistant":
		normTab = "ask"
	default:
		return "", "", fmt.Errorf("unknown modal tab %q (valid: ask, switch, permissions, runtime, usage, status)", tab)
	}

	if rawSec == "" {
		return normTab, "", nil
	}

	if normTab == "" {
		switch rawSec {
		case "capabilities", "caps", "paths", "sandbox", "guards", "network":
			normTab = "permissions"
		case "overview", "gateways", "gateway", "harnesses", "harness", "trust", "env", "sops":
			normTab = "runtime"
		case "posture", "health", "doctor", "diagnostics", "diag":
			normTab = "status"
		case "history":
			normTab = "switch"
		default:
			return "", "", fmt.Errorf("unknown modal section %q", section)
		}
	}

	var normSec string
	switch normTab {
	case "permissions":
		switch rawSec {
		case "capabilities", "caps":
			normSec = "capabilities"
		case "paths", "sandbox":
			normSec = "paths"
		case "guards":
			normSec = "guards"
		case "network":
			normSec = "network"
		default:
			return "", "", fmt.Errorf("unknown section %q for tab %q", section, normTab)
		}
	case "runtime":
		switch rawSec {
		case "overview":
			normSec = "overview"
		case "gateways", "gateway":
			normSec = "gateways"
		case "harnesses", "harness":
			normSec = "harnesses"
		case "trust":
			normSec = "trust"
		case "env", "sops":
			normSec = "env"
		default:
			return "", "", fmt.Errorf("unknown section %q for tab %q", section, normTab)
		}
	case "switch":
		switch rawSec {
		case "active":
			normSec = "active"
		case "history":
			normSec = "history"
		default:
			return "", "", fmt.Errorf("unknown section %q for tab %q", section, normTab)
		}
	case "status":
		switch rawSec {
		case "posture":
			normSec = "posture"
		case "health", "doctor":
			normSec = "health"
		case "diagnostics", "diag":
			normSec = "diagnostics"
		default:
			return "", "", fmt.Errorf("unknown section %q for tab %q", section, normTab)
		}
	default:
		return "", "", fmt.Errorf("tab %q does not support sub-section %q", normTab, section)
	}
	return normTab, normSec, nil
}

// ErrorResponse is the JSON error payload returned by the control server.
type ErrorResponse struct {
	SchemaVersion int    `json:"schema_version"`
	Error         string `json:"error"`
	Code          string `json:"code,omitempty"`
}

// APIError is a typed HTTP error returned by Controller implementations and Client calls.
type APIError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("sessionctl: HTTP %d (%s): %s", e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("sessionctl: HTTP %d: %s", e.StatusCode, e.Message)
}

func decodeStrictJSON(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing JSON data")
	}
	return nil
}

// Package session manages persisted aide session state files, retention GC,
// ChangeSet staging/validation/hashing, and --resume resolution.
package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

const (
	// CurrentVersion is the schema version written to session state files.
	CurrentVersion = 1
	// MaxSessionsPerProject caps retained session files per project_root.
	MaxSessionsPerProject = 20
	// SessionTTL is the inactivity age after which session files are pruned.
	SessionTTL = 30 * 24 * time.Hour
)

var (
	// ErrInvalidSessionID indicates a malformed or unsafe session ID.
	ErrInvalidSessionID = errors.New("session: invalid session ID")
	// ErrCorrupt indicates a malformed or structurally invalid session file.
	ErrCorrupt = errors.New("session: corrupt session file")
	// ErrUnsupportedVersion indicates a session file with a newer schema version.
	ErrUnsupportedVersion = errors.New("session: unsupported session version")
	// ErrPlaintextSecret indicates forbidden plaintext secret material in session state or changeset.
	ErrPlaintextSecret = errors.New("session: plaintext secret material is forbidden")
)

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var forbiddenSecretJSONKeys = map[string]bool{
	"secrets":           true,
	"secret_values":     true,
	"credentials":       true,
	"decrypted_secrets": true,
	"secret_env":        true,
	"api_keys":          true,
	"tokens":            true,
	"password":          true,
	"age_key":           true,
	"sops_age_key":      true,
}

// SecretRef names an encrypted SOPS secret key without storing its plaintext value.
type SecretRef struct {
	Store string `json:"store"`
	Key   string `json:"key"`
}

// State is the persisted metadata and runtime overrides for an aide session.
type State struct {
	Version             int                  `json:"version"`
	AideSessionID       string               `json:"aide_session_id"`
	CreatedAt           time.Time            `json:"created_at"`
	UpdatedAt           time.Time            `json:"updated_at"`
	CWD                 string               `json:"cwd"`
	ProjectRoot         string               `json:"project_root"`
	Profile             string               `json:"profile,omitempty"`
	Agent               string               `json:"agent,omitempty"`
	Harness             string               `json:"harness"`
	HarnessSessionID    string               `json:"harness_session_id,omitempty"`
	WithCaps            []string             `json:"with_caps,omitempty"`
	WithoutCaps         []string             `json:"without_caps,omitempty"`
	Variants            map[string][]string  `json:"variants,omitempty"`
	ExtraReadable       []string             `json:"extra_readable,omitempty"`
	ExtraWritable       []string             `json:"extra_writable,omitempty"`
	ExtraDenied         []string             `json:"extra_denied,omitempty"`
	ExtraEnvAllow       []string             `json:"extra_env_allow,omitempty"`
	UnrestrictedNetwork bool                 `json:"unrestricted_network,omitempty"`
	NetworkMode         string               `json:"network_mode,omitempty"`
	AllowPorts          []int                `json:"allow_ports,omitempty"`
	Unguard             []string             `json:"unguard,omitempty"`
	AutoApprove         *bool                `json:"auto_approve,omitempty"`
	Gateway             string               `json:"gateway,omitempty"`
	SessionEnv          map[string]string    `json:"session_env,omitempty"`
	SessionSecretRefs   map[string]SecretRef `json:"session_secret_refs,omitempty"` // #nosec G117 -- stores SOPS store/key names only, never secret values
	UserArgs            []string             `json:"user_args,omitempty"`
}

// NewState initializes a new session State with a fresh v4 UUID and UTC timestamps.
func NewState(now time.Time) (State, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return State{}, fmt.Errorf("session: generating UUID: %w", err)
	}
	utc := now.UTC()
	return State{
		Version:       CurrentVersion,
		AideSessionID: id.String(),
		CreatedAt:     utc,
		UpdatedAt:     utc,
	}, nil
}

// Clone returns a deep copy of State so callers can mutate slices/maps safely.
func (s State) Clone() State {
	out := s
	out.WithCaps = slices.Clone(s.WithCaps)
	out.WithoutCaps = slices.Clone(s.WithoutCaps)
	out.ExtraReadable = slices.Clone(s.ExtraReadable)
	out.ExtraWritable = slices.Clone(s.ExtraWritable)
	out.ExtraDenied = slices.Clone(s.ExtraDenied)
	out.ExtraEnvAllow = slices.Clone(s.ExtraEnvAllow)
	out.AllowPorts = slices.Clone(s.AllowPorts)
	out.Unguard = slices.Clone(s.Unguard)
	out.UserArgs = slices.Clone(s.UserArgs)

	if s.Variants != nil {
		out.Variants = make(map[string][]string, len(s.Variants))
		for k, v := range s.Variants {
			out.Variants[k] = slices.Clone(v)
		}
	}
	if s.SessionEnv != nil {
		out.SessionEnv = maps.Clone(s.SessionEnv)
	}
	if s.SessionSecretRefs != nil {
		out.SessionSecretRefs = maps.Clone(s.SessionSecretRefs)
	}
	if s.AutoApprove != nil {
		v := *s.AutoApprove
		out.AutoApprove = &v
	}
	return out
}

// UnmarshalJSON rejects forbidden plaintext secret fields and unknown JSON keys.
func (s *State) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	for k := range raw {
		if forbiddenSecretJSONKeys[strings.ToLower(k)] {
			return fmt.Errorf("%w: forbidden field %q", ErrPlaintextSecret, k)
		}
	}

	type plain State
	var p plain
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if dec.More() {
		return fmt.Errorf("%w: trailing JSON data", ErrCorrupt)
	}
	*s = State(p)
	return nil
}

// Validate checks structural invariants, guard names, network settings,
// and zero-plaintext-secret constraints on State.
func (s State) Validate() error {
	if s.Version < 1 {
		return fmt.Errorf("%w: invalid version %d", ErrCorrupt, s.Version)
	}
	if s.Version > CurrentVersion {
		return fmt.Errorf("%w: version %d", ErrUnsupportedVersion, s.Version)
	}
	if err := ValidateSessionID(s.AideSessionID); err != nil {
		return err
	}
	if s.CWD == "" || hasControlOrNUL(s.CWD) {
		return fmt.Errorf("%w: invalid cwd %q", ErrCorrupt, s.CWD)
	}
	if hasControlOrNUL(s.ProjectRoot) {
		return fmt.Errorf("%w: invalid project_root", ErrCorrupt)
	}
	if hasControlOrNUL(s.Agent) || hasControlOrNUL(s.Harness) {
		return fmt.Errorf("%w: invalid agent or harness", ErrCorrupt)
	}
	if hasControlOrNUL(s.Profile) || hasControlOrNUL(s.Gateway) {
		return fmt.Errorf("%w: invalid profile or gateway", ErrCorrupt)
	}
	if s.NetworkMode != "" {
		if err := config.ValidateNetworkMode(s.NetworkMode); err != nil {
			return err
		}
	}
	for _, p := range s.AllowPorts {
		if p < 1 || p > 65535 {
			return fmt.Errorf("session: port %d out of range [1, 65535]", p)
		}
	}
	for _, p := range s.ExtraReadable {
		if p == "" || hasControlOrNUL(p) {
			return fmt.Errorf("session: invalid extra_readable path %q", p)
		}
	}
	for _, p := range s.ExtraWritable {
		if p == "" || hasControlOrNUL(p) {
			return fmt.Errorf("session: invalid extra_writable path %q", p)
		}
	}
	for _, p := range s.ExtraDenied {
		if p == "" || hasControlOrNUL(p) {
			return fmt.Errorf("session: invalid extra_denied path %q", p)
		}
	}
	for _, pat := range s.ExtraEnvAllow {
		if err := envscrub.ValidateEnvAllowPattern(pat, false); err != nil {
			return fmt.Errorf("session: invalid extra_env_allow pattern %q: %w", pat, err)
		}
	}
	if err := validateUnguardNames(s.Unguard); err != nil {
		return err
	}
	if err := validateSessionEnv(s.SessionEnv); err != nil {
		return err
	}
	if err := validateSessionSecretRefs(s.SessionSecretRefs); err != nil {
		return err
	}
	if err := validateUserArgs(s.UserArgs); err != nil {
		return err
	}
	return nil
}

func validateUserArgs(args []string) error {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.Contains(arg, "AGE-SECRET-KEY-") {
			return fmt.Errorf("%w: user_args contains age secret key material", ErrPlaintextSecret)
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		name, val, hasEq := strings.Cut(arg, "=")
		if harness.IsSecretArgFlag(name) {
			return fmt.Errorf("%w: user_args contains secret-bearing flag %q", ErrPlaintextSecret, name)
		}
		if name == "-c" || name == "--config" {
			if hasEq && harness.IsSecretConfigPair(val) {
				return fmt.Errorf("%w: user_args contains secret config override %q", ErrPlaintextSecret, name)
			}
			if !hasEq && i+1 < len(args) && harness.IsSecretConfigPair(args[i+1]) {
				return fmt.Errorf("%w: user_args contains secret config override %q", ErrPlaintextSecret, name)
			}
		}
	}
	return nil
}

func hasControlOrNUL(s string) bool {
	for i := 0; i < len(s); {
		if b := s[i]; b >= 0x80 && b <= 0x9f {
			return true
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return true
		}
		i += size
	}
	return false
}

func validateUnguardNames(names []string) error {
	for _, raw := range names {
		if raw == "" {
			return errors.New("session: empty guard name in unguard")
		}
		expanded := guards.ExpandGuardName(raw)
		if len(expanded) == 0 && raw != guards.RetiredGuardGitRemote {
			return fmt.Errorf("session: unknown guard %q", raw)
		}
		for _, name := range expanded {
			g, ok := guards.GuardByName(name)
			if !ok {
				return fmt.Errorf("session: unknown guard %q", name)
			}
			if g.Type() == "always" {
				return fmt.Errorf("session: guard %q is an always guard and cannot be unguarded", name)
			}
		}
	}
	return nil
}

func validateSessionEnv(env map[string]string) error {
	creds := envscrub.Credentials()
	for k, v := range env {
		if !envNameRE.MatchString(k) {
			return fmt.Errorf("session: invalid env variable name %q", k)
		}
		if hasControlOrNUL(v) {
			return fmt.Errorf("session: env variable %q contains control or NUL character", k)
		}
		if strings.Contains(v, "AGE-SECRET-KEY-") {
			return fmt.Errorf("%w: env variable %q contains age secret key material", ErrPlaintextSecret, k)
		}
		switch {
		case envscrub.IsSecretMaterialName(k):
			return fmt.Errorf("%w: env variable %q is aide secret material", ErrPlaintextSecret, k)
		case envscrub.IsProtocolSecretName(k):
			return fmt.Errorf("%w: env variable %q is a terminal protocol token", ErrPlaintextSecret, k)
		case envscrub.IsProviderSecretName(k):
			return fmt.Errorf("%w: env variable %q is a provider secret", ErrPlaintextSecret, k)
		case envscrub.IsProviderEndpointName(k):
			return fmt.Errorf("session: env variable %q is a provider endpoint (use gateway instead)", k)
		case strings.HasPrefix(k, "AIDE_"):
			return fmt.Errorf("session: env variable %q is reserved for aide", k)
		case creds.Matches(k) && !envscrub.IsProviderSelectorName(k):
			return fmt.Errorf("%w: env variable %q is a credential variable", ErrPlaintextSecret, k)
		}
	}
	return nil
}

func validateSessionSecretRefs(refs map[string]SecretRef) error {
	for k, ref := range refs {
		if !envNameRE.MatchString(k) {
			return fmt.Errorf("session: invalid secret ref env name %q", k)
		}
		if envscrub.IsSecretMaterialName(k) || envscrub.IsProtocolSecretName(k) || strings.HasPrefix(k, "AIDE_") {
			return fmt.Errorf("session: secret ref env name %q is reserved", k)
		}
		if ref.Store == "" || hasControlOrNUL(ref.Store) || strings.Contains(ref.Store, "..") ||
			strings.Contains(ref.Store, "AGE-SECRET-KEY-") || strings.Contains(ref.Store, "ENC[") {
			return fmt.Errorf("session: invalid secret ref store for %q", k)
		}
		if ref.Key == "" || hasControlOrNUL(ref.Key) || strings.ContainsRune(ref.Key, '=') ||
			strings.Contains(ref.Key, "AGE-SECRET-KEY-") || strings.Contains(ref.Key, "ENC[") {
			return fmt.Errorf("session: invalid secret ref key for %q", k)
		}
	}
	return nil
}

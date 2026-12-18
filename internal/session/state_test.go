package session

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func validTestState(t *testing.T) State {
	t.Helper()
	st, err := NewState(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("NewState() error = %v", err)
	}
	st.CWD = "/work/repo"
	st.ProjectRoot = "/work/repo"
	st.Profile = "work"
	st.Harness = "claude"
	st.HarnessSessionID = "8f2c1d4a-9b1e-4d3a-8c2f-0192837465ab"
	return st
}

func TestNewStateAndClone(t *testing.T) {
	st := validTestState(t)
	if st.Version != CurrentVersion {
		t.Errorf("Version = %d, want %d", st.Version, CurrentVersion)
	}
	if err := ValidateSessionID(st.AideSessionID); err != nil {
		t.Errorf("AideSessionID %q invalid: %v", st.AideSessionID, err)
	}
	b := true
	st.AutoApprove = &b
	st.WithCaps = []string{"k8s"}
	st.Variants = map[string][]string{"python": {"uv"}}
	st.SessionEnv = map[string]string{"RUST_BACKTRACE": "1"}
	st.SessionSecretRefs = map[string]SecretRef{"TOKEN": {Store: "work", Key: "tok"}}

	cloned := st.Clone()
	*cloned.AutoApprove = false
	cloned.WithCaps[0] = "docker"
	cloned.Variants["python"][0] = "pip"
	cloned.SessionEnv["RUST_BACKTRACE"] = "0"
	cloned.SessionSecretRefs["TOKEN"] = SecretRef{Store: "other", Key: "k"}

	if !*st.AutoApprove || st.WithCaps[0] != "k8s" || st.Variants["python"][0] != "uv" ||
		st.SessionEnv["RUST_BACKTRACE"] != "1" || st.SessionSecretRefs["TOKEN"].Store != "work" {
		t.Errorf("Clone mutated original State: %+v", st)
	}
}

func TestStateUnmarshalJSON_RejectsSecretsAndUnknownFields(t *testing.T) {
	for _, key := range []string{
		"secrets", "secret_values", "credentials", "decrypted_secrets",
		"secret_env", "api_keys", "tokens", "password", "age_key", "sops_age_key",
	} {
		raw := `{"version":1,"aide_session_id":"550e8400-e29b-41d4-a716-446655440000","cwd":"/repo","harness":"claude","` + key + `":{"A":"B"}}`
		var st State
		err := json.Unmarshal([]byte(raw), &st)
		if !errors.Is(err, ErrPlaintextSecret) {
			t.Errorf("key %q: got err=%v, want ErrPlaintextSecret", key, err)
		}
	}

	unknownRaw := `{"version":1,"aide_session_id":"550e8400-e29b-41d4-a716-446655440000","cwd":"/repo","harness":"claude","unexpected_field":1}`
	var st State
	err := json.Unmarshal([]byte(unknownRaw), &st)
	if !errors.Is(err, ErrCorrupt) {
		t.Errorf("unknown field: got err=%v, want ErrCorrupt", err)
	}
}

func TestStateValidate_ZeroPlaintextSecretsAndBounds(t *testing.T) {
	t.Run("valid state", func(t *testing.T) {
		st := validTestState(t)
		st.NetworkMode = "outbound"
		st.AllowPorts = []int{443, 5432}
		st.Unguard = []string{"project-secrets"}
		st.SessionEnv = map[string]string{"RUST_BACKTRACE": "1", "ANTHROPIC_VERTEX_PROJECT_ID": "proj-1"}
		st.SessionSecretRefs = map[string]SecretRef{"STAGING_TOKEN": {Store: "work", Key: "staging_token"}}
		if err := st.Validate(); err != nil {
			t.Fatalf("valid state failed Validate(): %v", err)
		}
	})

	t.Run("forbidden env keys and values", func(t *testing.T) {
		badEnvs := []map[string]string{
			{"ANTHROPIC_API_KEY": "sk-ant-123"},
			{"OSC7577_TOKEN": "tok"},
			{"SOPS_AGE_KEY": "key"},
			{"SOPS_AGE_KEY_FILE": "/tmp/key"},
			{"AIDE_GW_1": "x"},
			{"AIDE_SESSION_ID": "x"},
			{"AWS_SECRET_ACCESS_KEY": "aws-secret"},
			{"ANTHROPIC_BASE_URL": "https://evil.example"},
			{"SAFE_VAR": "AGE-SECRET-KEY-1ABC"},
		}
		for _, env := range badEnvs {
			st := validTestState(t)
			st.SessionEnv = env
			if err := st.Validate(); err == nil {
				t.Errorf("SessionEnv %v unexpectedly passed Validate()", env)
			}
		}
	})

	t.Run("bad secret refs", func(t *testing.T) {
		badRefs := []map[string]SecretRef{
			{"AIDE_FOO": {Store: "work", Key: "k"}},
			{"OSC7577_TOKEN": {Store: "work", Key: "k"}},
			{"TOK": {Store: "../escape", Key: "k"}},
			{"TOK": {Store: "work", Key: "ENC[AES256_GCM,data:...]"}},
			{"TOK": {Store: "work", Key: "k=v"}},
			{"TOK": {Store: "", Key: "k"}},
		}
		for _, refs := range badRefs {
			st := validTestState(t)
			st.SessionSecretRefs = refs
			if err := st.Validate(); err == nil {
				t.Errorf("SessionSecretRefs %v unexpectedly passed Validate()", refs)
			}
		}
	})

	t.Run("version, always guard, network, port", func(t *testing.T) {
		st := validTestState(t)
		st.Version = 0
		if !errors.Is(st.Validate(), ErrCorrupt) {
			t.Errorf("version 0: got %v, want ErrCorrupt", st.Version)
		}
		st.Version = CurrentVersion + 1
		if !errors.Is(st.Validate(), ErrUnsupportedVersion) {
			t.Errorf("version future: got %v, want ErrUnsupportedVersion", st.Validate())
		}

		for _, g := range []string{"aide-control", "base", "nonexistent-guard"} {
			st := validTestState(t)
			st.Unguard = []string{g}
			if err := st.Validate(); err == nil {
				t.Errorf("unguard %q unexpectedly passed", g)
			}
		}

		st = validTestState(t)
		st.NetworkMode = "bogus"
		if err := st.Validate(); err == nil {
			t.Error("bogus network mode passed")
		}

		st = validTestState(t)
		st.AllowPorts = []int{70000}
		if err := st.Validate(); err == nil {
			t.Error("port 70000 passed")
		}
	})
}

func TestStateJSONRoundTrip(t *testing.T) {
	st := validTestState(t)
	b := true
	st.AutoApprove = &b
	st.WithCaps = []string{"k8s", "docker"}
	st.AllowPorts = []int{5432}
	st.UserArgs = []string{"--model", "opus"}
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var got State
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.AideSessionID != st.AideSessionID || !slices.Equal(got.WithCaps, st.WithCaps) ||
		!slices.Equal(got.UserArgs, st.UserArgs) || got.AutoApprove == nil || !*got.AutoApprove {
		t.Errorf("roundtrip mismatch: got %+v, want %+v", got, st)
	}
}

func TestStateValidate_RejectsSecretUserArgsAndPreservesAgent(t *testing.T) {
	t.Parallel()
	cases := [][]string{
		{"--openai-api-key", "sk-123"},
		{"--anthropic-api-key=sk-ant-123"},
		{"--api-key", "secret"},
		{"-H", "Authorization: Bearer tok"},
		{"-c", "openai_api_key=sk-123"},
		{"AGE-SECRET-KEY-1XYZ"},
	}
	for _, args := range cases {
		st := validTestState(t)
		st.UserArgs = args
		if err := st.Validate(); !errors.Is(err, ErrPlaintextSecret) {
			t.Errorf("Validate(UserArgs=%v) = %v, want ErrPlaintextSecret", args, err)
		}
	}

	st := validTestState(t)
	st.Agent = "my-claude"
	st.UserArgs = []string{"--model", "opus", "--max-chat-history-tokens", "4096"}
	if err := st.Validate(); err != nil {
		t.Fatalf("Validate(valid Agent + non-secret UserArgs) = %v", err)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var got State
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Agent != "my-claude" {
		t.Errorf("roundtrip Agent = %q, want my-claude", got.Agent)
	}
}

func TestState_ExtraEnvAllow_RoundTripAndValidate(t *testing.T) {
	st, err := NewState(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	st.CWD = "/tmp/repo"
	st.ProjectRoot = "/tmp/repo"
	st.Harness = "claude"

	// Empty ExtraEnvAllow must omit the JSON key for backwards compatibility.
	emptyRaw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(emptyRaw), "extra_env_allow") {
		t.Errorf("empty ExtraEnvAllow must be omitted from JSON: %s", emptyRaw)
	}

	// Non-empty ExtraEnvAllow round-trips and clones cleanly.
	st.ExtraEnvAllow = []string{"MY_APP_*", "RUST_LOG"}
	if err := st.Validate(); err != nil {
		t.Fatalf("Validate() unexpected error: %v", err)
	}
	cloned := st.Clone()
	cloned.ExtraEnvAllow[0] = "MUTATED"
	if st.ExtraEnvAllow[0] != "MY_APP_*" {
		t.Error("Clone aliased ExtraEnvAllow slice")
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var got State
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.ExtraEnvAllow) != 2 || got.ExtraEnvAllow[0] != "MY_APP_*" {
		t.Errorf("roundtrip ExtraEnvAllow = %v", got.ExtraEnvAllow)
	}

	// Pinned/invalid pattern rejected by Validate().
	st.ExtraEnvAllow = []string{"OSC7577_TOKEN"}
	if err := st.Validate(); err == nil {
		t.Error("expected Validate() error for pinned key in ExtraEnvAllow")
	}
	st.ExtraEnvAllow = []string{"bad-pattern!"}
	if err := st.Validate(); err == nil {
		t.Error("expected Validate() error for invalid syntax in ExtraEnvAllow")
	}
}

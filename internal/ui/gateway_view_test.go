package ui

import (
	"strings"
	"testing"
)

func TestGatewaySummary(t *testing.T) {
	if got := GatewaySummary("work", nil); got != nil {
		t.Errorf("GatewaySummary(nil) = %v, want nil", got)
	}

	views := []CredentialInfo{
		{Harness: "claude", Choice: "corp", Source: "repo", Kind: "gateway", Store: "work", Key: "corp", KeyEnv: "ANTHROPIC_AUTH_TOKEN"},
		{Harness: "codex", Choice: "none", Source: "no-candidates"},
		{Harness: "pi", Choice: "opencode-go", Source: "profile", Kind: "gateway", Store: "work", Key: "opencode-go", KeyEnv: "AIDE_GW_OPENCODE_GO_KEY", Others: 2},
		{Harness: "opencode", Choice: "unset", Source: "unset", Others: 3},
		{Harness: "codex2", Choice: "unset", Source: "unset"},
	}
	got := strings.Join(GatewaySummary("work", views), "\n")
	want := `Gateways (profile work)
  claude    corp         repo preference     work/corp → ANTHROPIC_AUTH_TOKEN
  codex     —            no gateways marked
  pi        opencode-go  profile work        work/opencode-go → AIDE_GW_OPENCODE_GO_KEY  +2 in /model
  opencode  unset        unset               unset (starts on opencode default) · 3 in /model
  codex2    unset        unset               unset (would prompt on a terminal, exit 78 in scripts)`
	if got != want {
		t.Errorf("summary:\n%s\nwant:\n%s", got, want)
	}

	extraViews := []CredentialInfo{
		{Harness: "claude", Choice: "aws", Source: "profile", Kind: "switch", URL: "cloud credentials (aws capability)", Warnings: []string{"missing AWS_PROFILE"}},
		{Harness: "pi", Choice: "ollama", Source: "flag", Kind: "keyless", URL: "http://127.0.0.1:11434/v1"},
		{Harness: "local", Choice: "bare", Source: "picker", Kind: "keyless"},
		{Harness: "codex", Choice: "none", Source: "profile"},
	}
	gotExtra := strings.Join(GatewaySummary("work", extraViews), "\n")
	wantExtra := `Gateways (profile work)
  claude  aws     profile work      cloud credentials (aws capability)
    ⚠ missing AWS_PROFILE
  pi      ollama  --gateway         keyless, 127.0.0.1:11434
  local   bare    picked at launch  keyless
  codex   none    profile work`
	if gotExtra != wantExtra {
		t.Errorf("extra summary:\n%s\nwant:\n%s", gotExtra, wantExtra)
	}
}

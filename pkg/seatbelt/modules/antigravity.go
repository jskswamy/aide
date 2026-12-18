package modules

import "github.com/jskswamy/aide/pkg/seatbelt"

// AntigravityAgent returns a module with Google Antigravity CLI (`agy`) agent
// sandbox rules. Antigravity stores its configuration, CLI sessions, and
// customizations under ~/.gemini (including ~/.gemini/antigravity-cli and
// ~/.gemini/config).
func AntigravityAgent() seatbelt.Module {
	return NewSimpleAgent(AgentSpec{
		DisplayName:     "Antigravity Agent",
		SectionName:     "Antigravity",
		HomeRelDefaults: []string{".gemini", ".config/gemini"},
	})
}

type agyACPReadOnlyModule struct{}

// AntigravityACPReadOnlyModule returns a minimal ReadOnlyQuery module for
// `agy acp` that grants zero filesystem access and permits only localhost TCP
// bind/inbound/outbound so Antigravity's internal language server can listen
// on 127.0.0.1:0 inside a strict outbound/port-filtered Seatbelt sandbox.
func AntigravityACPReadOnlyModule() seatbelt.Module {
	return agyACPReadOnlyModule{}
}

func (agyACPReadOnlyModule) Name() string        { return "antigravity-acp-readonly" }
func (agyACPReadOnlyModule) DisplayName() string { return "Antigravity ACP (Read-Only Query)" }

func (agyACPReadOnlyModule) Rules(_ *seatbelt.Context) seatbelt.GuardResult {
	return seatbelt.GuardResult{
		Rules: []seatbelt.Rule{
			seatbelt.AllowRule(`(allow network-bind (local tcp "localhost:*"))`),
			seatbelt.AllowRule(`(allow network-inbound (local tcp "localhost:*"))`),
			seatbelt.AllowRule(`(allow network-outbound (remote tcp "localhost:*"))`),
		},
	}
}

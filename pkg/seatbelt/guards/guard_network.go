// Network guard for macOS Seatbelt profiles.
//
// Controls network access with three modes: open, outbound-only, and none.
// Supports port-level filtering for outbound connections.

package guards

import (
	"fmt"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

// networkGuard reads network mode and port options from ctx fields.
type networkGuard struct{}

// NetworkGuard returns a Guard that reads ctx.Network, ctx.AllowPorts, ctx.DenyPorts.
func NetworkGuard() seatbelt.Guard { return &networkGuard{} }

func (g *networkGuard) Name() string        { return "network" }
func (g *networkGuard) Type() string        { return "always" }
func (g *networkGuard) Description() string { return "Network access for agent operation" }

func (g *networkGuard) Rules(ctx *seatbelt.Context) seatbelt.GuardResult {
	if ctx == nil {
		return seatbelt.GuardResult{}
	}
	var rules []seatbelt.Rule
	switch ctx.Network {
	case "outbound":
		rules = networkOutboundRules(ctx.AllowPorts, ctx.DenyPorts)
	case "none":
	case "unrestricted", "":
		rules = []seatbelt.Rule{seatbelt.AllowRule("(allow network*)")}
	default:
		return seatbelt.GuardResult{}
	}
	if len(ctx.AllowUnixSockets) > 0 && (ctx.Network == "none" || ctx.Network == "outbound") {
		seen := make(map[string]bool, len(ctx.AllowUnixSockets)*2)
		for _, sock := range ctx.AllowUnixSockets {
			for _, v := range pathVariants(sock) {
				if seen[v] {
					continue
				}
				seen[v] = true
				if q, ok := seatbelt.QuoteSBPL(v); ok {
					rules = append(rules, seatbelt.AllowRule(
						fmt.Sprintf(`(allow network-outbound (remote unix-socket (path-literal %s)))`, q),
					))
				}
			}
		}
	}
	return seatbelt.GuardResult{Rules: rules}
}

func networkOutboundRules(allowPorts, denyPorts []int) []seatbelt.Rule {
	if len(allowPorts) > 0 {
		return allowPortRules(allowPorts)
	}
	if len(denyPorts) > 0 {
		return denyPortRules(denyPorts)
	}
	return []seatbelt.Rule{seatbelt.AllowRule("(allow network-outbound)")}
}

func allowPortRules(ports []int) []seatbelt.Rule {
	rules := []seatbelt.Rule{
		seatbelt.AllowRule("(deny network-outbound)"),
		// Permit macOS system DNS resolution via mDNSResponder when outbound
		// TCP/UDP ports are restricted (getaddrinfo uses this Unix socket).
		seatbelt.AllowRule(`(allow network-outbound (remote unix-socket (path-literal "/var/run/mDNSResponder")))`),
		seatbelt.AllowRule(`(allow network-outbound (remote unix-socket (path-literal "/private/var/run/mDNSResponder")))`),
	}
	for _, port := range ports {
		rules = append(rules,
			seatbelt.AllowRule(fmt.Sprintf(`(allow network-outbound (remote tcp "*:%d"))`, port)),
		)
		if port == 53 {
			rules = append(rules,
				seatbelt.AllowRule(fmt.Sprintf(`(allow network-outbound (remote udp "*:%d"))`, port)),
			)
		}
	}
	return rules
}

func denyPortRules(ports []int) []seatbelt.Rule {
	rules := []seatbelt.Rule{
		seatbelt.AllowRule("(allow network-outbound)"),
	}
	for _, port := range ports {
		rules = append(rules,
			seatbelt.AllowRule(fmt.Sprintf(`(deny network-outbound (remote tcp "*:%d"))`, port)),
		)
	}
	return rules
}

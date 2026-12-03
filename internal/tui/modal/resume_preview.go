package modal

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
)

// BuildChangeDiff produces structured diff lines describing every staged
// mutation, trust approval, directory grant sync, and harness-switch warning.
func BuildChangeDiff(d *DraftState) []tui.DiffLine {
	if d == nil || !d.HasPendingChanges() {
		return nil
	}
	cs := d.ChangeSet
	var lines []tui.DiffLine

	if cs.Scope != "" && cs.Scope != session.ScopeSession {
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffModified,
			Section: "scope",
			Label:   string(cs.Scope),
			Detail:  "persistent save",
		})
	}
	for _, c := range cs.WithCaps {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffAdded, Section: "cap", Label: c})
	}
	for _, c := range cs.WithoutCaps {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffRemoved, Section: "cap", Label: c})
	}
	for _, capName := range slices.Sorted(maps.Keys(cs.Variants)) {
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffModified,
			Section: "variants",
			Label:   fmt.Sprintf("%s=%s", capName, strings.Join(cs.Variants[capName], ",")),
		})
	}
	for _, p := range cs.ExtraReadable {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffAdded, Section: "read", Label: p})
	}
	for _, p := range cs.ExtraWritable {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffAdded, Section: "write", Label: p})
	}
	for _, p := range cs.ExtraDenied {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffRemoved, Section: "deny", Label: p})
	}
	for _, g := range cs.Unguard {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffRemoved, Section: "guard", Label: g, Detail: "unguard"})
	}
	for _, g := range cs.Reguard {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffAdded, Section: "guard", Label: g, Detail: "re-enable"})
	}
	if cs.NetworkMode != "" {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffModified, Section: "network", Label: cs.NetworkMode})
	} else if cs.UnrestrictedNetwork != nil {
		mode := "outbound"
		if *cs.UnrestrictedNetwork {
			mode = "unrestricted"
		}
		lines = append(lines, tui.DiffLine{Kind: tui.DiffModified, Section: "network", Label: mode})
	}
	for _, port := range cs.AllowPorts {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffAdded, Section: "port", Label: strconv.Itoa(port)})
	}
	if cs.AutoApprove != nil {
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffModified,
			Section: "auto-approve",
			Label:   strconv.FormatBool(*cs.AutoApprove),
		})
	}
	if cs.Gateway != "" {
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffModified,
			Section: "gateway",
			Label:   cs.Gateway,
			Detail:  "resumes conversation",
		})
	}
	if cs.Harness != "" {
		if d.Baseline.Harness != "" && cs.Harness != d.Baseline.Harness {
			mode := cmp.Or(cs.TransferMode, d.DefaultTransferMode(), config.HarnessSwitchTransfer)
			if mode == config.HarnessSwitchFresh {
				lines = append(lines, tui.DiffLine{
					Kind:    tui.DiffWarning,
					Section: "harness",
					Label:   fmt.Sprintf("%s -> %s", d.Baseline.Harness, cs.Harness),
					Detail:  "starts fresh conversation",
				})
			} else {
				lines = append(lines, tui.DiffLine{
					Kind:    tui.DiffModified,
					Section: "harness",
					Label:   fmt.Sprintf("%s -> %s", d.Baseline.Harness, cs.Harness),
					Detail:  transferDetailForHarness(cs.Harness),
				})
			}
		} else {
			lines = append(lines, tui.DiffLine{Kind: tui.DiffModified, Section: "harness", Label: cs.Harness})
		}
	}
	for _, k := range slices.Sorted(maps.Keys(cs.SessionEnv)) {
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffAdded,
			Section: "env",
			Label:   fmt.Sprintf("%s=%s", k, cs.SessionEnv[k]),
		})
	}
	for _, k := range cs.UnsetSessionEnv {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffRemoved, Section: "env", Label: k})
	}
	for _, k := range slices.Sorted(maps.Keys(cs.SessionSecretRefs)) {
		ref := cs.SessionSecretRefs[k]
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffAdded,
			Section: "secret",
			Label:   fmt.Sprintf("%s -> %s:%s", k, ref.Store, ref.Key),
			Detail:  "SOPS ref",
		})
	}
	for _, k := range cs.UnsetSecretRefs {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffRemoved, Section: "secret", Label: k})
	}
	for _, p := range slices.Sorted(maps.Keys(d.TrustApprovals)) {
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffWarning,
			Section: "trust",
			Label:   tui.SanitizeText(p),
			Detail:  "approve .aide.yaml on apply",
		})
	}
	for _, grant := range d.DirectoryGrants {
		action := "grant RO"
		if grant.Revoke {
			action = "revoke"
		} else if grant.Write {
			action = "grant RW"
		}
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffModified,
			Section: "agent-dir",
			Label:   grant.Path,
			Detail:  action,
		})
	}
	return lines
}

// FormatChangeDiffText formats BuildChangeDiff as plain-text prefixed lines.
func FormatChangeDiffText(d *DraftState) string {
	lines := BuildChangeDiff(d)
	if len(lines) == 0 {
		return "  (no pending changes)"
	}
	out := make([]string, 0, len(lines))
	for _, dl := range lines {
		var prefix string
		switch dl.Kind {
		case tui.DiffAdded:
			prefix = "+ "
		case tui.DiffRemoved:
			prefix = "- "
		case tui.DiffModified:
			prefix = "~ "
		case tui.DiffWarning:
			prefix = "! "
		case tui.DiffUnchanged:
			prefix = "  "
		default:
			prefix = "  "
		}
		line := prefix
		if dl.Section != "" {
			line += dl.Section + ": "
		}
		line += dl.Label
		if dl.Detail != "" {
			line += " (" + dl.Detail + ")"
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// BuildResumePreview computes the exact aide + harness resume command using
// the default harness switch mode ("transfer").
func BuildResumePreview(baseline session.State, cs *session.ChangeSet) ResumePreview {
	return BuildResumePreviewWithDefault(baseline, cs, config.HarnessSwitchTransfer)
}

// BuildResumePreviewWithDefault computes the exact aide + harness resume
// command and transfer behavior using defaultTransferMode when cs.TransferMode
// is empty.
func BuildResumePreviewWithDefault(baseline session.State, cs *session.ChangeSet, defaultTransferMode string) ResumePreview {
	target := baseline.Harness
	switching := false
	if cs != nil && cs.Harness != "" && cs.Harness != baseline.Harness {
		target = cs.Harness
		switching = true
	}

	aideCmd := "aide --resume"
	if baseline.AideSessionID != "" {
		aideCmd = "aide --resume " + baseline.AideSessionID
	}

	if switching {
		mode := cmp.Or(cs.TransferMode, defaultTransferMode, config.HarnessSwitchTransfer)
		harnessCmd := target
		if d, ok := harness.Lookup(target); ok {
			if seed := d.Resume.LaunchSeedArgs("<new-session-id>"); len(seed) > 0 {
				harnessCmd = d.Name + " " + strings.Join(seed, " ")
			} else {
				harnessCmd = d.Name
			}
		}
		if mode == config.HarnessSwitchFresh {
			prevID := baseline.HarnessSessionID
			if prevID == "" {
				prevID = "none"
			}
			warning := fmt.Sprintf("Switching harness %s -> %s starts a fresh conversation (previous session ID %s will not carry over).",
				nonEmptyStr(baseline.Harness, "current"), target, prevID)
			return ResumePreview{
				Command:           fmt.Sprintf("%s (%s — starts fresh conversation)", aideCmd, harnessCmd),
				AideCmd:           aideCmd,
				HarnessCmd:        harnessCmd,
				Harness:           target,
				HarnessSessionID:  "",
				FreshConversation: true,
				Warning:           warning,
			}
		}
		detail := transferDetailForHarness(target)
		return ResumePreview{
			Command:           fmt.Sprintf("%s (%s — %s)", aideCmd, harnessCmd, detail),
			AideCmd:           aideCmd,
			HarnessCmd:        harnessCmd,
			Harness:           target,
			HarnessSessionID:  "",
			FreshConversation: false,
		}
	}

	harnessCmd := target
	var warning string
	if d, ok := harness.Lookup(target); ok {
		var hArgs []string
		if baseline.HarnessSessionID != "" {
			hArgs = d.Resume.ResumeIDArgs(baseline.HarnessSessionID)
		}
		if len(hArgs) == 0 {
			if d.Resume.HasDirDiscovery() {
				warning = fmt.Sprintf("No %s conversation ID captured yet; restart requires a single unambiguous session in this directory or a harness switch.", d.Name)
			} else {
				hArgs = d.Resume.ContinueArgs()
			}
		}
		if len(hArgs) > 0 {
			harnessCmd = d.Name + " " + strings.Join(hArgs, " ")
		} else {
			harnessCmd = d.Name
		}
	}

	cmd := aideCmd
	if harnessCmd != "" {
		cmd = fmt.Sprintf("%s (%s)", aideCmd, harnessCmd)
	}
	return ResumePreview{
		Command:           cmd,
		AideCmd:           aideCmd,
		HarnessCmd:        harnessCmd,
		Harness:           target,
		HarnessSessionID:  baseline.HarnessSessionID,
		FreshConversation: false,
		Warning:           warning,
	}
}

func nonEmptyStr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func transferDetailForHarness(target string) string {
	d, ok := harness.Lookup(target)
	if !ok || d.HandoffArgs == nil {
		return "writes handoff file (prints path on start)"
	}
	if d.HandoffPassive {
		return "transfers conversation silently (idle prompt)"
	}
	return "transfers conversation via initial catch-up prompt"
}

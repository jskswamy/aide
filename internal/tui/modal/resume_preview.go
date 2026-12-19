package modal

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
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
	scope := d.EffectiveScope()
	var lines []tui.DiffLine

	if cs.Scope != "" && cs.Scope != session.ScopeSession {
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffModified,
			Section: "scope",
			Label:   string(cs.Scope),
			Detail:  "persistent save (" + confirmScopeLabel(cs.Scope) + ")",
		})
	}
	for _, c := range cs.WithCaps {
		detail := grantScopeLabel(scope, "cap")
		def, isCustom := resolveCapForRisk(c, d.CapabilityRegistry, d.Inspect)
		if capability.IsHighAccess(def, isCustom) {
			detail = "High Access, " + detail
		}
		lines = append(lines, tui.DiffLine{Kind: tui.DiffAdded, Section: "cap", Label: c, Detail: detail})
	}
	for _, c := range cs.WithoutCaps {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffRemoved, Section: "cap", Label: c, Detail: grantScopeLabel(scope, "cap")})
	}
	for _, capName := range slices.Sorted(maps.Keys(cs.Variants)) {
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffModified,
			Section: "variants",
			Label:   fmt.Sprintf("%s=%s", capName, strings.Join(cs.Variants[capName], ",")),
			Detail:  grantScopeLabel(scope, "variants"),
		})
	}
	for _, p := range cs.ExtraReadable {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffAdded, Section: "read", Label: fsutil.Tilde(p, d.HomeDir), Detail: grantScopeLabel(scope, "path")})
	}
	for _, p := range cs.ExtraWritable {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffAdded, Section: "write", Label: fsutil.Tilde(p, d.HomeDir), Detail: grantScopeLabel(scope, "path")})
	}
	for _, p := range cs.ExtraDenied {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffRemoved, Section: "deny", Label: fsutil.Tilde(p, d.HomeDir), Detail: grantScopeLabel(scope, "path")})
	}
	for _, pat := range cs.EnvAllow {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffAdded, Section: "env-allow", Label: pat, Detail: grantScopeLabel(scope, "env-allow")})
	}
	for _, pat := range cs.UnsetEnvAllow {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffRemoved, Section: "env-allow", Label: pat, Detail: grantScopeLabel(scope, "env-allow")})
	}
	if cs.ResumeTarget != nil {
		rt := cs.ResumeTarget
		switch rt.Mode {
		case session.ResumeModeFresh:
			lines = append(lines, tui.DiffLine{
				Kind:    tui.DiffModified,
				Section: "resume",
				Label:   rt.Harness,
				Detail:  "start fresh conversation, this session only",
			})
		case session.ResumeModeCrossHarnessHandoff:
			label := fmt.Sprintf("%s -> %s", nonEmptyStr(rt.SourceHarness, "source"), rt.Harness)
			lines = append(lines, tui.DiffLine{
				Kind:    tui.DiffModified,
				Section: "resume",
				Label:   label,
				Detail:  transferDetailForHarness(rt.Harness) + ", this session only",
			})
		default: // ResumeModeNative
			lines = append(lines, tui.DiffLine{
				Kind:    tui.DiffModified,
				Section: "resume",
				Label:   fmt.Sprintf("%s:%s", rt.Harness, rt.HarnessSessionID),
				Detail:  "continue conversation, this session only",
			})
		}
	}
	for _, g := range cs.Unguard {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffRemoved, Section: "guard", Label: g, Detail: "unguard, " + grantScopeLabel(scope, "guard")})
	}
	for _, g := range cs.Reguard {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffAdded, Section: "guard", Label: g, Detail: "re-enable, " + grantScopeLabel(scope, "guard")})
	}
	if cs.NetworkMode != "" {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffModified, Section: "network", Label: cs.NetworkMode, Detail: grantScopeLabel(scope, "network")})
	} else if cs.UnrestrictedNetwork != nil {
		mode := "outbound"
		if *cs.UnrestrictedNetwork {
			mode = "unrestricted"
		}
		lines = append(lines, tui.DiffLine{Kind: tui.DiffModified, Section: "network", Label: mode, Detail: grantScopeLabel(scope, "network")})
	}
	for _, port := range cs.AllowPorts {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffAdded, Section: "port", Label: strconv.Itoa(port), Detail: grantScopeLabel(scope, "port")})
	}
	if cs.AutoApprove != nil {
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffModified,
			Section: "auto-approve",
			Label:   strconv.FormatBool(*cs.AutoApprove),
			Detail:  grantScopeLabel(scope, "auto-approve"),
		})
	}
	if cs.Gateway != "" {
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffModified,
			Section: "gateway",
			Label:   cs.Gateway,
			Detail:  "resumes conversation, " + grantScopeLabel(scope, "gateway"),
		})
	}
	if cs.Harness != "" {
		hScope := grantScopeLabel(scope, "harness")
		if d.Baseline.Harness != "" && cs.Harness != d.Baseline.Harness {
			mode := cmp.Or(cs.TransferMode, d.DefaultTransferMode(), config.HarnessSwitchTransfer)
			if mode == config.HarnessSwitchFresh {
				lines = append(lines, tui.DiffLine{
					Kind:    tui.DiffWarning,
					Section: "harness",
					Label:   fmt.Sprintf("%s -> %s", d.Baseline.Harness, cs.Harness),
					Detail:  "starts fresh conversation, " + hScope,
				})
			} else {
				lines = append(lines, tui.DiffLine{
					Kind:    tui.DiffModified,
					Section: "harness",
					Label:   fmt.Sprintf("%s -> %s", d.Baseline.Harness, cs.Harness),
					Detail:  transferDetailForHarness(cs.Harness) + ", " + hScope,
				})
			}
		} else {
			lines = append(lines, tui.DiffLine{Kind: tui.DiffModified, Section: "harness", Label: cs.Harness, Detail: hScope})
		}
	}
	for _, k := range slices.Sorted(maps.Keys(cs.SessionEnv)) {
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffAdded,
			Section: "env",
			Label:   fmt.Sprintf("%s=%s", k, cs.SessionEnv[k]),
			Detail:  grantScopeLabel(scope, "env"),
		})
	}
	for _, k := range cs.UnsetSessionEnv {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffRemoved, Section: "env", Label: k, Detail: grantScopeLabel(scope, "env")})
	}
	for _, k := range slices.Sorted(maps.Keys(cs.SessionSecretRefs)) {
		ref := cs.SessionSecretRefs[k]
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffAdded,
			Section: "secret",
			Label:   fmt.Sprintf("%s -> %s:%s", k, ref.Store, ref.Key),
			Detail:  "SOPS ref, " + grantScopeLabel(scope, "secret"),
		})
	}
	for _, k := range cs.UnsetSecretRefs {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffRemoved, Section: "secret", Label: k, Detail: grantScopeLabel(scope, "secret")})
	}
	for _, p := range slices.Sorted(maps.Keys(d.TrustApprovals)) {
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffWarning,
			Section: "trust",
			Label:   tui.SanitizeText(fsutil.Tilde(p, d.HomeDir)),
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
			Label:   fsutil.Tilde(grant.Path, d.HomeDir),
			Detail:  action + ", " + grantScopeLabel(scope, "agent-dir"),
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
	aideCmd := "aide --resume"
	if baseline.AideSessionID != "" {
		aideCmd = "aide --resume " + baseline.AideSessionID
	}

	if cs != nil && cs.ResumeTarget != nil && cs.ResumeTarget.Harness != "" {
		rt := cs.ResumeTarget
		switch rt.Mode {
		case session.ResumeModeFresh:
			harnessCmd := rt.Harness
			if d, ok := harness.Lookup(rt.Harness); ok {
				if seed := d.Resume.LaunchSeedArgs("<new-session-id>"); len(seed) > 0 {
					harnessCmd = d.Name + " " + strings.Join(seed, " ")
				} else {
					harnessCmd = d.Name
				}
			}
			return ResumePreview{
				Command:           fmt.Sprintf("%s (%s — starts fresh conversation)", aideCmd, harnessCmd),
				AideCmd:           aideCmd,
				HarnessCmd:        harnessCmd,
				Harness:           rt.Harness,
				HarnessSessionID:  "",
				FreshConversation: true,
			}
		case session.ResumeModeCrossHarnessHandoff:
			harnessCmd := rt.Harness
			if d, ok := harness.Lookup(rt.Harness); ok {
				if seed := d.Resume.LaunchSeedArgs("<new-session-id>"); len(seed) > 0 {
					harnessCmd = d.Name + " " + strings.Join(seed, " ")
				} else {
					harnessCmd = d.Name
				}
			}
			detail := transferDetailForHarness(rt.Harness)
			return ResumePreview{
				Command:           fmt.Sprintf("%s (%s — %s)", aideCmd, harnessCmd, detail),
				AideCmd:           aideCmd,
				HarnessCmd:        harnessCmd,
				Harness:           rt.Harness,
				HarnessSessionID:  "",
				FreshConversation: false,
			}
		default: // ResumeModeNative
			if rt.HarnessSessionID != "" {
				harnessCmd := rt.Harness
				if d, ok := harness.Lookup(rt.Harness); ok {
					if rargs := d.Resume.ResumeIDArgs(rt.HarnessSessionID); len(rargs) > 0 {
						harnessCmd = d.Name + " " + strings.Join(rargs, " ")
					}
				}
				return ResumePreview{
					Command:          fmt.Sprintf("%s (%s)", aideCmd, harnessCmd),
					AideCmd:          aideCmd,
					HarnessCmd:       harnessCmd,
					Harness:          rt.Harness,
					HarnessSessionID: rt.HarnessSessionID,
				}
			}
		}
	}

	target := baseline.Harness
	switching := false
	if cs != nil && cs.Harness != "" && cs.Harness != baseline.Harness {
		target = cs.Harness
		switching = true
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

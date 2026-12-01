package sessionhost

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/osc"
	"github.com/jskswamy/aide/internal/session"
)

var allowedKeepValueFlags = map[string]bool{
	"--with":    true,
	"--without": true,
	"--variant": true,
	"--profile": true,
	"--context": true,
	"--agent":   true,
	"--gateway": true,
	"--auth":    true,
}

var allowedKeepBoolFlags = map[string]bool{
	"--auto-approve":          true,
	"--no-auto-approve":       true,
	"--yolo":                  true,
	"--no-yolo":               true,
	"--clean-env":             true,
	"--unrestricted-network":  true,
	"-N":                      true,
	"--ignore-project-config": true,
}

// BuildKeptAideArgv builds a secret-free resume argv suitable for outer
// OSC 7577 emission: ["aide", "--resume", aideSessionID, ...keptFlags].
func BuildKeptAideArgv(st session.State, cliArgs []string) []string {
	if st.AideSessionID == "" {
		return nil
	}
	out := []string{"aide", "--resume", st.AideSessionID}
	var seenWith []string
	var seenWithout []string
	emittedGateway := false
	emittedAgent := false
	emittedProfile := false
	emittedAutoApprove := false
	emittedVariantKey := make(map[string]bool)
	seenVariantEntry := make(map[string]bool)

	networkOverriddenNonUnrestricted := st.NetworkMode != "" && st.NetworkMode != "unrestricted"
	willHaveWith := collectKeptWithCaps(st, cliArgs)

	handleValueFlag := func(flag, rawArg, val string, isEqualsForm bool) {
		appendOrig := func() {
			if isEqualsForm {
				out = append(out, rawArg)
			} else {
				out = append(out, flag, val)
			}
		}
		switch flag {
		case "--with":
			if val != "" && !slices.Contains(st.WithoutCaps, val) {
				appendOrig()
				seenWith = append(seenWith, val)
			}
		case "--without":
			if !slices.Contains(st.WithCaps, val) {
				appendOrig()
				seenWithout = append(seenWithout, val)
			}
		case "--gateway", "--auth":
			if st.Gateway != "" {
				if !emittedGateway {
					out = append(out, "--gateway", st.Gateway)
					emittedGateway = true
				}
			} else {
				appendOrig()
			}
		case "--agent":
			if st.Harness != "" {
				if !emittedAgent {
					out = append(out, "--agent", st.Harness)
					emittedAgent = true
				}
			} else {
				appendOrig()
			}
		case "--profile", "--context":
			if st.Profile != "" {
				if !emittedProfile {
					out = append(out, "--profile", st.Profile)
					emittedProfile = true
				}
			} else {
				appendOrig()
			}
		case "--variant":
			k, v, ok := strings.Cut(val, "=")
			if !ok {
				return
			}
			if slices.Contains(st.WithoutCaps, k) || !willHaveWith[k] {
				return
			}
			if vals, overridden := st.Variants[k]; overridden {
				if !emittedVariantKey[k] {
					for _, vv := range vals {
						entry := k + "=" + vv
						if vv != "" && !seenVariantEntry[entry] {
							out = append(out, "--variant", entry)
							seenVariantEntry[entry] = true
						}
					}
					emittedVariantKey[k] = true
				}
				return
			}
			if st.CWD != "" || st.Harness != "" || len(st.WithoutCaps) > 0 {
				return
			}
			if v == "" {
				return
			}
			entry := k + "=" + v
			if !seenVariantEntry[entry] {
				appendOrig()
				seenVariantEntry[entry] = true
			}
		default:
			appendOrig()
		}
	}

	for i := 0; i < len(cliArgs); i++ {
		arg := cliArgs[i]
		if arg == "--" {
			break
		}
		if allowedKeepBoolFlags[arg] {
			switch arg {
			case "--auto-approve", "--no-auto-approve", "--yolo", "--no-yolo":
				if st.AutoApprove != nil {
					if !emittedAutoApprove {
						if *st.AutoApprove {
							out = append(out, "--auto-approve")
						} else {
							out = append(out, "--no-auto-approve")
						}
						emittedAutoApprove = true
					}
					continue
				}
			case "-N", "--unrestricted-network":
				if networkOverriddenNonUnrestricted {
					continue
				}
			}
			out = append(out, arg)
			continue
		}
		if allowedKeepValueFlags[arg] {
			if i+1 < len(cliArgs) {
				handleValueFlag(arg, arg, cliArgs[i+1], false)
				i++
			}
			continue
		}
		for flag := range allowedKeepValueFlags {
			prefix := flag + "="
			if strings.HasPrefix(arg, prefix) {
				val := arg[len(prefix):]
				if (flag == "--with" || flag == "--without") && val == "" {
					break
				}
				handleValueFlag(flag, arg, val, true)
				break
			}
		}
	}

	// Ensure capabilities added mid-session are reflected without duplicates.
	for _, capName := range st.WithCaps {
		if capName != "" && !slices.Contains(seenWith, capName) && !slices.Contains(st.WithoutCaps, capName) {
			out = append(out, "--with", capName)
			seenWith = append(seenWith, capName)
		}
	}
	for _, capName := range st.WithoutCaps {
		if capName != "" && !slices.Contains(seenWithout, capName) {
			out = append(out, "--without", capName)
		}
	}
	for _, capName := range slices.Sorted(maps.Keys(st.Variants)) {
		// Only emit --variant when --with <cap> is also emitted; cmd/aide rejects
		// orphaned --variant flags, and profile/project capabilities restore
		// st.Variants from sessions/<uuid>.json via mergeResumeVariants.
		if capName == "" || emittedVariantKey[capName] || slices.Contains(st.WithoutCaps, capName) || !slices.Contains(seenWith, capName) {
			continue
		}
		for _, v := range st.Variants[capName] {
			entry := capName + "=" + v
			if v != "" && !seenVariantEntry[entry] {
				out = append(out, "--variant", entry)
				seenVariantEntry[entry] = true
			}
		}
		emittedVariantKey[capName] = true
	}
	return out
}

func collectKeptWithCaps(st session.State, cliArgs []string) map[string]bool {
	out := make(map[string]bool, len(st.WithCaps))
	for _, capName := range st.WithCaps {
		if capName != "" && !slices.Contains(st.WithoutCaps, capName) {
			out[capName] = true
		}
	}
	for i := 0; i < len(cliArgs); i++ {
		arg := cliArgs[i]
		if arg == "--" {
			break
		}
		if allowedKeepBoolFlags[arg] {
			continue
		}
		if allowedKeepValueFlags[arg] {
			if i+1 < len(cliArgs) {
				if arg == "--with" {
					val := cliArgs[i+1]
					if val != "" && !slices.Contains(st.WithoutCaps, val) {
						out[val] = true
					}
				}
				i++
			}
			continue
		}
		if strings.HasPrefix(arg, "--with=") {
			val := strings.TrimPrefix(arg, "--with=")
			if val != "" && !slices.Contains(st.WithoutCaps, val) {
				out[val] = true
			}
		}
	}
	return out
}

func (h *Host) emitOuter7577(clearReport bool) {
	if h.cfg.OuterToken == "" {
		return
	}
	h.stateMu.Lock()
	st := h.sessionState.Clone()
	cliArgs := slices.Clone(h.keptCLIArgs)
	h.stateMu.Unlock()

	var argv []string
	var cwd string
	if !clearReport {
		argv = BuildKeptAideArgv(st, cliArgs)
		if len(argv) == 0 {
			return
		}
		cwd = st.CWD
	}
	frame := osc.FormatOuter7577(h.cfg.OuterToken, h.hostPID, h.now().Unix(), argv, cwd, clearReport)
	if frame == "" {
		return
	}
	_, _ = h.writeStdout([]byte(frame))
}

// EmitStageBlocked writes an OSC 7501 permission-blocked status event to the
// outer terminal when staged changes await human confirmation.
func (h *Host) EmitStageBlocked(msg string) {
	if msg == "" {
		msg = fmt.Sprintf("Permission change staged — press %s to review", h.hotkeyHintLabel())
	}
	frame := osc.Format7501Blocked("aide-stage", "aide", msg)
	_, _ = h.writeStdout([]byte(frame))
}

func (h *Host) emitStageBlockedLocked(msg string) {
	if msg == "" {
		msg = fmt.Sprintf("Permission change staged — press %s to review", h.hotkeyHintLabelLocked())
	}
	frame := osc.Format7501Blocked("aide-stage", "aide", msg)
	_, _ = h.writeStdout([]byte(frame))
}

// EmitStageClear writes an OSC 7501 clear event to the outer terminal.
func (h *Host) EmitStageClear() {
	frame := osc.Format7501Clear("aide-stage")
	_, _ = h.writeStdout([]byte(frame))
}

// EmitEPERMBlocked writes a passive OSC 7501 permission-blocked status event
// (and an OSC 777 desktop/in-app notification when running inside a multiplexer)
// for a sandbox denial observed in child PTY output.
func (h *Host) EmitEPERMBlocked(deniedPath string, writeDenied bool) {
	tildePath := homepath.Tilde(deniedPath, h.cfg.HomeDir)
	mode := "read"
	if writeDenied {
		mode = "write"
	}
	hint := h.hotkeyHintLabel()
	msg := fmt.Sprintf("Permission denied (%s): %s — press %s to allow", mode, tildePath, hint)
	frame := osc.Format7501Blocked("aide-eperm", "aide", msg)
	if !h.cfg.Panes.IsEmpty() {
		frame += osc.Format777Notify(
			"aide: Permission denied ("+mode+")",
			fmt.Sprintf("%s — press %s to allow", tildePath, hint),
		)
	}
	h.epermNotified.Store(true)
	_, _ = h.writeStdout([]byte(frame))
}

// EmitEPERMClear writes an OSC 7501 clear event for "aide-eperm" only when an
// EPERM notification is currently active.
func (h *Host) EmitEPERMClear() {
	if h.epermNotified.Swap(false) {
		_, _ = h.writeStdout([]byte(osc.Format7501Clear("aide-eperm")))
	}
}

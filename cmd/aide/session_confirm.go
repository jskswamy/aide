package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/mux"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/modal"
	"github.com/spf13/cobra"
)

// exitConfig mirrors sysexits.h EX_CONFIG (78) for non-interactive apply/restart
// invocations lacking --ui-bridge-stdin or same-TTY invocations.
const exitConfig = 78

const (
	controlInspectTimeout = 10 * time.Second
	controlApplyTimeout   = 30 * time.Second
	maxBridgeKeyStdinLen  = 4096
)

type exitCodeError struct {
	code int
	err  error
}

func (e *exitCodeError) Error() string { return e.err.Error() }
func (e *exitCodeError) Unwrap() error { return e.err }
func (e *exitCodeError) ExitCode() int { return e.code }

type sessionTargetFlags struct {
	pid      int
	pane     string
	rexBlock string
	cwd      string
}

func (f *sessionTargetFlags) register(cmd *cobra.Command) {
	cmd.Flags().IntVar(&f.pid, "pid", 0, "Target aide host PID")
	cmd.Flags().StringVar(&f.pane, "pane", "", "Target multiplexer pane ID (REX_BLOCK, HERDR_PANE_ID, TMUX_PANE, WEZTERM_PANE, ZELLIJ_PANE_ID, KITTY_WINDOW_ID)")
	cmd.Flags().StringVar(&f.rexBlock, "rex-block", "", "Target Rex block ID (REX_BLOCK)")
	cmd.Flags().StringVar(&f.cwd, "cwd", "", "Target session working directory or project root")
}

func (f *sessionTargetFlags) validate(cmd *cobra.Command) error {
	if cmd != nil && cmd.Flags().Changed("pid") && f.pid <= 0 {
		return fmt.Errorf("invalid --pid %d: must be positive", f.pid)
	}
	if f.pid < 0 {
		return fmt.Errorf("invalid --pid %d: must be positive", f.pid)
	}
	return nil
}

func (f *sessionTargetFlags) resolve(cmd *cobra.Command) (sessionctl.Meta, string, error) {
	if err := f.validate(cmd); err != nil {
		return sessionctl.Meta{}, "", err
	}
	stateDir := sessionStateDir()
	if stateDir == "" {
		return sessionctl.Meta{}, "", errors.New("cannot resolve aide state directory (set HOME or XDG_STATE_HOME)")
	}
	callerCWD, err := os.Getwd()
	if err != nil {
		callerCWD = f.cwd
	}
	meta, err := mux.ResolveTarget(stateDir, callerCWD, mux.TargetQuery{
		PID:      f.pid,
		Pane:     f.pane,
		RexBlock: f.rexBlock,
		CWD:      f.cwd,
	})
	if err != nil {
		return sessionctl.Meta{}, "", err
	}
	return meta, stateDir, nil
}

func sessionStateDir() string {
	return sessionctl.DefaultStateDir(userHomeDir())
}

func cmdContext(cmd *cobra.Command) context.Context {
	if cmd != nil && cmd.Context() != nil {
		return cmd.Context()
	}
	return context.Background()
}

type changeSetFlags struct {
	withCaps    []string
	withoutCaps []string
	variants    []string
	allowRead   []string
	allowWrite  []string
	allowDeny   []string
	envAllow      []string
	unsetEnvAllow []string
	network     string
	allowPorts  []int
	portsAlias  []int
	unguard     []string
	reguard     []string
	gateway     string
	agent       string
	transfer    string
	autoApprove bool
	scope       string
}

func (f *changeSetFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringSliceVar(&f.withCaps, "with", nil, "Capabilities to enable")
	cmd.Flags().StringSliceVar(&f.withoutCaps, "without", nil, "Capabilities to disable")
	cmd.Flags().StringSliceVar(&f.variants, "variant", nil, "Pin capability variants (format: capability=variant)")
	cmd.Flags().StringSliceVar(&f.allowRead, "allow-read", nil, "Extra readable paths to allow")
	cmd.Flags().StringSliceVar(&f.allowWrite, "allow-write", nil, "Extra writable paths to allow")
	cmd.Flags().StringSliceVar(&f.allowDeny, "allow-deny", nil, "Extra paths to deny")
	cmd.Flags().StringSliceVar(&f.envAllow, "env-allow", nil, "Environment variable names or patterns to allow")
	cmd.Flags().StringSliceVar(&f.unsetEnvAllow, "unset-env-allow", nil, "Environment variable allow entries to remove")
	cmd.Flags().StringVar(&f.network, "network", "", "Network mode (outbound|none|unrestricted)")
	cmd.Flags().IntSliceVar(&f.allowPorts, "allow-port", nil, "Allowed outbound TCP ports")
	cmd.Flags().IntSliceVar(&f.portsAlias, "port", nil, "Alias for --allow-port")
	cmd.Flags().StringSliceVar(&f.unguard, "unguard", nil, "Default guards to disable")
	cmd.Flags().StringSliceVar(&f.reguard, "reguard", nil, "Default guards to re-enable")
	cmd.Flags().StringVar(&f.gateway, "gateway", "", "LLM gateway name (or 'none')")
	cmd.Flags().StringVar(&f.agent, "agent", "", "Target agent/harness name")
	cmd.Flags().StringVar(&f.transfer, "transfer", "", "Conversation handling on harness switch: transfer or fresh")
	cmd.Flags().BoolVar(&f.autoApprove, "auto-approve", false, "Enable or disable agent auto-approve (--auto-approve=true|false)")
	cmd.Flags().StringVar(&f.scope, "scope", "", "Where changes apply: session, project, or profile")
}

func (f *changeSetFlags) build(cmd *cobra.Command) (session.ChangeSet, error) {
	var variants map[string][]string
	if len(f.variants) > 0 {
		variants = make(map[string][]string, len(f.variants))
		for _, raw := range f.variants {
			capName, variant, ok := strings.Cut(raw, "=")
			if !ok || capName == "" || variant == "" {
				return session.ChangeSet{}, fmt.Errorf("--variant %q: expected capability=variant", raw)
			}
			variants[capName] = append(variants[capName], variant)
		}
	}

	var ports []int
	if len(f.allowPorts) > 0 || len(f.portsAlias) > 0 {
		ports = make([]int, 0, len(f.allowPorts)+len(f.portsAlias))
		ports = append(ports, f.allowPorts...)
		ports = append(ports, f.portsAlias...)
	}

	harnessName := f.agent

	var autoApprovePtr *bool
	if cmd != nil && cmd.Flags().Changed("auto-approve") {
		v := f.autoApprove
		autoApprovePtr = &v
	}

	cs := session.ChangeSet{
		WithCaps:      f.withCaps,
		WithoutCaps:   f.withoutCaps,
		Variants:      variants,
		ExtraReadable: f.allowRead,
		ExtraWritable: f.allowWrite,
		ExtraDenied:   f.allowDeny,
		EnvAllow:      f.envAllow,
		UnsetEnvAllow: f.unsetEnvAllow,
		NetworkMode:   f.network,
		AllowPorts:    ports,
		Unguard:       f.unguard,
		Reguard:       f.reguard,
		AutoApprove:   autoApprovePtr,
		Gateway:       f.gateway,
		Harness:       harnessName,
		TransferMode:  f.transfer,
		Scope:         session.Scope(f.scope),
	}
	if cs.TransferMode != "" {
		if cs.TransferMode != "transfer" && cs.TransferMode != "fresh" {
			return session.ChangeSet{}, fmt.Errorf("invalid --transfer %q (want transfer or fresh)", cs.TransferMode)
		}
		if cs.Harness == "" {
			return session.ChangeSet{}, fmt.Errorf("--transfer requires --agent")
		}
	}
	if cs.Scope != "" {
		switch cs.Scope {
		case session.ScopeSession, session.ScopeProject, session.ScopeProfile:
		default:
			return session.ChangeSet{}, fmt.Errorf("invalid --scope %q (want session, project, or profile)", cs.Scope)
		}
	}
	return cs, nil
}

// acquireApplyProof verifies human confirmation before any POST /v1/apply call.
// Callers MUST invoke client.Inspect(ctx) prior to calling acquireApplyProof so
// child/descendant processes fail fast with 403 without prompting.
func acquireApplyProof(
	cmd *cobra.Command,
	resp sessionctl.InspectResponse,
	stateDir string,
	uiBridgeStdin bool,
	diffSummary string,
	resumeCmd string,
) ([]byte, error) {
	if uiBridgeStdin {
		raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), maxBridgeKeyStdinLen))
		if err != nil {
			return nil, fmt.Errorf("reading --ui-bridge-stdin: %w", err)
		}
		key := bytes.TrimSpace(raw)
		if len(key) == 0 {
			return nil, errors.New("--ui-bridge-stdin: empty bridge key on stdin")
		}
		if len(key) < sessionctl.MinUIBridgeKeyLen {
			return nil, fmt.Errorf("--ui-bridge-stdin: bridge key length %d is below minimum %d", len(key), sessionctl.MinUIBridgeKeyLen)
		}
		return key, nil
	}

	inFile, inOK := cmd.InOrStdin().(*os.File)
	outFile, outOK := cmd.OutOrStdout().(*os.File)
	if !inOK || !outOK || !isInteractiveTerminal(inFile) || !isInteractiveTerminal(outFile) {
		return nil, &exitCodeError{
			code: exitConfig,
			err:  errors.New("restart confirmation requires an interactive separate TTY or --ui-bridge-stdin; use 'aide session stage' to queue changes for human review"),
		}
	}

	callerTTY := sessionctl.TTYName(inFile)
	if callerTTY != "" && resp.Meta.TTY != "" && callerTTY == resp.Meta.TTY {
		return nil, &exitCodeError{
			code: exitConfig,
			err:  fmt.Errorf("cannot confirm restart from the target session's own TTY (%s); run from another terminal or use 'aide session stage'", callerTTY),
		}
	}

	errOut := cmd.ErrOrStderr()
	if diffSummary != "" {
		fmt.Fprintln(errOut, diffSummary)
	}
	if resumeCmd != "" {
		fmt.Fprintf(errOut, "Resume command: %s\n", resumeCmd)
	}
	cwd := resp.Meta.CWD
	if cwd == "" {
		cwd = "."
	}
	fmt.Fprintf(errOut, "Apply and restart %s in %s? [y/N]: ", resp.Meta.Harness, cwd)

	reader := bufio.NewReader(cmd.InOrStdin())
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("reading confirmation: %w", err)
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	if ans != "y" && ans != "yes" {
		return nil, errors.New("restart aborted")
	}

	key, err := sessionctl.ReadUIBridgeKey(stateDir)
	if err != nil {
		return nil, fmt.Errorf("reading ui-bridge.key: %w", err)
	}
	return key, nil
}

type preparedRestart struct {
	meta       sessionctl.Meta
	client     *sessionctl.Client
	key        []byte
	staged     *session.ChangeSet
	stagedHash string
	state      session.State
}

func prepareRestartProof(cmd *cobra.Command, tf sessionTargetFlags, uiBridgeStdin bool, summary string) (*preparedRestart, error) {
	return prepareRestartProofWithCheck(cmd, tf, uiBridgeStdin, summary, nil)
}

func prepareRestartProofWithCheck(
	cmd *cobra.Command,
	tf sessionTargetFlags,
	uiBridgeStdin bool,
	summary string,
	checkResp func(sessionctl.InspectResponse) error,
) (*preparedRestart, error) {
	meta, stateDir, err := tf.resolve(cmd)
	if err != nil {
		return nil, err
	}
	client := sessionctl.NewClient(meta.Socket)
	ctx, cancel := context.WithTimeout(cmdContext(cmd), controlInspectTimeout)
	defer cancel()
	resp, err := client.Inspect(ctx)
	if err != nil {
		return nil, err
	}
	if checkResp != nil {
		if err := checkResp(resp); err != nil {
			return nil, err
		}
	}
	promptSummary := summary
	if resp.Staged != nil && !resp.Staged.IsEmpty() {
		stagedSummary := formatChangeSetSummary(resp.Staged, resp.Meta.Harness, resp.Available.DefaultHarnessSwitch, "")
		if promptSummary != "" {
			promptSummary += "\nStaged: " + stagedSummary
		} else {
			promptSummary = stagedSummary
		}
	}
	key, err := acquireApplyProof(cmd, resp, stateDir, uiBridgeStdin, promptSummary, formatResumeSummary(resp, resp.Staged))
	if err != nil {
		return nil, err
	}
	stagedHash := (session.ChangeSet{}).Hash()
	if resp.Staged != nil {
		stagedHash = resp.Staged.Hash()
	}
	return &preparedRestart{
		meta:       meta,
		client:     client,
		key:        key,
		staged:     resp.Staged,
		stagedHash: stagedHash,
		state:      resp.State,
	}, nil
}

func executePreparedRestart(cmd *cobra.Command, p *preparedRestart) error {
	return executePreparedRestartWithChangeSet(cmd, p, nil)
}

func executePreparedRestartWithChangeSet(cmd *cobra.Command, p *preparedRestart, cs *session.ChangeSet) error {
	if p == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(cmdContext(cmd), controlApplyTimeout)
	defer cancel()
	reviewedCS := cs
	expectedHash := p.stagedHash
	if reviewedCS != nil {
		expectedHash = reviewedCS.Hash()
	} else if p.staged != nil {
		reviewedCS = p.staged
	}
	_, err := p.client.ApplyReviewed(ctx, p.key, p.meta.PID, reviewedCS, expectedHash, p.stagedHash)
	return err
}

func mergeRestartChangeSet(p *preparedRestart, mutate func(*session.ChangeSet)) *session.ChangeSet {
	var cs session.ChangeSet
	if p != nil && p.staged != nil {
		cs = *p.staged
	}
	if mutate != nil {
		mutate(&cs)
	}
	return &cs
}

type fileSnapshot struct {
	path    string
	existed bool
	data    []byte
	mode    os.FileMode
}

func captureFileSnapshot(path string) fileSnapshot {
	fi, err := os.Lstat(path)
	if err != nil {
		return fileSnapshot{path: path}
	}
	data, rerr := os.ReadFile(path) // #nosec G304 -- caller supplies internal config/prefs path
	if rerr != nil {
		return fileSnapshot{path: path, existed: true, mode: fi.Mode().Perm()}
	}
	return fileSnapshot{
		path:    path,
		existed: true,
		data:    data,
		mode:    fi.Mode().Perm(),
	}
}

func (s fileSnapshot) restore() {
	if s.path == "" {
		return
	}
	if !s.existed {
		_ = os.Remove(s.path)
		return
	}
	if s.data == nil {
		return
	}
	if err := fsutil.AtomicWrite(s.path, s.data); err == nil && s.mode != 0 && s.mode != 0o600 {
		_ = os.Chmod(s.path, s.mode) // #nosec G302 -- restoring original file mode on rollback
	}
}

func captureFileSnapshots(paths ...string) []fileSnapshot {
	snaps := make([]fileSnapshot, 0, len(paths))
	for _, p := range paths {
		if p != "" {
			snaps = append(snaps, captureFileSnapshot(p))
		}
	}
	return snaps
}

func restoreFileSnapshots(snaps []fileSnapshot) {
	for _, s := range snaps {
		s.restore()
	}
}

type projectFileRollback struct {
	snap       fileSnapshot
	store      *trust.Store
	wasTrusted bool
}

func captureProjectRollback(path string, store *trust.Store) projectFileRollback {
	snap := captureFileSnapshot(path)
	var wasTrusted bool
	if snap.existed && store != nil {
		if before, err := store.CheckFile(path); err == nil && before.Status == trust.Trusted {
			wasTrusted = true
		}
	}
	return projectFileRollback{
		snap:       snap,
		store:      store,
		wasTrusted: wasTrusted,
	}
}

func (r projectFileRollback) rollback() {
	if !r.snap.existed {
		_ = os.Remove(r.snap.path)
		return
	}
	if r.wasTrusted && r.store != nil {
		if after, err := r.store.CheckFile(r.snap.path); err == nil && !bytes.Equal(after.Contents, r.snap.data) {
			_ = r.store.Untrust(after.Path, after.Contents)
		}
	}
	r.snap.restore()
}

func trustIfNewlyCreatedForRestart(path string, existedBefore bool, prep *preparedRestart) {
	if existedBefore || prep == nil {
		return
	}
	store := trust.DefaultStore()
	if after, err := store.CheckFile(path); err == nil {
		_ = store.Trust(after.Path, after.Contents)
	}
}

func formatResumeSummary(resp sessionctl.InspectResponse, cs *session.ChangeSet) string {
	st := resp.State
	if st.AideSessionID == "" {
		st.AideSessionID = resp.Meta.AideSessionID
	}
	if st.Harness == "" {
		st.Harness = resp.Meta.Harness
	}
	if st.HarnessSessionID == "" {
		st.HarnessSessionID = resp.Meta.HarnessSessionID
	}
	return modal.BuildResumePreviewWithDefault(st, cs, resp.Available.DefaultHarnessSwitch).Command
}

func formatChangeSetSummary(cs *session.ChangeSet, currentHarness, defaultTransferMode, fallback string) string {
	if cs == nil || cs.IsEmpty() {
		if fallback != "" {
			return fallback
		}
		return "Changes: reload configuration from disk"
	}
	var parts []string
	if len(cs.WithCaps) > 0 {
		parts = append(parts, "+caps=["+strings.Join(cs.WithCaps, ",")+"]")
	}
	if len(cs.WithoutCaps) > 0 {
		parts = append(parts, "-caps=["+strings.Join(cs.WithoutCaps, ",")+"]")
	}
	if len(cs.Variants) > 0 {
		parts = append(parts, fmt.Sprintf("variants=%v", cs.Variants))
	}
	if len(cs.ExtraReadable) > 0 {
		parts = append(parts, "+read=["+strings.Join(cs.ExtraReadable, ",")+"]")
	}
	if len(cs.ExtraWritable) > 0 {
		parts = append(parts, "+write=["+strings.Join(cs.ExtraWritable, ",")+"]")
	}
	if len(cs.ExtraDenied) > 0 {
		parts = append(parts, "+deny=["+strings.Join(cs.ExtraDenied, ",")+"]")
	}
	if len(cs.EnvAllow) > 0 {
		parts = append(parts, "+env=["+tui.SanitizeText(strings.Join(cs.EnvAllow, ","))+"]")
	}
	if len(cs.UnsetEnvAllow) > 0 {
		parts = append(parts, "-env=["+tui.SanitizeText(strings.Join(cs.UnsetEnvAllow, ","))+"]")
	}
	if cs.ResumeTarget != nil {
		rt := cs.ResumeTarget
		switch rt.Mode {
		case session.ResumeModeFresh:
			parts = append(parts, fmt.Sprintf("resume=fresh:%s", tui.SanitizeText(rt.Harness)))
		case session.ResumeModeCrossHarnessHandoff:
			parts = append(parts, fmt.Sprintf("handoff=%s->%s:%s", tui.SanitizeText(rt.SourceHarness), tui.SanitizeText(rt.Harness), tui.SanitizeText(rt.HarnessSessionID)))
		default:
			parts = append(parts, fmt.Sprintf("resume=%s:%s", tui.SanitizeText(rt.Harness), tui.SanitizeText(rt.HarnessSessionID)))
		}
	}
	if cs.NetworkMode != "" {
		parts = append(parts, "network="+cs.NetworkMode)
	}
	if cs.UnrestrictedNetwork != nil {
		parts = append(parts, "unrestricted_network="+strconv.FormatBool(*cs.UnrestrictedNetwork))
	}
	if len(cs.AllowPorts) > 0 {
		pStrs := make([]string, len(cs.AllowPorts))
		for i, p := range cs.AllowPorts {
			pStrs[i] = strconv.Itoa(p)
		}
		parts = append(parts, "ports=["+strings.Join(pStrs, ",")+"]")
	}
	if len(cs.Unguard) > 0 {
		parts = append(parts, "unguard=["+strings.Join(cs.Unguard, ",")+"]")
	}
	if len(cs.Reguard) > 0 {
		parts = append(parts, "reguard=["+strings.Join(cs.Reguard, ",")+"]")
	}
	if cs.AutoApprove != nil {
		parts = append(parts, "auto_approve="+strconv.FormatBool(*cs.AutoApprove))
	}
	if cs.Gateway != "" {
		parts = append(parts, "gateway="+cs.Gateway)
	}
	if cs.Harness != "" {
		note := ""
		if currentHarness != "" && cs.Harness != currentHarness {
			mode := cs.TransferMode
			if mode == "" {
				mode = defaultTransferMode
			}
			if mode == "fresh" {
				note = " (starts fresh conversation)"
			} else {
				note = " (transfers conversation)"
			}
		}
		parts = append(parts, "harness="+cs.Harness+note)
	}
	if cs.Scope != "" {
		parts = append(parts, "scope="+string(cs.Scope))
	}
	return "Changes: " + strings.Join(parts, " ")
}

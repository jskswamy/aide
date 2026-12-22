// Package sessionhost implements the interactive PTY + shadow libghostty-vt
// session supervisor for aide.
package sessionhost

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"
	"go.mitchellh.com/libghostty"
	"golang.org/x/term"

	"github.com/jskswamy/aide/internal/diag"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/osc"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
)

// HostState represents the session host supervisor state machine.
type HostState int32

const (
	// StatePassThrough streams child PTY output directly to stdout while teeing into shadow VT.
	StatePassThrough HostState = iota
	// StateModalOpen renders the modal in the alternate screen while draining child PTY output into shadow VT.
	StateModalOpen
	// StateRestarting validates new policy, stops the prior child, closes prior memfds, and spawns the next generation.
	StateRestarting
)

// ExitError propagates a non-zero child exit code through cmd/aide.
type ExitError struct {
	Code int
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("child exited with code %d", e.Code)
}

// ExitCode returns the underlying process exit status.
func (e *ExitError) ExitCode() int {
	return e.Code
}

// GenerationSpec contains everything needed to spawn one child generation.
type GenerationSpec struct {
	Binary           string
	Args             []string // un-remapped argv (starts with binary); sessionhost applies sandbox.RemapArgvFDs
	Env              []string // OSC7577_TOKEN scrubbed; sessionhost injects innerToken
	ApplyRes         sandbox.ApplyResult
	State            session.State
	HarnessDesc      harness.Descriptor
	HasHarnessDesc   bool
	TUIKey           byte
	ReloadKey        []byte
	Prefix           PrefixConfig
	KeptCLIArgs      []string
	DiagPre          diag.PreInput
	SecretValues     []string // memory-only decrypted secret values for handoff scrubbing; never persisted
	RuntimeDirDenied bool     // true when sandbox deny rules block $AIDE_RUNTIME_DIR
	HandoffFile           string // ephemeral handoff-*.md owned by this generation (if any); never persisted
	TrackedLogFile        string // optional per-generation agy --log-file path for host-side PID tracking (never injected into child env)
	TrackedLogFileManaged bool   // true when aide synthesized an isolated per-generation TrackedLogFile
	TrackedLogDisabled    bool   // true when prepareAgyLogFile blocked/rejected log tracking; disables fallback host discovery
	ConversationStore     string // canonical effective conversation store path for sibling-session isolation (meta.json only; never session.State)
	InitialInput          []byte // optional type-ahead bytes written once to Gen 1 ptmx; cleared before Gen 2+
}

// SwitchRequest carries post-exit context for a mid-session harness switch.
type SwitchRequest struct {
	PrevSpec        *GenerationSpec
	NextSpec        *GenerationSpec // pre-validated fresh target spec (ApplyRes still open)
	Candidate       session.State
	ChangeSet       *session.ChangeSet
	GenNum          int
	SourceSessionID string
	PrevStarted     time.Time
	VTFallback      string
}

// PrepareSwitchFunc runs post-exit on a harness switch to perform conversation
// handoff and optionally rebuild NextSpec. Returning (nil, notice, nil) reuses
// NextSpec as-is. Returning a non-nil error degrades non-fatally to NextSpec.
type PrepareSwitchFunc func(ctx context.Context, req SwitchRequest) (rebuilt *GenerationSpec, notice string, err error)

// PrepareGenerationFunc builds and validates the next child generation before
// any running child is signaled.
type PrepareGenerationFunc func(ctx context.Context, candidate session.State, cs *session.ChangeSet, gen int) (*GenerationSpec, error)

// Config configures sessionhost.Run / NewHost.
type Config struct {
	OuterToken            string
	OuterStdin            *os.File
	OuterStdout           *os.File
	Stderr                io.Writer
	Initial               *GenerationSpec
	PrepareGeneration     PrepareGenerationFunc
	PrepareSwitch         PrepareSwitchFunc
	SessionStore          *session.Store
	RuntimeDir            string
	HomeDir               string
	StateDir              string
	Panes                 sessionctl.Panes
	BuildInspect          func(ctx context.Context, st session.State, staged *session.ChangeSet, gen, childPID int, hostState string, meta sessionctl.Meta) (*sessionctl.InspectResponse, error)
	ValidateChangeSet     func(ctx context.Context, profile string, cs session.ChangeSet) error
	PersistScope          func(ctx context.Context, prev, next session.State, cs *session.ChangeSet) error
	Diagnose              bool
	DiagnoseTrace         bool
	ModalRunner           ModalRunner
	ModalRunnerWithAction func(ctx context.Context, req ModalRequest, action HotkeyAction) (ModalResult, error)
	SignalCh              <-chan os.Signal
	Now                   func() time.Time
	HostPID               int
	GraceTimeout          time.Duration
	PrefixTimeout         time.Duration
	OnReady               func(h *Host)
	OnExit                func(exitCode int, gens []diag.GenerationReport)
	BackgroundTask        func(ctx context.Context)

	// Testable terminal / PTY hooks.
	IsTerminal  func(fd int) bool
	MakeRaw     func(fd int) (*term.State, error)
	RestoreTerm func(fd int, state *term.State) error
	GetWinsize  func(f *os.File) (*pty.Winsize, error)
	SetWinsize  func(f *os.File, ws *pty.Winsize) error
}

// Host supervises an interactive child PTY and shadow libghostty-vt terminal.
//
// Strict lock hierarchy (never invert):
//
//	stateMu -> ptmxMu -> modalMu -> stdoutMu -> vt.mu
type Host struct {
	cfg                Config
	stdin              *os.File
	stdout             *os.File
	stderr             io.Writer
	now                func() time.Time
	hostPID            int
	ttyPath            string
	tuiKey             byte
	reloadKey          []byte
	prefixCfg          PrefixConfig
	filter             *pasteFilter
	vt                 *shadowVT
	stdinDispatchMu    sync.Mutex
	stdinTimerWG       sync.WaitGroup
	lastEscTimerGen    atomic.Uint64
	lastChordTimerGen  atomic.Uint64
	lastReloadTimerGen atomic.Uint64
	lastCSITimerGen    atomic.Uint64
	lastPrefixTimerGen atomic.Uint64

	state atomic.Int32 // HostState

	termMu        sync.Mutex
	stdinIsTTY    bool
	stdoutIsTTY   bool
	origTermState *term.State
	rawActive     bool

	restartMu         sync.Mutex
	restarting        atomic.Bool
	restartDoneCh     chan restartHandoff
	waitLoopDone      chan struct{}
	beforeRestartLock atomic.Pointer[func()]

	stateMu          sync.Mutex
	runCtx           context.Context
	hostLifeCtx      context.Context
	hostLifeCancel   context.CancelFunc
	ctlSrv           *sessionctl.Server
	sessionState     session.State
	stagedChangeSet  *session.ChangeSet
	keptCLIArgs      []string
	activeSpec       *GenerationSpec
	genNum           int
	genPID           int
	curGen           *genHandle
	preLaunchIDs     []string
	hostExiting      bool
	restartPreparing bool
	runCancel        context.CancelFunc
	relaunchErr      *RelaunchTargetError
	generations      []diag.GenerationReport
	metaSeq          uint64

	metaMu      sync.Mutex
	lastMetaSeq uint64

	ptmxMu sync.Mutex
	ptmx   *os.File

	modalMu          sync.Mutex
	modalSeq         uint64
	activeModal      *modalSession
	lastHotkeyAction HotkeyAction
	modalAltScreen   bool
	modalWG          sync.WaitGroup

	stdoutMu sync.Mutex

	termSignalReceived atomic.Bool
	termSignal         atomic.Int32
	termEscalated      atomic.Bool
	outerDisconnected  atomic.Bool
	drainingExit       atomic.Bool
	epermNotified      atomic.Bool
}

type modalSession struct {
	id           uint64
	openGen      int
	openPlain    string
	cancel       context.CancelFunc
	input        *modalInputReader
	resizeCh     chan [2]int
	done         chan struct{}
	mu           sync.Mutex
	forwardBytes []byte
}

func (m *modalSession) setForwardBytes(b []byte) {
	m.mu.Lock()
	m.forwardBytes = append([]byte(nil), b...)
	m.mu.Unlock()
}

func (m *modalSession) getForwardBytes() []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.forwardBytes...)
}

type restartHandoff struct {
	next *genHandle
	ack  chan struct{}
}

type genHandle struct {
	num      int
	spec     *GenerationSpec
	cmd      *exec.Cmd
	ptmx     *os.File
	pid      int
	started  time.Time
	ring     *outputRing
	tap      *osc.Tap
	eperm    *epermWatcher
	pumpDone chan struct{}
	waitDone chan struct{}

	exitMu   sync.Mutex
	exitCode int
	signal   string
	runtime  time.Duration
	waitErr  error
	recorded atomic.Bool
}

// NewHost initializes a Host from cfg.
func NewHost(cfg Config) (*Host, error) {
	if cfg.Initial == nil {
		return nil, errors.New("sessionhost: Initial generation spec is required")
	}
	stdin := cfg.OuterStdin
	if stdin == nil {
		stdin = os.Stdin
	}
	stdout := cfg.OuterStdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := cfg.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	hostPID := cfg.HostPID
	if hostPID <= 0 {
		hostPID = os.Getpid()
	}
	if cfg.GraceTimeout <= 0 {
		cfg.GraceTimeout = 5 * time.Second
	}
	if cfg.PrefixTimeout <= 0 {
		cfg.PrefixTimeout = 1500 * time.Millisecond
	}
	if cfg.ModalRunner == nil {
		cfg.ModalRunner = &defaultModalRunner{}
	}
	if cfg.IsTerminal == nil {
		cfg.IsTerminal = term.IsTerminal
	}
	if cfg.MakeRaw == nil {
		cfg.MakeRaw = term.MakeRaw
	}
	if cfg.RestoreTerm == nil {
		cfg.RestoreTerm = term.Restore
	}
	if cfg.GetWinsize == nil {
		cfg.GetWinsize = pty.GetsizeFull
	}
	if cfg.SetWinsize == nil {
		cfg.SetWinsize = pty.Setsize
	}
	tuiKey := cfg.Initial.TUIKey
	if tuiKey == 0 {
		tuiKey = 0x1D
	}

	ttyPath := sessionctl.TTYName(stdin)
	if ttyPath == "" {
		ttyPath = sessionctl.TTYName(stdout)
	}

	filter := newPasteFilterWithReload(tuiKey, cfg.Initial.ReloadKey)
	var prefixCfg PrefixConfig
	if cfg.Initial.Prefix.isActive() {
		prefixCfg = cfg.Initial.Prefix
		prefixCfg.Bindings = slices.Clone(cfg.Initial.Prefix.Bindings)
		filter.SetPrefixConfig(prefixCfg)
	}

	h := &Host{
		cfg:          cfg,
		stdin:        stdin,
		stdout:       stdout,
		stderr:       stderr,
		now:          nowFn,
		hostPID:      hostPID,
		ttyPath:      ttyPath,
		tuiKey:       tuiKey,
		reloadKey:    slices.Clone(cfg.Initial.ReloadKey),
		prefixCfg:    prefixCfg,
		filter:       filter,
		waitLoopDone: make(chan struct{}),
		sessionState: cfg.Initial.State.Clone(),
		keptCLIArgs:  slices.Clone(cfg.Initial.KeptCLIArgs),
		activeSpec:   cfg.Initial,
	}
	h.state.Store(int32(StatePassThrough))
	return h, nil
}

// Run starts the session host supervisor and blocks until the active child
// exits cleanly (or is terminated).
func Run(cfg Config) error {
	h, err := NewHost(cfg)
	if err != nil {
		return err
	}
	return h.Run(context.Background())
}

// Run executes the supervisor loop.
func (h *Host) Run(ctx context.Context) error {
	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()
	h.stateMu.Lock()
	h.runCancel = runCancel
	h.stateMu.Unlock()
	hostLifeCtx, hostLifeCancel := context.WithCancel(runCtx)
	defer hostLifeCancel()

	h.stateMu.Lock()
	h.runCtx = runCtx
	h.hostLifeCtx = hostLifeCtx
	h.hostLifeCancel = hostLifeCancel
	h.stateMu.Unlock()

	ws := h.queryWinsize()
	vt, err := newShadowVT(ws.Cols, ws.Rows)
	if err != nil {
		_ = h.cfg.Initial.ApplyRes.Close()
		return fmt.Errorf("sessionhost: initializing shadow terminal: %w", err)
	}
	h.vt = vt
	defer vt.Close()

	// Register background teardown before restoreTerm so LIFO defer ordering
	// always restores terminal mode before waiting on non-PTY background tasks.
	bgCtx, bgCancel := context.WithCancel(ctx)
	var bgWG sync.WaitGroup
	defer func() {
		bgCancel()
		bgWG.Wait()
	}()

	h.initTermios()
	defer h.restoreTerm()

	sigCh, rawSigCh, stopSignals := h.startSignals()
	defer stopSignals()

	defer h.closeControlServer()

	var loopWG sync.WaitGroup
	defer func() {
		stopSignals()
		runCancel()
		loopWG.Wait()
	}()

	if h.cfg.Initial != nil && h.cfg.Initial.HasHarnessDesc && h.cfg.Initial.State.HarnessSessionID == "" {
		snapCtx, snapCancel := context.WithTimeout(runCtx, time.Second)
		ids := h.cfg.Initial.HarnessDesc.Resume.SnapshotSessionIDs(snapCtx, envSliceToMap(h.cfg.Initial.Env))
		snapCancel()
		h.stateMu.Lock()
		h.preLaunchIDs = ids
		h.stateMu.Unlock()
	}

	gen, err := h.spawnGeneration(h.cfg.Initial, 1, ws)
	if err != nil {
		return err
	}
	h.setCurrentGen(gen)
	h.startGenerationPumps(gen)
	if len(h.cfg.Initial.InitialInput) > 0 {
		initialInput := h.cfg.Initial.InitialInput
		h.cfg.Initial.InitialInput = nil
		h.writePTY(initialInput)
	}

	if err := h.startControlServer(); err != nil {
		h.terminateGen(gen, syscall.SIGTERM)
		<-gen.waitDone
		return err
	}

	if h.cfg.BackgroundTask != nil {
		bgTask := h.cfg.BackgroundTask
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			bgTask(bgCtx)
		}()
	}

	if (h.cfg.RuntimeDir != "" || (h.cfg.Initial != nil && h.cfg.Initial.HasHarnessDesc)) &&
		(h.cfg.StateDir != "" || h.cfg.SessionStore != nil) {
		loopWG.Add(1)
		go func() {
			defer loopWG.Done()
			h.runtimeTrackLoop(runCtx)
		}()
	}

	if h.cfg.OnReady != nil {
		h.cfg.OnReady(h)
	}

	h.emitOuter7577(false)

	loopWG.Add(1)
	go func() {
		defer loopWG.Done()
		h.signalLoop(runCtx, sigCh, rawSigCh)
	}()
	if h.stdin != nil {
		loopWG.Add(1)
		go func() {
			defer loopWG.Done()
			h.stdinLoop(runCtx)
		}()
	}

	finalGen, err := h.waitLoop(runCtx, gen)
	if err == nil && runCtx.Err() == nil && !h.outerDisconnected.Load() && h.isRawTTY() {
		h.drainingExit.Store(true)
		waitDrainStdin(int(h.stdin.Fd()), 35*time.Millisecond, 60*time.Millisecond) // #nosec G115 -- TTY fd fits in int
	}
	stopSignals()
	runCancel()
	bgCancel()
	h.stateMu.Lock()
	h.hostExiting = true
	h.stateMu.Unlock()
	loopWG.Wait()
	h.stdinTimerWG.Wait()
	h.closeActiveModal()
	h.restoreTerm()
	bgWG.Wait()

	h.stateMu.Lock()
	relErr := h.relaunchErr
	h.stateMu.Unlock()
	if relErr != nil {
		h.syncTrackedSessionIDOnExit(finalGen)
		h.closeControlServer()
		return relErr
	}

	if err != nil {
		h.closeControlServer()
		return err
	}

	h.syncTrackedSessionIDOnExit(finalGen)
	h.closeControlServer()

	finalGen.exitMu.Lock()
	exitCode := finalGen.exitCode
	finalGen.exitMu.Unlock()
	if sig := h.termSignal.Load(); sig > 0 && (exitCode == 0 || h.termEscalated.Load()) {
		exitCode = 128 + int(sig)
	}

	if !h.termSignalReceived.Load() && !h.outerDisconnected.Load() {
		h.emitOuter7577(true)
	}

	if h.cfg.Diagnose {
		h.writeDiagnoseReport(finalGen)
	}
	if h.cfg.OnExit != nil {
		h.stateMu.Lock()
		gens := slices.Clone(h.generations)
		h.stateMu.Unlock()
		h.cfg.OnExit(exitCode, gens)
	}

	if exitCode != 0 {
		return &ExitError{Code: exitCode}
	}
	return nil
}

func (h *Host) waitLoop(ctx context.Context, cur *genHandle) (*genHandle, error) {
	defer close(h.waitLoopDone)
	for {
		select {
		case <-ctx.Done():
			h.stateMu.Lock()
			h.hostExiting = true
			h.stateMu.Unlock()
			h.terminateGen(cur, syscall.SIGTERM)
			<-cur.waitDone
			h.recordGeneration(cur)
			return cur, ctx.Err()

		case <-cur.waitDone:
			h.stateMu.Lock()
			restarting := h.restarting.Load()
			doneCh := h.restartDoneCh
			if !restarting {
				h.hostExiting = true
			}
			h.stateMu.Unlock()
			if restarting && doneCh != nil {
				handoff, ok := <-doneCh
				if ok && handoff.next != nil {
					h.stateMu.Lock()
					h.restarting.Store(false)
					if h.restartDoneCh == doneCh {
						h.restartDoneCh = nil
					}
					h.state.Store(int32(StatePassThrough))
					h.stateMu.Unlock()
					h.startGenerationPumps(handoff.next)
					if handoff.ack != nil {
						close(handoff.ack)
					}
					cur = handoff.next
					continue
				}
				h.stateMu.Lock()
				h.restarting.Store(false)
				if h.restartDoneCh == doneCh {
					h.restartDoneCh = nil
				}
				h.hostExiting = true
				h.stateMu.Unlock()
				if handoff.ack != nil {
					close(handoff.ack)
				}
			}
			h.recordGeneration(cur)
			return cur, nil
		}
	}
}

// State returns a snapshot of the current session.State.
func (h *Host) State() session.State {
	h.stateMu.Lock()
	defer h.stateMu.Unlock()
	return h.sessionState.Clone()
}

// CurrentGeneration returns the 1-based generation counter.
func (h *Host) CurrentGeneration() int {
	h.stateMu.Lock()
	defer h.stateMu.Unlock()
	return h.genNum
}

var (
	errHostRestarting = errors.New("session host is restarting")
	errHostExiting    = errors.New("session host is exiting")
)

func (h *Host) isRestartInFlightLocked() bool {
	return h.restartPreparing || h.restarting.Load() || HostState(h.state.Load()) == StateRestarting
}

// Stage stores a pending ChangeSet and emits OSC 7501 permission-blocked.
func (h *Host) Stage(cs session.ChangeSet) error {
	if err := cs.Validate(); err != nil {
		return err
	}
	h.stateMu.Lock()
	defer h.stateMu.Unlock()
	if h.hostExiting {
		return errHostExiting
	}
	if h.isRestartInFlightLocked() {
		return errHostRestarting
	}
	cp := cs
	h.stagedChangeSet = &cp
	h.emitStageBlockedLocked("")
	return nil
}

// Discard clears any pending staged ChangeSet and emits OSC 7501 clear.
func (h *Host) Discard() error {
	h.stateMu.Lock()
	h.stagedChangeSet = nil
	h.stateMu.Unlock()
	h.EmitStageClear()
	h.EmitEPERMClear()
	return nil
}

// RequestRestart validates candidate config/trust/SOPS/sandbox BEFORE
// signaling the live child, stops the prior child (SIGTERM -> 5s -> SIGKILL),
// closes prior PTY/memfds, and spawns the next generation.
func (h *Host) RequestRestart(ctx context.Context, cs *session.ChangeSet) error {
	_, err := h.requestRestart(ctx, cs, 0, nil, false)
	return err
}

func (h *Host) requestRestart(
	ctx context.Context,
	cs *session.ChangeSet,
	expectedGen int,
	beforeRestart func(context.Context) (func(), error),
	alreadyClaimed bool,
) (bool, error) {
	prepCleared := false
	weOwnPrep := alreadyClaimed
	releaseClaim := func() {
		if weOwnPrep && !prepCleared {
			h.stateMu.Lock()
			h.restartPreparing = false
			prepCleared = true
			h.stateMu.Unlock()
		}
	}

	if h.cfg.PrepareGeneration == nil {
		releaseClaim()
		return false, errors.New("sessionhost: PrepareGeneration callback not configured")
	}

	if fnPtr := h.beforeRestartLock.Load(); fnPtr != nil && *fnPtr != nil {
		(*fnPtr)()
	}

	h.restartMu.Lock()
	defer h.restartMu.Unlock()
	defer func() {
		if weOwnPrep && !prepCleared {
			h.stateMu.Lock()
			h.restartPreparing = false
			h.stateMu.Unlock()
		}
	}()

	h.stateMu.Lock()
	prevState := h.sessionState.Clone()
	prevGenNum := h.genNum
	prevGen := h.curGen
	prevSpec := h.activeSpec
	exiting := h.hostExiting
	if expectedGen > 0 && prevGenNum != expectedGen {
		h.stateMu.Unlock()
		return true, nil
	}
	if exiting || prevGen == nil {
		h.stateMu.Unlock()
		return false, errors.New("sessionhost: no active child generation")
	}
	if !alreadyClaimed {
		if h.restartPreparing {
			h.stateMu.Unlock()
			return false, errHostRestarting
		}
		h.restartPreparing = true
		weOwnPrep = true
	}
	h.stateMu.Unlock()

	var rollback func()
	committed := false
	if beforeRestart != nil {
		var berr error
		rollback, berr = beforeRestart(ctx)
		if berr != nil {
			return false, berr
		}
	}
	defer func() {
		if !committed && rollback != nil {
			rollback()
		}
	}()

	resumeTarget := cs != nil && cs.ResumeTarget != nil
	resumeFresh := resumeTarget && cs.ResumeTarget.Mode == session.ResumeModeFresh
	resumeHandoff := resumeTarget && cs.ResumeTarget.Mode == session.ResumeModeCrossHarnessHandoff
	switchingHarness := (!resumeTarget && cs != nil && cs.Harness != "" && cs.Harness != prevState.Harness) || resumeHandoff
	csForPrep := cs
	if !switchingHarness && cs != nil && cs.Harness != "" {
		copyCS := *cs
		copyCS.Harness = ""
		copyCS.TransferMode = ""
		csForPrep = &copyCS
	}
	if !resumeTarget {
		if trackedID := h.latestTrackedSessionID(ctx, prevSpec, prevGen); trackedID != "" {
			prevState.HarnessSessionID = trackedID
		}
		if prevState.HarnessSessionID == "" && prevSpec != nil && prevSpec.HasHarnessDesc && prevSpec.TrackedLogFile == "" && !prevSpec.TrackedLogDisabled {
			if discovered, derr := h.discoverSessionIDForGen(ctx, prevSpec, prevGen.started); derr == nil && discovered != "" {
				prevState.HarnessSessionID = discovered
			}
		}
	}

	candidate := prevState.Clone()
	if cs != nil && !cs.IsEmpty() {
		var aerr error
		candidate, aerr = cs.Apply(prevState)
		if aerr != nil {
			return false, aerr
		}
	}

	// Capture active terminal viewport BEFORE stopping prevGen so alt-screen
	// harnesses cannot wipe their buffer during SIGTERM teardown.
	var preKillVT string
	if switchingHarness && h.vt != nil {
		preKillVT, _ = h.vt.SnapshotPlain()
	}

	// Validate config, trust, SOPS secrets, and sandbox policy BEFORE signaling child.
	nextSpec, err := h.cfg.PrepareGeneration(ctx, candidate, csForPrep, prevGenNum+1)
	if err != nil {
		return false, err
	}
	if !resumeTarget && !switchingHarness && nextSpec != nil && prevState.Harness != "" && nextSpec.State.Harness != "" && nextSpec.State.Harness != prevState.Harness {
		switchingHarness = true
		if h.vt != nil {
			preKillVT, _ = h.vt.SnapshotPlain()
		}
	}

	if cs != nil && (cs.Scope == session.ScopeProject || cs.Scope == session.ScopeProfile) && h.cfg.PersistScope != nil {
		if perr := h.cfg.PersistScope(ctx, prevState, nextSpec.State, cs); perr != nil {
			_ = nextSpec.ApplyRes.Close()
			return false, perr
		}
	}

	doneCh := make(chan restartHandoff, 1)
	h.stateMu.Lock()
	if h.hostExiting {
		h.restartPreparing = false
		prepCleared = true
		h.stateMu.Unlock()
		_ = nextSpec.ApplyRes.Close()
		return false, errors.New("sessionhost: host is already exiting")
	}
	h.restartDoneCh = doneCh
	h.restarting.Store(true)
	h.restartPreparing = false
	prepCleared = true
	h.stateMu.Unlock()

	cleanupRestartAbort := func() {
		h.stateMu.Lock()
		h.restarting.Store(false)
		if h.restartDoneCh == doneCh {
			h.restartDoneCh = nil
		}
		h.stateMu.Unlock()
		close(doneCh)
	}

	h.modalMu.Lock()
	h.stdoutMu.Lock()
	h.state.Store(int32(StateRestarting))
	ms := h.activeModal
	h.activeModal = nil
	if h.filter != nil {
		h.filter.DiscardPendingModalCSI()
	}
	h.stdoutMu.Unlock()
	h.modalMu.Unlock()
	if ms != nil {
		ms.cancel()
		<-ms.done
	}

	h.modalMu.Lock()
	h.stdoutMu.Lock()
	h.exitModalAltScreenLocked()
	h.stdoutMu.Unlock()
	h.modalMu.Unlock()

	if cs == nil || !cs.Quiet {
		harnessLabel := nonEmpty(nextSpec.State.Harness, prevState.Harness)
		switch {
		case switchingHarness:
			srcLabel := nonEmpty(prevState.Harness, "agent")
			if resumeHandoff && cs.ResumeTarget.SourceHarness != "" {
				srcLabel = cs.ResumeTarget.SourceHarness
			}
			_, _ = h.writeStdout([]byte("\r\n↻ Switching " + srcLabel + " -> " + harnessLabel + "…\r\n"))
		case resumeFresh:
			_, _ = h.writeStdout([]byte("\r\n↻ Starting fresh " + harnessLabel + " conversation…\r\n"))
		default:
			_, _ = h.writeStdout([]byte("\r\n↻ Restarting " + harnessLabel + " with updated permissions…\r\n"))
		}
	}

	h.terminateGen(prevGen, syscall.SIGTERM)
	select {
	case <-prevGen.waitDone:
	case <-time.After(h.cfg.GraceTimeout):
		h.terminateGen(prevGen, syscall.SIGKILL)
		<-prevGen.waitDone
	}

	h.recordGeneration(prevGen)

	h.stateMu.Lock()
	exitingNow := h.hostExiting
	h.stateMu.Unlock()
	if exitingNow {
		_ = nextSpec.ApplyRes.Close()
		cleanupRestartAbort()
		return false, errors.New("sessionhost: host is already exiting")
	}

	// Re-check $AIDE_RUNTIME_DIR/session_id in case a hook updated it while prevGen was shutting down.
	// On a harness switch, capture the final source session ID first, clear the stale file, and
	// delegate post-exit handoff/rebuild via PrepareSwitch (non-fatal fallback to nextSpec).
	switch {
	case switchingHarness:
		transferCtx, transferCancel := context.WithTimeout(h.lifeContext(), 8*time.Second)
		defer transferCancel()

		h.stateMu.Lock()
		liveSessionID := h.sessionState.HarnessSessionID
		h.stateMu.Unlock()
		trackedID := h.latestTrackedSessionID(transferCtx, prevSpec, prevGen)
		srcSessionID := cmp.Or(trackedID, liveSessionID, prevState.HarnessSessionID)
		if srcSessionID == "" && prevSpec != nil && prevSpec.HasHarnessDesc && prevSpec.TrackedLogFile == "" && !prevSpec.TrackedLogDisabled {
			if discovered, derr := h.discoverSessionIDForGen(transferCtx, prevSpec, prevGen.started); derr == nil && discovered != "" {
				srcSessionID = discovered
			}
		}

		if h.cfg.RuntimeDir != "" {
			if rerr := os.Remove(filepath.Join(h.cfg.RuntimeDir, "session_id")); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				fmt.Fprintf(h.stderr, "aide: removing stale session_id: %v\n", rerr)
			}
		}

		if h.cfg.PrepareSwitch != nil {
			rebuilt, notice, serr := h.cfg.PrepareSwitch(transferCtx, SwitchRequest{
				PrevSpec:        prevSpec,
				NextSpec:        nextSpec,
				Candidate:       candidate,
				ChangeSet:       csForPrep,
				GenNum:          prevGenNum + 1,
				SourceSessionID: srcSessionID,
				PrevStarted:     prevGen.started,
				VTFallback:      preKillVT,
			})
			if serr != nil {
				srcLabel := nonEmpty(prevState.Harness, "source")
				dstLabel := nonEmpty(nextSpec.State.Harness, "target")
				warn := fmt.Sprintf("aide: conversation transfer skipped (%v); starting %s fresh", serr, dstLabel)
				if srcSessionID != "" {
					warn += fmt.Sprintf(" (source %s session: %s)", srcLabel, srcSessionID)
				}
				fmt.Fprintln(h.stderr, warn)
				if cs == nil || !cs.Quiet {
					_, _ = h.writeStdout([]byte(warn + "\r\n"))
				}
			} else {
				if rebuilt != nil {
					_ = nextSpec.ApplyRes.Close()
					nextSpec = rebuilt
				}
				if notice != "" && (cs == nil || !cs.Quiet) {
					_, _ = h.writeStdout([]byte(notice + "\r\n"))
				}
			}
		}
	case resumeTarget:
		cleanStaleHandoffFiles(h.cfg.RuntimeDir, nextSpec.HandoffFile)
		// Unlink stale runtime session_id file AFTER prevGen has exited so stop
		// hooks cannot rewrite it and post-restart tracking does not overwrite
		// cs.ResumeTarget.HarnessSessionID.
		if h.cfg.RuntimeDir != "" {
			_ = os.Remove(filepath.Join(h.cfg.RuntimeDir, "session_id"))
		}
	default:
		cleanStaleHandoffFiles(h.cfg.RuntimeDir, nextSpec.HandoffFile)
		if trackedID := h.latestTrackedSessionID(ctx, prevSpec, prevGen); trackedID != "" && trackedID != nextSpec.State.HarnessSessionID {
			candidate = nextSpec.State.Clone()
			candidate.HarnessSessionID = trackedID
			if nextSpec.HandoffFile != "" {
				_ = os.Remove(nextSpec.HandoffFile)
			}
			_ = nextSpec.ApplyRes.Close()
			rebuilt, rerr := h.cfg.PrepareGeneration(ctx, candidate, csForPrep, prevGenNum+1)
			if rerr != nil {
				cleanupRestartAbort()
				return false, rerr
			}
			nextSpec = rebuilt
		}
	}

	// If no harness session ID was captured while running, attempt post-exit discovery.
	if !resumeTarget && !switchingHarness && nextSpec.State.HarnessSessionID == "" && nextSpec.HasHarnessDesc && (prevSpec == nil || (prevSpec.TrackedLogFile == "" && !prevSpec.TrackedLogDisabled)) && !nextSpec.TrackedLogDisabled {
		if discovered, derr := h.discoverSessionIDForGen(ctx, nextSpec, prevGen.started); derr == nil && discovered != "" {
			candidate = nextSpec.State.Clone()
			candidate.HarnessSessionID = discovered
			if nextSpec.HandoffFile != "" {
				_ = os.Remove(nextSpec.HandoffFile)
			}
			_ = nextSpec.ApplyRes.Close()
			if rebuilt, rerr := h.cfg.PrepareGeneration(ctx, candidate, csForPrep, prevGenNum+1); rerr == nil {
				nextSpec = rebuilt
			} else {
				_ = nextSpec.ApplyRes.Close()
				cleanupRestartAbort()
				return false, rerr
			}
		}
	}

	nextSpec.State.UpdatedAt = h.now().UTC()
	if h.cfg.SessionStore != nil && nextSpec.State.AideSessionID != "" {
		if serr := h.cfg.SessionStore.Save(nextSpec.State); serr != nil {
			_ = nextSpec.ApplyRes.Close()
			cleanupRestartAbort()
			return false, serr
		}
	}

	h.stateMu.Lock()
	if h.hostExiting || h.termSignalReceived.Load() {
		h.stateMu.Unlock()
		_ = nextSpec.ApplyRes.Close()
		cleanupRestartAbort()
		return false, errors.New("sessionhost: host is already exiting")
	}
	h.sessionState = nextSpec.State.Clone()
	h.stagedChangeSet = nil
	h.keptCLIArgs = slices.Clone(nextSpec.KeptCLIArgs)
	h.activeSpec = nextSpec
	h.EmitStageClear()
	h.EmitEPERMClear()
	h.stateMu.Unlock()

	if (switchingHarness || resumeFresh || resumeHandoff) && nextSpec.HasHarnessDesc && nextSpec.State.HarnessSessionID == "" {
		snapCtx, snapCancel := context.WithTimeout(h.lifeContext(), time.Second)
		ids := nextSpec.HarnessDesc.Resume.SnapshotSessionIDs(snapCtx, envSliceToMap(nextSpec.Env))
		snapCancel()
		h.stateMu.Lock()
		h.preLaunchIDs = ids
		h.stateMu.Unlock()
	}

	h.stateMu.Lock()
	exitingBeforeSpawn := h.hostExiting || h.termSignalReceived.Load()
	h.stateMu.Unlock()
	if exitingBeforeSpawn {
		_ = nextSpec.ApplyRes.Close()
		cleanupRestartAbort()
		return false, errors.New("sessionhost: host is already exiting")
	}

	ws := h.queryWinsize()
	nextGen, err := h.spawnGeneration(nextSpec, prevGenNum+1, ws)
	if err != nil {
		cleanupRestartAbort()
		return false, err
	}

	if !h.publishRestartGen(nextGen) {
		sig := syscall.Signal(h.termSignal.Load())
		if sig == 0 {
			sig = syscall.SIGTERM
		}
		h.reapUnpublishedGen(nextGen, sig)
		cleanupRestartAbort()
		return false, errors.New("sessionhost: host is already exiting")
	}
	h.syncControlMeta()

	ack := make(chan struct{})
	doneCh <- restartHandoff{next: nextGen, ack: ack}
	close(doneCh)

	select {
	case <-ack:
	case <-h.waitLoopDone:
		h.stateMu.Lock()
		h.restarting.Store(false)
		if h.restartDoneCh == doneCh {
			h.restartDoneCh = nil
		}
		h.stateMu.Unlock()
		h.reapUnpublishedGen(nextGen, syscall.SIGTERM)
		return false, errors.New("sessionhost: host exited during restart")
	}

	committed = true
	h.emitOuter7577(false)
	return false, nil
}

func (h *Host) setCurrentGen(gen *genHandle) {
	_ = h.setCurrentGenInternal(gen, false)
}

func (h *Host) publishRestartGen(gen *genHandle) bool {
	return h.setCurrentGenInternal(gen, true)
}

func (h *Host) setCurrentGenInternal(gen *genHandle, abortIfExiting bool) bool {
	h.stateMu.Lock()
	if abortIfExiting && (h.hostExiting || h.termSignalReceived.Load()) {
		h.stateMu.Unlock()
		return false
	}
	h.genNum = gen.num
	h.genPID = gen.pid
	h.curGen = gen
	h.activeSpec = gen.spec
	prevTUI := h.tuiKey
	prevReload := h.reloadKey
	if gen.spec != nil && (gen.spec.TUIKey != 0 || len(gen.spec.ReloadKey) > 0) {
		if gen.spec.TUIKey != 0 {
			h.tuiKey = gen.spec.TUIKey
		}
		h.reloadKey = slices.Clone(gen.spec.ReloadKey)
	}
	tuiKey := h.tuiKey
	reloadKey := slices.Clone(h.reloadKey)
	keysChanged := tuiKey != prevTUI || !bytes.Equal(reloadKey, prevReload)
	var nextPrefix PrefixConfig
	prefixChanged := false
	if gen.spec != nil && gen.spec.Prefix.isActive() && !prefixConfigEqual(gen.spec.Prefix, h.prefixCfg) {
		nextPrefix = gen.spec.Prefix
		nextPrefix.Bindings = slices.Clone(gen.spec.Prefix.Bindings)
		h.prefixCfg = nextPrefix
		prefixChanged = true
	}
	filter := h.filter
	h.stateMu.Unlock()

	if filter != nil && keysChanged {
		filter.SetKeys(tuiKey, reloadKey)
	}
	if filter != nil && prefixChanged {
		filter.SetPrefixConfig(nextPrefix)
	}

	h.ptmxMu.Lock()
	h.ptmx = gen.ptmx
	h.ptmxMu.Unlock()
	return true
}

func (h *Host) spawnGeneration(spec *GenerationSpec, genNum int, ws *pty.Winsize) (*genHandle, error) {
	innerToken, err := osc.GenerateInnerToken()
	if err != nil {
		_ = spec.ApplyRes.Close()
		return nil, err
	}

	cmdEnv := injectOrReplaceEnv(spec.Env, "OSC7577_TOKEN", innerToken)
	remappedArgs := sandbox.RemapArgvFDs(spec.Args, spec.ApplyRes.ExtraFiles)
	if len(remappedArgs) == 0 {
		remappedArgs = []string{spec.Binary}
	}

	// #nosec G204 -- spec.Binary is resolved by Launcher from config/PATH
	cmd := exec.Command(spec.Binary, remappedArgs[1:]...)
	cmd.Path = spec.Binary
	cmd.Args = remappedArgs
	cmd.Env = cmdEnv
	cmd.ExtraFiles = spec.ApplyRes.ExtraFiles

	// Set FD_CLOEXEC on parent-side ExtraFiles before pty.StartWithSize so
	// only the dup2'd child descriptors (3+i) stay open across exec; otherwise
	// the original FD (e.g. FD 7) leaks into the child alongside FD 3.
	// Direct syscall.Exec paths do not run through sessionhost and continue
	// to inherit the un-CLOEXEC'd FD as required.
	for _, f := range cmd.ExtraFiles {
		if f != nil {
			if fd := f.Fd(); fd <= math.MaxInt {
				syscall.CloseOnExec(int(fd))
			}
		}
	}

	if ws == nil || ws.Cols == 0 || ws.Rows == 0 {
		ws = &pty.Winsize{Cols: 80, Rows: 24}
	}

	ptmx, startErr := pty.StartWithSize(cmd, ws)
	// Close parent-side ExtraFiles/memfds immediately after Start returns (success or error).
	_ = spec.ApplyRes.Close()
	runtime.KeepAlive(spec.ApplyRes)
	if startErr != nil {
		return nil, fmt.Errorf("sessionhost: starting child generation %d: %w", genNum, startErr)
	}

	tap := osc.NewTap(innerToken, h.onChildSessionID)
	lineLimit := envIntDefault("AIDE_DIAGNOSE_STDERR_LINES", 200)
	byteLimit := int64(envIntDefault("AIDE_DIAGNOSE_STDERR_BYTES", 65536))
	ring := newOutputRing(lineLimit, byteLimit)

	gen := &genHandle{
		num:      genNum,
		spec:     spec,
		cmd:      cmd,
		ptmx:     ptmx,
		pid:      cmd.Process.Pid,
		started:  h.now(),
		ring:     ring,
		tap:      tap,
		eperm:    newEPERMWatcher(),
		pumpDone: make(chan struct{}),
		waitDone: make(chan struct{}),
	}

	return gen, nil
}

func (h *Host) startGenerationPumps(gen *genHandle) {
	go h.outputPump(gen, gen.tap)
	go h.waitGeneration(gen)
}

func (h *Host) outputPump(gen *genHandle, tap *osc.Tap) {
	defer close(gen.pumpDone)
	buf := make([]byte, 32*1024)
	for {
		n, err := gen.ptmx.Read(buf)
		if n > 0 {
			clean := tap.Feed(buf[:n])
			h.forwardChildOutput(gen, clean)
		}
		if err != nil {
			break
		}
	}
	if flushed := tap.Flush(); len(flushed) > 0 {
		h.forwardChildOutput(gen, flushed)
	}
}

func (h *Host) forwardChildOutput(gen *genHandle, clean []byte) {
	if len(clean) == 0 {
		return
	}
	if gen.ring != nil {
		gen.ring.Write(clean)
	}
	h.stdoutMu.Lock()
	shouldEmit := h.vt.WriteAndShouldEmit(clean, &h.state)
	if shouldEmit {
		_, _ = h.writeStdoutLocked(clean)
	}
	h.stdoutMu.Unlock()
	if gen.eperm != nil {
		if deniedPath, writeDenied, ok := gen.eperm.Feed(clean, h.cfg.HomeDir); ok && shouldEmit {
			h.EmitEPERMBlocked(deniedPath, writeDenied)
		}
	}
}

func (h *Host) waitGeneration(gen *genHandle) {
	defer close(gen.waitDone)

	err := gen.cmd.Wait()
	elapsed := h.now().Sub(gen.started)

	// Allow outputPump to drain buffered PTY bytes; close ptmx only if a
	// background grandchild still holds the slave TTY open past the drain grace.
	select {
	case <-gen.pumpDone:
	case <-time.After(250 * time.Millisecond):
		_ = gen.ptmx.Close()
		<-gen.pumpDone
	}

	h.ptmxMu.Lock()
	if h.ptmx == gen.ptmx {
		h.ptmx = nil
	}
	h.ptmxMu.Unlock()
	_ = gen.ptmx.Close()

	code, sigName := extractExitStatus(err)

	gen.exitMu.Lock()
	gen.exitCode = code
	gen.signal = sigName
	gen.runtime = elapsed
	gen.waitErr = err
	gen.exitMu.Unlock()
}

func (h *Host) onChildSessionID(id string) {
	if id == "" {
		return
	}
	h.stateMu.Lock()
	changed := h.sessionState.HarnessSessionID != id
	if changed {
		h.sessionState.HarnessSessionID = id
		h.sessionState.UpdatedAt = h.now().UTC()
	}
	st := h.sessionState.Clone()
	h.stateMu.Unlock()

	if !changed {
		return
	}
	if h.cfg.SessionStore != nil && st.AideSessionID != "" {
		_ = h.cfg.SessionStore.Save(st)
	}
	h.syncControlMeta()
	h.emitOuter7577(false)
}

func (h *Host) runtimeTrackLoop(ctx context.Context) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var ticks int
	for {
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			h.syncTrackedSessionID(true)
			ticks++
			if ticks%4 == 0 {
				h.syncDiscoveredSessionID(ctx, nil, true)
			}
		}
	}
}

func (h *Host) syncTrackedSessionIDOnExit(finalGen *genHandle) {
	h.syncTrackedSessionID(true)
	discoverCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	h.syncDiscoveredSessionID(discoverCtx, finalGen, true)
}

func (h *Host) isPeerOwnedSessionID(id string) bool {
	if id == "" || h.cfg.StateDir == "" {
		return false
	}
	peers, err := sessionctl.Discover(h.cfg.StateDir)
	if err != nil {
		// Fail closed: if peer discovery fails, assume the ID could belong to a live peer.
		return true
	}
	for _, m := range peers {
		if m.PID != h.hostPID && m.HarnessSessionID == id {
			return true
		}
	}
	return false
}

func (h *Host) trackProcessSessionID(ctx context.Context, spec *GenerationSpec, gen *genHandle) string {
	if spec == nil || spec.TrackedLogDisabled || !spec.HasHarnessDesc || gen == nil || gen.pid <= 0 || !spec.HarnessDesc.Resume.HasProcessTracking() {
		return ""
	}
	envMap := envSliceToMap(spec.Env)
	if spec.TrackedLogFile != "" {
		envMap[harness.AgyTrackedLogFileEnv] = spec.TrackedLogFile
	} else {
		delete(envMap, harness.AgyTrackedLogFileEnv)
	}
	id := spec.HarnessDesc.Resume.TrackProcessSessionID(ctx, envMap, gen.pid, gen.started)
	if !isValidTrackedSessionID(id) {
		return ""
	}
	if !spec.TrackedLogFileManaged {
		h.stateMu.Lock()
		curID := h.sessionState.HarnessSessionID
		h.stateMu.Unlock()
		if id != curID && h.isPeerOwnedSessionID(id) {
			return ""
		}
	}
	return id
}

func (h *Host) latestTrackedSessionID(ctx context.Context, spec *GenerationSpec, gen *genHandle) string {
	if id := readTrackedSessionID(h.cfg.RuntimeDir); id != "" {
		return id
	}
	return h.trackProcessSessionID(ctx, spec, gen)
}

func (h *Host) syncDiscoveredSessionID(ctx context.Context, gen *genHandle, emitOuter bool) {
	if h.restarting.Load() {
		return
	}
	h.stateMu.Lock()
	curID := h.sessionState.HarnessSessionID
	spec := h.activeSpec
	if gen == nil {
		gen = h.curGen
	}
	h.stateMu.Unlock()
	if spec == nil || !spec.HasHarnessDesc || gen == nil {
		return
	}

	// PID-bound process tracking (e.g. agy's PID-matched CLI log) safely updates
	// HarnessSessionID even when non-empty so in-session /resume switches stay synced.
	if spec.HarnessDesc.Resume.HasProcessTracking() {
		if tracked := h.trackProcessSessionID(ctx, spec, gen); tracked != "" {
			if tracked == curID {
				return
			}
			h.stateMu.Lock()
			if h.restarting.Load() || h.curGen != gen || h.activeSpec != spec || h.sessionState.HarnessSessionID == tracked {
				h.stateMu.Unlock()
				return
			}
			h.sessionState.HarnessSessionID = tracked
			h.sessionState.UpdatedAt = h.now().UTC()
			st := h.sessionState.Clone()
			h.stateMu.Unlock()

			if h.cfg.SessionStore != nil && st.AideSessionID != "" {
				_ = h.cfg.SessionStore.Save(st)
			}
			h.syncControlMeta()
			if emitOuter && !h.outerDisconnected.Load() {
				h.emitOuter7577(false)
			}
			return
		}
		if spec.TrackedLogFile != "" || spec.TrackedLogDisabled {
			return
		}
	}

	if curID != "" {
		return
	}
	if spec.HarnessDesc.Resume.CaptureMode != harness.CaptureDirScan &&
		spec.HarnessDesc.Resume.CaptureMode != harness.CaptureHookScan {
		return
	}

	discovered, err := h.discoverSessionIDForGen(ctx, spec, gen.started)
	if err != nil || discovered == "" {
		return
	}

	h.stateMu.Lock()
	if h.restarting.Load() || h.sessionState.HarnessSessionID != "" || h.curGen != gen || h.activeSpec != spec {
		h.stateMu.Unlock()
		return
	}
	h.sessionState.HarnessSessionID = discovered
	h.sessionState.UpdatedAt = h.now().UTC()
	st := h.sessionState.Clone()
	h.stateMu.Unlock()

	if h.cfg.SessionStore != nil && st.AideSessionID != "" {
		_ = h.cfg.SessionStore.Save(st)
	}
	h.syncControlMeta()
	if emitOuter && !h.outerDisconnected.Load() {
		h.emitOuter7577(false)
	}
}

func (h *Host) discoverSessionIDForGen(ctx context.Context, spec *GenerationSpec, started time.Time) (string, error) {
	if spec == nil || !spec.HasHarnessDesc {
		return "", nil
	}
	envMap := envSliceToMap(spec.Env)
	delete(envMap, harness.AgyTrackedLogFileEnv)
	delete(envMap, "AIDE_CHILD_PID")
	h.stateMu.Lock()
	cwd := spec.State.CWD
	if cwd == "" {
		cwd = h.sessionState.CWD
	}
	projRoot := spec.State.ProjectRoot
	if projRoot == "" {
		projRoot = h.sessionState.ProjectRoot
	}
	preLaunch := slices.Clone(h.preLaunchIDs)
	selfSessionID := h.sessionState.AideSessionID
	h.stateMu.Unlock()
	if cwd != "" {
		envMap["AIDE_SESSION_CWD"] = cwd
	}
	if projRoot != "" {
		envMap["AIDE_PROJECT_ROOT"] = projRoot
	}
	if cwd == "" && projRoot == "" && spec.HarnessDesc.Resume.HasDirDiscovery() {
		return "", nil
	}
	exclude := preLaunch
	if h.cfg.StateDir != "" {
		if active, err := sessionctl.Discover(h.cfg.StateDir); err == nil {
			for _, m := range active {
				if m.PID != h.hostPID && m.HarnessSessionID != "" {
					exclude = append(exclude, m.HarnessSessionID)
				}
			}
		}
	}
	if h.cfg.SessionStore != nil {
		if saved, err := h.cfg.SessionStore.List(); err == nil {
			for _, other := range saved {
				if other.AideSessionID != selfSessionID && other.HarnessSessionID != "" {
					exclude = append(exclude, other.HarnessSessionID)
				}
			}
		}
	}
	if len(exclude) > 0 {
		envMap["AIDE_EXCLUDE_SESSION_IDS"] = strings.Join(exclude, ",")
	}
	return spec.HarnessDesc.Resume.DiscoverSessionID(ctx, envMap, started)
}

func (h *Host) syncTrackedSessionID(emitOuter bool) {
	if h.restarting.Load() {
		return
	}
	id := readTrackedSessionID(h.cfg.RuntimeDir)
	if id == "" {
		return
	}
	h.stateMu.Lock()
	if h.restarting.Load() {
		h.stateMu.Unlock()
		return
	}
	changed := h.sessionState.HarnessSessionID != id
	if changed {
		h.sessionState.HarnessSessionID = id
		h.sessionState.UpdatedAt = h.now().UTC()
	}
	st := h.sessionState.Clone()
	h.stateMu.Unlock()

	if !changed {
		return
	}
	if h.cfg.SessionStore != nil && st.AideSessionID != "" {
		_ = h.cfg.SessionStore.Save(st)
	}
	h.syncControlMeta()
	if emitOuter && !h.outerDisconnected.Load() {
		h.emitOuter7577(false)
	}
}

func readTrackedSessionID(runtimeDir string) string {
	if runtimeDir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(runtimeDir, "session_id"))
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(string(raw))
	if !isValidTrackedSessionID(id) {
		return ""
	}
	return id
}

func isValidTrackedSessionID(id string) bool {
	if id == "" || id == "." || id == ".." || len(id) > 256 || strings.HasPrefix(id, "-") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c < 0x20 || c == 0x7f || c == '/' || c == '\\' {
			return false
		}
	}
	return true
}

func (h *Host) stdinLoop(ctx context.Context) {
	h.stdinLoopWithReader(ctx, h.stdin)
}

func (h *Host) stdinLoopWithReader(ctx context.Context, r io.Reader) {
	h.stateMu.Lock()
	filter := h.filter
	if filter == nil {
		filter = newPasteFilterWithReload(h.tuiKey, h.reloadKey)
		h.filter = filter
	}
	h.stateMu.Unlock()
	buf := make([]byte, 4096)

	stdinFile, _ := r.(*os.File)
	for {
		if ctx.Err() != nil {
			return
		}
		if stdinFile != nil && !pollStdinReady(ctx, stdinFile) {
			return
		}
		n, err := r.Read(buf)
		if ctx.Err() != nil {
			return
		}
		if n > 0 {
			h.dispatchStdinChunk(ctx, filter, buf[:n])
		}
		if err != nil {
			if errors.Is(err, syscall.EINTR) || errors.Is(err, syscall.EAGAIN) {
				continue
			}
			if ctx.Err() == nil && h.stdinIsTTY {
				h.outerDisconnected.Store(true)
				h.stateMu.Lock()
				cur := h.curGen
				h.stateMu.Unlock()
				if cur != nil {
					h.terminateGen(cur, syscall.SIGHUP)
				}
			}
			return
		}
	}
}

func (h *Host) dispatchStdinChunk(ctx context.Context, filter *pasteFilter, chunk []byte) {
	remaining := chunk
	for len(remaining) > 0 {
		h.stdinDispatchMu.Lock()
		if h.drainingExit.Load() {
			h.stdinDispatchMu.Unlock()
			return
		}
		curState := HostState(h.state.Load())

		switch curState {
		case StatePassThrough:
			emit, action, tail := filter.FeedAction(remaining, true)
			if len(emit) > 0 {
				if bytes.Contains(emit, []byte{0x1b}) && h.childPTYEchoEnabled() {
					emit = stripTerminalProbeReplies(emit)
				}
				if len(emit) > 0 {
					h.writePTY(emit)
				}
			}
			h.stdinDispatchMu.Unlock()
			h.dispatchHotkeyAction(ctx, action)
			remaining = tail

		case StateModalOpen:
			h.modalMu.Lock()
			ms := h.activeModal
			latestState := HostState(h.state.Load())
			if ms == nil || latestState != StateModalOpen {
				h.modalMu.Unlock()
				h.stdinDispatchMu.Unlock()
				if latestState == StatePassThrough && ctx.Err() == nil {
					continue
				}
				return
			}
			emit, action, tail := filter.FeedAction(remaining, false)
			if action == HotkeyModal {
				fwd := make([]byte, 0, 1+len(tail))
				fwd = append(fwd, filter.TUIKey())
				fwd = append(fwd, tail...)
				ms.setForwardBytes(fwd)
			}
			h.modalMu.Unlock()
			if len(emit) > 0 {
				ms.input.Push(emit)
			}
			h.stdinDispatchMu.Unlock()
			if action == HotkeyModal {
				ms.cancel()
				<-ms.done
				// tail was consumed into forwardBytes and written to child PTY.
				return
			}
			remaining = tail

		case StateRestarting:
			h.stdinDispatchMu.Unlock()
			return
		}
	}

	if pending, gen := filter.PendingEscGen(); pending && gen != h.lastEscTimerGen.Swap(gen) {
		h.startStdinTimer(ctx, 25*time.Millisecond, func() {
			h.stdinDispatchMu.Lock()
			act := filter.FlushPendingEscActionGen(gen)
			if act == HotkeyNone {
				h.stdinDispatchMu.Unlock()
				return
			}
			state := HostState(h.state.Load())
			if act.isModalAction() && state == StateModalOpen {
				h.modalMu.Lock()
				ms := h.activeModal
				h.modalMu.Unlock()
				if ms != nil {
					ms.input.Push([]byte{0x1b})
				}
				h.stdinDispatchMu.Unlock()
				return
			}
			h.stdinDispatchMu.Unlock()
			if state == StatePassThrough {
				h.dispatchHotkeyAction(ctx, act)
			}
		})
	}

	if pending, gen := filter.PendingChordGen(); pending && gen != h.lastChordTimerGen.Swap(gen) {
		h.startStdinTimer(ctx, 250*time.Millisecond, func() {
			h.stdinDispatchMu.Lock()
			if !filter.FlushPendingChordGen(gen) {
				h.stdinDispatchMu.Unlock()
				return
			}
			state := HostState(h.state.Load())
			if state == StateModalOpen {
				h.modalMu.Lock()
				ms := h.activeModal
				h.modalMu.Unlock()
				if ms != nil {
					ms.input.Push([]byte{filter.TUIKey()})
				}
				h.stdinDispatchMu.Unlock()
				return
			}
			h.stdinDispatchMu.Unlock()
			if state == StatePassThrough {
				h.openModal(ctx, HotkeyModal)
			}
		})
	}

	if pending, gen := filter.PendingReloadGen(); pending && gen != h.lastReloadTimerGen.Swap(gen) {
		h.startStdinTimer(ctx, 300*time.Millisecond, func() {
			h.stdinDispatchMu.Lock()
			defer h.stdinDispatchMu.Unlock()
			b0, ok := filter.FlushPendingReloadBytesGen(gen)
			if !ok {
				return
			}
			switch HostState(h.state.Load()) {
			case StatePassThrough:
				h.writePTY(b0)
			case StateModalOpen:
				h.modalMu.Lock()
				ms := h.activeModal
				h.modalMu.Unlock()
				if ms != nil {
					ms.input.Push(b0)
				}
			case StateRestarting:
			}
		})
	}

	if pending, gen := filter.PendingCSIGen(); pending && gen != h.lastCSITimerGen.Swap(gen) {
		h.startStdinTimer(ctx, 25*time.Millisecond, func() {
			h.stdinDispatchMu.Lock()
			state := HostState(h.state.Load())
			emit, act, tail, ok := filter.FlushPendingCSIGen(gen, state == StatePassThrough)
			if !ok {
				h.stdinDispatchMu.Unlock()
				return
			}
			var schedulePrefix bool
			var pgen uint64
			switch state {
			case StatePassThrough:
				if len(emit) > 0 {
					h.writePTY(emit)
				}
				schedulePrefix, pgen = filter.PendingPrefixGen()
				h.stdinDispatchMu.Unlock()
				if act.isModalAction() {
					h.openModal(ctx, act)
					if len(tail) > 0 {
						h.modalMu.Lock()
						ms := h.activeModal
						h.modalMu.Unlock()
						if ms != nil {
							ms.input.Push(tail)
						}
					}
				} else if act == HotkeyReload {
					go h.triggerSilentReload(ctx)
				}
				if schedulePrefix && pgen != h.lastPrefixTimerGen.Swap(pgen) {
					h.schedulePrefixTimeout(ctx, filter, pgen)
				}
			case StateModalOpen:
				h.modalMu.Lock()
				ms := h.activeModal
				h.modalMu.Unlock()
				if ms != nil {
					if len(emit) > 0 {
						ms.input.Push(emit)
					}
					if len(tail) > 0 {
						ms.input.Push(tail)
					}
				}
				h.stdinDispatchMu.Unlock()
			case StateRestarting:
				h.stdinDispatchMu.Unlock()
			}
		})
	}

	if pending, gen := filter.PendingPrefixGen(); pending && gen != h.lastPrefixTimerGen.Swap(gen) {
		h.schedulePrefixTimeout(ctx, filter, gen)
	}
}

func (h *Host) startStdinTimer(ctx context.Context, delay time.Duration, fn func()) {
	h.stateMu.Lock()
	if h.hostExiting || ctx.Err() != nil {
		h.stateMu.Unlock()
		return
	}
	h.stdinTimerWG.Add(1)
	h.stateMu.Unlock()
	go func() {
		defer h.stdinTimerWG.Done()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if ctx.Err() == nil {
			fn()
		}
	}()
}

func (h *Host) dispatchHotkeyAction(ctx context.Context, action HotkeyAction) {
	if action == HotkeyReload {
		go h.triggerSilentReload(ctx)
		return
	}
	if action.isModalAction() {
		h.openModal(ctx, action)
	}
}

func (h *Host) schedulePrefixTimeout(ctx context.Context, filter *pasteFilter, gen uint64) {
	timeout := h.cfg.PrefixTimeout
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	h.startStdinTimer(ctx, timeout, func() {
		filter.CancelPendingPrefix(gen)
	})
}

func (h *Host) triggerSilentReload(ctx context.Context) {
	if ctx == nil || ctx.Err() != nil {
		return
	}
	h.stateMu.Lock()
	var cs session.ChangeSet
	if h.stagedChangeSet != nil {
		cs = *h.stagedChangeSet
	}
	h.stateMu.Unlock()
	cs.Quiet = true
	if err := h.RequestRestart(ctx, &cs); err != nil && !errors.Is(err, errHostRestarting) && !errors.Is(err, errHostExiting) && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(h.stderr, "aide: silent reload failed: %v\n", err)
	}
}

func (h *Host) hostContext() context.Context {
	h.stateMu.Lock()
	defer h.stateMu.Unlock()
	return h.runCtx
}

func (h *Host) lifeContext() context.Context {
	h.stateMu.Lock()
	ctx := h.hostLifeCtx
	runCtx := h.runCtx
	h.stateMu.Unlock()
	if ctx != nil {
		return ctx
	}
	if runCtx != nil {
		return runCtx
	}
	return context.Background()
}

// cleanStaleHandoffFiles removes any prior handoff-*.md files from runtimeDir
// via non-following os.Remove, preserving keepPath (when non-empty) so a
// freshly written passive attachment for the next generation remains intact.
func cleanStaleHandoffFiles(runtimeDir, keepPath string) {
	if runtimeDir == "" {
		return
	}
	keepBase := ""
	if keepPath != "" {
		keepBase = filepath.Base(keepPath)
	}
	entries, err := os.ReadDir(runtimeDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == keepBase {
			continue
		}
		if strings.HasPrefix(name, "handoff-") && strings.HasSuffix(name, ".md") {
			_ = os.Remove(filepath.Join(runtimeDir, name))
		}
	}
}

type dryRunContextKey struct{}

func withDryRun(ctx context.Context) context.Context {
	return context.WithValue(ctx, dryRunContextKey{}, true)
}

// IsDryRun reports whether ctx originates from Host.ValidateRestart dry-run
// generation preparation so callbacks can skip side effects such as mkdir.
func IsDryRun(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(dryRunContextKey{}).(bool)
	return v
}

// ValidateRestart performs a dry-run generation preparation for cs without
// signaling the running child or mutating Host state. It uses a non-blocking
// restartMu.TryLock so concurrent external restarts never race with modal
// validation and modal cancellation never deadlocks waiting on restartMu.
func (h *Host) ValidateRestart(ctx context.Context, cs *session.ChangeSet) error {
	if h.cfg.PrepareGeneration == nil {
		return errors.New("sessionhost: PrepareGeneration callback not configured")
	}
	if !h.restartMu.TryLock() {
		return errHostRestarting
	}
	defer h.restartMu.Unlock()

	h.stateMu.Lock()
	prevState := h.sessionState.Clone()
	prevGenNum := h.genNum
	prevGen := h.curGen
	prevSpec := h.activeSpec
	exiting := h.hostExiting
	h.stateMu.Unlock()

	if exiting || prevGen == nil {
		return errors.New("sessionhost: no active child generation")
	}

	switchingHarness := cs != nil && cs.Harness != "" && cs.Harness != prevState.Harness
	csForPrep := cs
	if !switchingHarness && cs != nil && cs.Harness != "" {
		copyCS := *cs
		copyCS.Harness = ""
		copyCS.TransferMode = ""
		csForPrep = &copyCS
	}
	if !switchingHarness {
		if trackedID := h.latestTrackedSessionID(ctx, prevSpec, prevGen); trackedID != "" {
			prevState.HarnessSessionID = trackedID
		}
		if prevState.HarnessSessionID == "" && prevSpec != nil && prevSpec.HasHarnessDesc && prevSpec.TrackedLogFile == "" && !prevSpec.TrackedLogDisabled {
			if discovered, derr := h.discoverSessionIDForGen(ctx, prevSpec, prevGen.started); derr == nil && discovered != "" {
				prevState.HarnessSessionID = discovered
			}
		}
	}

	candidate := prevState.Clone()
	if cs != nil && !cs.IsEmpty() {
		var err error
		candidate, err = cs.Apply(prevState)
		if err != nil {
			return err
		}
	}

	spec, err := h.cfg.PrepareGeneration(withDryRun(ctx), candidate, csForPrep, prevGenNum+1)
	if err != nil {
		return err
	}
	if spec != nil {
		if spec.HandoffFile != "" {
			_ = os.Remove(spec.HandoffFile)
		}
		_ = spec.ApplyRes.Close()
	}
	return nil
}

// LastHotkeyAction returns the most recent HotkeyAction that opened the modal.
func (h *Host) LastHotkeyAction() HotkeyAction {
	h.modalMu.Lock()
	defer h.modalMu.Unlock()
	return h.lastHotkeyAction
}

// OpenModal transitions the host from PassThrough to ModalOpen using the
// supervisor run context (safe to call from HTTP control handlers).
func (h *Host) OpenModal() bool {
	return h.openModal(h.hostContext(), HotkeyModal)
}

func (h *Host) openModal(ctx context.Context, action HotkeyAction) bool {
	return h.openModalWithTarget(ctx, action, "", "")
}

func (h *Host) openModalWithTarget(ctx context.Context, action HotkeyAction, initialTab, initialSection string) bool {
	if ctx == nil || ctx.Err() != nil {
		return false
	}
	if HostState(h.state.Load()) != StatePassThrough {
		return false
	}

	h.syncDiscoveredSessionID(ctx, nil, false)
	insp, ierr := h.InspectControl(ctx)

	modalCtx, cancel := context.WithCancel(ctx)
	input := newModalInputReader(modalCtx)
	resizeCh := make(chan [2]int, 8)
	ms := &modalSession{
		cancel:   cancel,
		input:    input,
		resizeCh: resizeCh,
		done:     make(chan struct{}),
	}

	h.stateMu.Lock()
	h.modalMu.Lock()
	h.stdoutMu.Lock()
	if ctx.Err() != nil || h.hostExiting || h.isRestartInFlightLocked() || !h.state.CompareAndSwap(int32(StatePassThrough), int32(StateModalOpen)) {
		h.stdoutMu.Unlock()
		h.modalMu.Unlock()
		h.stateMu.Unlock()
		cancel()
		input.Close()
		return false
	}
	openGen := h.genNum
	genPID := h.genPID
	curGen := h.curGen
	tuiKey := h.tuiKey
	st := h.sessionState.Clone()
	var staged *session.ChangeSet
	if h.stagedChangeSet != nil {
		cp := *h.stagedChangeSet
		staged = &cp
	}
	h.modalSeq++
	ms.id = h.modalSeq
	ms.openGen = openGen
	h.lastHotkeyAction = action
	plain, _ := h.vt.SnapshotPlain()
	ms.openPlain = plain
	cols, rows := h.vt.Dimensions()
	_, _ = h.writeStdoutLocked([]byte("\x1b[?1049h\x1b[0m\x1b[r\x1b[H\x1b[2J\x1b[>1u"))
	if h.epermNotified.Swap(false) {
		_, _ = h.writeStdoutLocked([]byte(osc.Format7501Clear("aide-eperm")))
	}
	h.modalAltScreen = true
	h.activeModal = ms
	h.modalWG.Add(1)
	h.stdoutMu.Unlock()
	h.modalMu.Unlock()
	h.stateMu.Unlock()

	var observedEPERMs []EPERMRecord
	var genStarted time.Time
	if curGen != nil {
		observedEPERMs = curGen.eperm.Records()
		genStarted = curGen.started
	}

	var inspectPtr *sessionctl.InspectResponse
	if ierr == nil {
		inspCopy := insp
		inspCopy.Generation = openGen
		inspCopy.ChildPID = genPID
		inspCopy.State = st.Clone()
		inspCopy.Staged = staged
		if staged != nil {
			inspCopy.StagedHash = staged.Hash()
		} else {
			inspCopy.StagedHash = ""
		}
		if inspCopy.Effective.Generation == 0 {
			inspCopy.Effective.Generation = openGen
		}
		if inspCopy.Effective.StartTime.IsZero() && !genStarted.IsZero() {
			inspCopy.Effective.StartTime = genStarted.UTC()
		}
		inspectPtr = &inspCopy
	}

	outWriter := newModalOutputWriter(h)
	req := ModalRequest{
		PlainBackdrop:   plain,
		Cols:            int(cols),
		Rows:            int(rows),
		Hotkey:          tuiKey,
		InitialTab:      initialTab,
		InitialSection:  initialSection,
		SessionState:    st,
		Staged:          staged,
		Inspect:         inspectPtr,
		HostPID:         h.hostPID,
		StateDir:        h.cfg.StateDir,
		HomeDir:         h.cfg.HomeDir,
		RuntimeDir:      h.cfg.RuntimeDir,
		Input:           input,
		Output:          outWriter,
		ResizeCh:        resizeCh,
		OnStage:         h.Stage,
		OnDiscard:       h.Discard,
		BuildDiagnose:   h.buildLiveDiagnoseMarkdown,
		ValidateRestart: h.ValidateRestart,
		ObservedEPERMs:  observedEPERMs,
	}

	go func() {
		defer h.modalWG.Done()
		defer close(ms.done)
		defer input.Close()
		defer cancel()

		var res ModalResult
		var err error
		if h.cfg.ModalRunnerWithAction != nil {
			res, err = h.cfg.ModalRunnerWithAction(modalCtx, req, action)
		} else {
			res, err = h.cfg.ModalRunner.Run(modalCtx, req)
		}
		_ = outWriter.Flush()

		// If the host is shutting down, exit alt-screen cleanly under modalMu -> stdoutMu
		// before closing ms.done.
		if ctx.Err() != nil {
			h.modalMu.Lock()
			h.stdoutMu.Lock()
			if h.activeModal == ms {
				h.activeModal = nil
			}
			if h.modalSeq == ms.id && h.modalAltScreen {
				h.exitModalAltScreenLocked()
				h.flushModalExitVTPlainLocked(ms)
			}
			h.stdoutMu.Unlock()
			h.modalMu.Unlock()
			return
		}

		h.modalMu.Lock()
		stillOwner := h.activeModal == ms && h.modalSeq == ms.id && HostState(h.state.Load()) == StateModalOpen
		// Hotkey forward from stdin dispatcher overrides ModalOutcomeClose / ModalOutcomeRestart.
		if fwd := ms.getForwardBytes(); len(fwd) > 0 {
			res.Outcome = ModalOutcomeForwardHotkey
			res.ForwardBytes = fwd
			err = nil
		}
		if !stillOwner {
			if h.activeModal == ms {
				h.activeModal = nil
			}
			h.modalMu.Unlock()
			return
		}
		if err == nil && res.Outcome == ModalOutcomeRestart {
			// Claim ownership and transition StateModalOpen -> StateRestarting while
			// keeping h.modalSeq == ms.id and h.modalAltScreen = true until validation
			// succeeds (so a failed restart restores VT cleanly without emitting a
			// duplicate \x1b[?1049l, while an intervening RequestRestart still sees
			// modalAltScreen and exits alt-screen before printing its restart banner).
			h.activeModal = nil
			h.state.Store(int32(StateRestarting))
			h.modalMu.Unlock()

			stale, rerr := h.requestRestart(ctx, res.ChangeSet, ms.openGen, res.BeforeRestart, false)
			if stale {
				return
			}
			if rerr == nil {
				if res.AfterRestart != nil {
					if aerr := res.AfterRestart(ctx); aerr != nil {
						fmt.Fprintf(h.stderr, "aide: post-restart hook warning: %v\n", aerr)
					}
				}
				return
			}
			fmt.Fprintf(h.stderr, "aide: restart failed: %v\n", rerr)
			_ = h.restoreVTFromModalStates(ms, true)
			return
		}
		if err == nil && res.Outcome == ModalOutcomeRelaunchTarget && res.RelaunchTarget != nil {
			if verr := res.RelaunchTarget.Validate(); verr != nil {
				h.modalMu.Unlock()
				fmt.Fprintf(h.stderr, "aide: invalid relaunch target: %v\n", verr)
				_ = h.restoreVTFromModal(ms)
				return
			}
			h.activeModal = nil
			h.stdoutMu.Lock()
			h.exitModalAltScreenLocked()
			h.stdoutMu.Unlock()
			h.modalMu.Unlock()

			h.stateMu.Lock()
			h.relaunchErr = &RelaunchTargetError{Target: *res.RelaunchTarget}
			cancel := h.runCancel
			h.stateMu.Unlock()
			if cancel != nil {
				cancel()
			}
			return
		}
		h.modalMu.Unlock()

		if err == nil && res.Outcome == ModalOutcomeOpenDashboard {
			_ = h.restoreVTFromModal(ms)
			return
		}

		restored := h.restoreVTFromModal(ms)
		if restored && res.Outcome == ModalOutcomeForwardHotkey && len(res.ForwardBytes) > 0 {
			h.writePTY(res.ForwardBytes)
		}
	}()
	return true
}

// exitModalAltScreenLocked pops the modal Kitty keyboard entry and exits the
// modal alternate screen if active. Caller must hold modalMu and stdoutMu.
func (h *Host) exitModalAltScreenLocked() {
	if h.modalAltScreen {
		h.modalAltScreen = false
		_, _ = h.writeStdoutLocked([]byte("\x1b[<u\x1b[?1049l"))
	}
}

// flushModalExitVTPlainLocked writes any newly captured visible shadowVT text
// when the child exits while the modal was suppressing outer stdout. Caller
// must hold modalMu and stdoutMu.
func (h *Host) flushModalExitVTPlainLocked(ms *modalSession) {
	if h.vt == nil || h.restarting.Load() || h.outerDisconnected.Load() {
		return
	}
	curPlain, err := h.vt.SnapshotPlain()
	if err != nil || strings.TrimSpace(curPlain) == "" {
		return
	}
	toFlush := curPlain
	if ms != nil && ms.openPlain != "" {
		if curPlain == ms.openPlain {
			return
		}
		if strings.HasPrefix(curPlain, ms.openPlain) {
			toFlush = strings.TrimLeft(strings.TrimPrefix(curPlain, ms.openPlain), "\r\n")
		}
	}
	if strings.TrimSpace(toFlush) == "" {
		return
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(toFlush, "\r\n", "\n"), "\n", "\r\n")
	normalized = strings.TrimRight(normalized, "\r\n")
	if normalized == "" {
		return
	}
	_, _ = h.writeStdoutLocked([]byte("\r\n" + normalized + "\r\n"))
}

// formatVTRestoreBytes builds the outer terminal sequence to pop the modal
// Kitty entry, transition out of the modal alt-screen when returning to the
// child's primary screen, and replay the child's VT snapshot.
func formatVTRestoreBytes(vtBytes []byte, scr libghostty.TerminalScreen) []byte {
	var out bytes.Buffer
	out.Grow(len(vtBytes) + 48)
	out.WriteString("\x1b[<u")
	if scr == libghostty.ScreenAlternate {
		// Outer terminal is already in alternate screen from openModal; never emit
		// \x1b[?1049l here or it would switch back to and erase the outer primary screen.
		out.WriteString("\x1b[r\x1b[0m\x1b[2J\x1b[H")
		if !hasAltScreenEnter(vtBytes) {
			out.WriteString("\x1b[?1049h")
		}
	} else {
		out.WriteString("\x1b[?1049l\x1b[r\x1b[0m\x1b[2J\x1b[H")
	}
	if len(vtBytes) > 0 {
		out.Write(vtBytes)
	}
	return out.Bytes()
}

func (h *Host) restoreVTFromModal(ms *modalSession) bool {
	return h.restoreVTFromModalStates(ms, false)
}

func (h *Host) restoreVTFromModalStates(ms *modalSession, allowRestarting bool) bool {
	h.stateMu.Lock()
	exiting := h.hostExiting || (h.runCtx != nil && h.runCtx.Err() != nil)
	curGenNum := h.genNum
	h.modalMu.Lock()
	h.stdoutMu.Lock()
	if ms == nil || h.modalSeq != ms.id {
		h.stdoutMu.Unlock()
		h.modalMu.Unlock()
		h.stateMu.Unlock()
		return false
	}
	curState := HostState(h.state.Load())
	canRestore := curState == StateModalOpen ||
		(allowRestarting && curState == StateRestarting && curGenNum == ms.openGen && h.modalAltScreen)
	if !canRestore {
		if h.activeModal == ms {
			h.activeModal = nil
		}
		h.stdoutMu.Unlock()
		h.modalMu.Unlock()
		h.stateMu.Unlock()
		return false
	}
	if h.activeModal == ms {
		h.activeModal = nil
	}
	if h.filter != nil {
		h.filter.DiscardPendingModalCSI()
	}
	if exiting {
		wasAlt := h.modalAltScreen
		h.exitModalAltScreenLocked()
		if wasAlt {
			h.flushModalExitVTPlainLocked(ms)
		}
		h.stdoutMu.Unlock()
		h.modalMu.Unlock()
		h.stateMu.Unlock()
		return false
	}
	h.modalAltScreen = false
	vtBytes, scr, _ := h.vt.SnapshotVTAndSetState(&h.state, StatePassThrough)
	_, _ = h.writeStdoutLocked(formatVTRestoreBytes(vtBytes, scr))
	h.stdoutMu.Unlock()
	h.modalMu.Unlock()
	h.stateMu.Unlock()

	ws := h.queryWinsize()
	h.stateMu.Lock()
	pid := h.genPID
	curGen := h.curGen
	h.stateMu.Unlock()

	h.ptmxMu.Lock()
	if h.ptmx != nil {
		_ = h.cfg.SetWinsize(h.ptmx, ws)
	}
	h.ptmxMu.Unlock()

	if pid > 0 && curGen != nil {
		select {
		case <-curGen.waitDone:
		default:
			if err := syscall.Kill(-pid, syscall.SIGWINCH); err != nil {
				_ = syscall.Kill(pid, syscall.SIGWINCH)
			}
		}
	}
	return true
}

func (h *Host) closeActiveModal() {
	h.modalMu.Lock()
	ms := h.activeModal
	h.modalMu.Unlock()
	if ms != nil {
		ms.cancel()
		<-ms.done
	}
	h.modalWG.Wait()
}

func (h *Host) writePTY(p []byte) {
	if len(p) == 0 {
		return
	}
	h.ptmxMu.Lock()
	f := h.ptmx
	h.ptmxMu.Unlock()
	if f != nil {
		_, _ = f.Write(p)
	}
}

func (h *Host) writeStdout(p []byte) (int, error) {
	h.stdoutMu.Lock()
	defer h.stdoutMu.Unlock()
	return h.writeStdoutLocked(p)
}

func (h *Host) writeStdoutLocked(p []byte) (int, error) {
	n, err := h.stdout.Write(p)
	if err != nil && h.stdoutIsTTY && (errors.Is(err, syscall.EIO) || errors.Is(err, syscall.EPIPE)) {
		h.outerDisconnected.Store(true)
	}
	return n, err
}

func (h *Host) initTermios() {
	h.termMu.Lock()
	defer h.termMu.Unlock()
	h.stdinIsTTY = h.cfg.IsTerminal(int(h.stdin.Fd()))   // #nosec G115 -- stdio/PTY fd fits in int
	h.stdoutIsTTY = h.cfg.IsTerminal(int(h.stdout.Fd())) // #nosec G115 -- stdio/PTY fd fits in int
	if !h.stdinIsTTY {
		return
	}
	st, err := h.cfg.MakeRaw(int(h.stdin.Fd())) // #nosec G115 -- stdio/PTY fd fits in int
	if err == nil && st != nil {
		h.origTermState = st
		h.rawActive = true
	}
}

func (h *Host) ensureRaw() {
	h.termMu.Lock()
	defer h.termMu.Unlock()
	if !h.stdinIsTTY || h.rawActive {
		return
	}
	st, err := h.cfg.MakeRaw(int(h.stdin.Fd())) // #nosec G115 -- stdio/PTY fd fits in int
	if err == nil && st != nil {
		if h.origTermState == nil {
			h.origTermState = st
		}
		h.rawActive = true
	}
}

func (h *Host) restoreTerm() {
	h.termMu.Lock()
	defer h.termMu.Unlock()
	if !h.rawActive || h.origTermState == nil {
		return
	}
	_ = h.cfg.RestoreTerm(int(h.stdin.Fd()), h.origTermState) // #nosec G115 -- stdio/PTY fd fits in int
	h.rawActive = false
}

func (h *Host) isRawTTY() bool {
	h.termMu.Lock()
	defer h.termMu.Unlock()
	return h.stdinIsTTY && h.rawActive && h.stdin != nil
}

func (h *Host) childPTYEchoEnabled() bool {
	h.ptmxMu.Lock()
	f := h.ptmx
	h.ptmxMu.Unlock()
	if f == nil {
		return false
	}
	rc, err := f.SyscallConn()
	if err != nil {
		return false
	}
	var echo bool
	_ = rc.Control(func(fd uintptr) {
		if fd <= math.MaxInt {
			echo = ptyEchoEnabled(int(fd))
		}
	})
	return echo
}

func (h *Host) queryWinsize() *pty.Winsize {
	ws, err := h.cfg.GetWinsize(h.stdin)
	if err != nil || ws == nil || ws.Cols == 0 || ws.Rows == 0 {
		ws, err = h.cfg.GetWinsize(h.stdout)
	}
	if err != nil || ws == nil || ws.Cols == 0 || ws.Rows == 0 {
		return &pty.Winsize{Cols: 80, Rows: 24}
	}
	return ws
}

func (h *Host) startSignals() (<-chan os.Signal, chan os.Signal, func()) {
	if h.cfg.SignalCh != nil {
		return h.cfg.SignalCh, nil, func() {}
	}
	ch := make(chan os.Signal, 16)
	signal.Notify(ch, syscall.SIGWINCH, syscall.SIGTSTP, syscall.SIGCONT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT)
	return ch, ch, func() { signal.Stop(ch) }
}

func (h *Host) signalLoop(ctx context.Context, sigCh <-chan os.Signal, rawSigCh chan os.Signal) {
	for {
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case s, ok := <-sigCh:
			if !ok || ctx.Err() != nil {
				return
			}
			switch s {
			case syscall.SIGWINCH:
				h.handleWinch()
			case syscall.SIGTSTP:
				h.restoreTerm()
				if rawSigCh != nil {
					signal.Reset(syscall.SIGTSTP)
					_ = syscall.Kill(os.Getpid(), syscall.SIGTSTP)
				}
			case syscall.SIGCONT:
				if rawSigCh != nil {
					signal.Notify(rawSigCh, syscall.SIGTSTP)
				}
				h.ensureRaw()
				h.handleWinch()
				h.emitOuter7577(false)
			case syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT:
				sig := syscall.SIGTERM
				if typed, ok2 := s.(syscall.Signal); ok2 {
					sig = typed
				}
				h.termSignalReceived.Store(true)
				h.termSignal.CompareAndSwap(0, int32(sig))
				h.stateMu.Lock()
				h.hostExiting = true
				cur := h.curGen
				lifeCancel := h.hostLifeCancel
				h.stateMu.Unlock()
				if lifeCancel != nil {
					lifeCancel()
				}
				if cur != nil {
					h.terminateGen(cur, sig)
					go func(target *genHandle) {
						select {
						case <-target.waitDone:
						case <-ctx.Done():
						case <-time.After(h.cfg.GraceTimeout):
							h.termEscalated.Store(true)
							h.terminateGen(target, syscall.SIGKILL)
						}
					}(cur)
				}
			}
		}
	}
}

func (h *Host) handleWinch() {
	ws := h.queryWinsize()
	h.ptmxMu.Lock()
	if h.ptmx != nil {
		_ = h.cfg.SetWinsize(h.ptmx, ws)
	}
	h.ptmxMu.Unlock()

	_ = h.vt.Resize(ws.Cols, ws.Rows)

	h.modalMu.Lock()
	ms := h.activeModal
	h.modalMu.Unlock()
	if ms != nil {
		sz := [2]int{int(ws.Cols), int(ws.Rows)}
		for range 2 {
			select {
			case ms.resizeCh <- sz:
				return
			default:
				select {
				case <-ms.resizeCh:
				default:
				}
			}
		}
	}
}

// reapUnpublishedGen terminates and reaps a freshly spawned generation whose
// waitGeneration pump has not been started (so nextGen.waitDone will never be
// closed by a pump). Closing ptmx first avoids child output backpressure while
// Waiting directly on nextGen.cmd.
func (h *Host) reapUnpublishedGen(gen *genHandle, sig syscall.Signal) {
	if gen == nil {
		return
	}
	if gen.ptmx != nil {
		_ = gen.ptmx.Close()
	}
	reapDone := make(chan struct{})
	go func() {
		defer close(reapDone)
		if gen.cmd != nil {
			_ = gen.cmd.Wait()
		}
	}()
	h.terminateGen(gen, sig)
	select {
	case <-reapDone:
	case <-time.After(h.cfg.GraceTimeout):
		h.terminateGen(gen, syscall.SIGKILL)
		<-reapDone
	}
}

func (h *Host) terminateGen(gen *genHandle, sig syscall.Signal) {
	if gen == nil || gen.pid <= 0 {
		return
	}
	// creack/pty Setsid=true makes gen.pid a session & process group leader.
	if err := syscall.Kill(-gen.pid, sig); err != nil {
		_ = syscall.Kill(gen.pid, sig)
	}
}

func (h *Host) recordGeneration(gen *genHandle) {
	if !h.cfg.Diagnose || gen == nil || !gen.recorded.CompareAndSwap(false, true) {
		return
	}
	gen.exitMu.Lock()
	exitCode := gen.exitCode
	sigName := gen.signal
	rt := gen.runtime
	gen.exitMu.Unlock()

	var tail string
	var truncated int64
	if gen.ring != nil {
		tail, truncated = gen.ring.Result()
	}

	var denials []diag.Denial
	var traceReason string
	if h.cfg.DiagnoseTrace {
		traceReason, denials, _ = diag.CollectDenials(gen.pid, 30*time.Second)
	}

	rec := diag.BuildGeneration(diag.GenerationInput{
		Generation:       gen.num,
		PID:              gen.pid,
		Argv:             gen.spec.DiagPre.Argv,
		Env:              gen.spec.DiagPre.Env,
		Sandbox:          gen.spec.DiagPre.Sandbox,
		ExitCode:         exitCode,
		Signal:           sigName,
		Runtime:          rt,
		OutputTail:       tail,
		StderrTruncated:  truncated,
		HomeDir:          h.cfg.HomeDir,
		Denials:          denials,
		TraceUnavailable: traceReason,
	})

	h.stateMu.Lock()
	h.generations = append(h.generations, rec)
	h.stateMu.Unlock()
}

func (h *Host) writeDiagnoseReport(finalGen *genHandle) {
	h.stateMu.Lock()
	gens := slices.Clone(h.generations)
	h.stateMu.Unlock()

	if len(gens) == 0 || finalGen == nil {
		return
	}
	last := gens[len(gens)-1]
	report := diag.Pre(finalGen.spec.DiagPre)
	report = diag.Post(report, diag.PostInput{
		ExitCode:        last.ExitCode,
		Signal:          last.Signal,
		Runtime:         last.Runtime,
		StderrTail:      last.OutputTail,
		StderrTruncated: int64(last.StderrTruncated),
		HomeDir:         h.cfg.HomeDir,
	})
	report.Generations = gens
	for _, g := range gens {
		report.Denials = append(report.Denials, g.Denials...)
		if report.TraceUnavailable == "" && g.TraceUnavailable != "" {
			report.TraceUnavailable = g.TraceUnavailable
		}
	}

	body := diag.Markdown(report)
	w := &diag.Writer{CacheDir: fsutil.DiagnoseDir(h.cfg.HomeDir)}
	path, werr := w.Write(body, h.stderr)

	fmt.Fprint(h.stderr, diag.Summary(report))
	if werr == nil {
		fmt.Fprintf(h.stderr, "\nfull report: %s\n", path)
		fmt.Fprintln(h.stderr, "please review the file before sharing — secret values are redacted, but paths and argv are not.")
	}
}

func (h *Host) buildLiveDiagnoseMarkdown(_ context.Context) (string, error) {
	h.stateMu.Lock()
	curGen := h.curGen
	activeSpec := h.activeSpec
	priorGens := slices.Clone(h.generations)
	h.stateMu.Unlock()

	if activeSpec == nil && curGen != nil {
		activeSpec = curGen.spec
	}
	if activeSpec == nil {
		return "", errors.New("sessionhost: no active generation for diagnose")
	}

	var tail string
	var truncated int64
	var runtimeDur time.Duration
	var pid int
	var genNum int
	if curGen != nil {
		pid = curGen.pid
		genNum = curGen.num
		runtimeDur = h.now().Sub(curGen.started)
		if curGen.ring != nil {
			tail, truncated = curGen.ring.Snapshot()
		}
	}

	report := diag.Pre(activeSpec.DiagPre)
	report = diag.Post(report, diag.PostInput{
		ExitCode:        0,
		Runtime:         runtimeDur,
		StderrTail:      tail,
		StderrTruncated: truncated,
		HomeDir:         h.cfg.HomeDir,
	})

	if len(priorGens) > 0 {
		curRec := diag.BuildGeneration(diag.GenerationInput{
			Generation:      genNum,
			PID:             pid,
			Argv:            activeSpec.DiagPre.Argv,
			Env:             activeSpec.DiagPre.Env,
			Sandbox:         activeSpec.DiagPre.Sandbox,
			Runtime:         runtimeDur,
			OutputTail:      tail,
			StderrTruncated: truncated,
			HomeDir:         h.cfg.HomeDir,
		})
		gens := make([]diag.GenerationReport, 0, len(priorGens))
		gens = append(gens, priorGens...)
		gens = append(gens, curRec)
		report.Generations = gens
		for _, g := range priorGens {
			report.Denials = append(report.Denials, g.Denials...)
			if report.TraceUnavailable == "" && g.TraceUnavailable != "" {
				report.TraceUnavailable = g.TraceUnavailable
			}
		}
	}

	return diag.Markdown(report), nil
}

func hasAltScreenEnter(b []byte) bool {
	return bytes.Contains(b, []byte("\x1b[?1049h")) ||
		bytes.Contains(b, []byte("\x1b[?1047h")) ||
		bytes.Contains(b, []byte("\x1b[?47h"))
}

func envIntDefault(name string, def int) int {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

func injectOrReplaceEnv(env []string, key, val string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env))
	for _, e := range env {
		if !strings.HasPrefix(e, prefix) {
			out = append(out, e)
		}
	}
	return append(out, prefix+val)
}

func envSliceToMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, e := range env {
		if k, v, ok := strings.Cut(e, "="); ok {
			m[k] = v
		}
	}
	return m
}

func extractExitStatus(err error) (int, string) {
	if err == nil {
		return 0, ""
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok {
			if ws.Signaled() {
				sig := ws.Signal()
				return 128 + int(sig), sig.String()
			}
			return ws.ExitStatus(), ""
		}
		return exitErr.ExitCode(), ""
	}
	return 1, ""
}

// outputRing retains the last lineLimit lines / byteLimit bytes of sanitized
// child output for --diagnose without unbounded memory growth.
type outputRing struct {
	mu        sync.Mutex
	lineLimit int
	byteLimit int64
	lines     []string
	curLine   strings.Builder
	truncated int64
}

func newOutputRing(lineLimit int, byteLimit int64) *outputRing {
	return &outputRing{
		lineLimit: lineLimit,
		byteLimit: byteLimit,
	}
}

func (r *outputRing) Write(p []byte) {
	if len(p) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, b := range p {
		r.curLine.WriteByte(b)
		if b == '\n' {
			r.pushLine(r.curLine.String())
			r.curLine.Reset()
		}
	}
	r.enforceLimits()
}

func (r *outputRing) pushLine(line string) {
	r.lines = append(r.lines, line)
	if r.lineLimit > 0 && len(r.lines) > r.lineLimit {
		r.truncated += int64(len(r.lines[0]))
		r.lines = r.lines[1:]
	}
}

func (r *outputRing) enforceLimits() {
	if r.byteLimit <= 0 {
		return
	}
	var total int64
	for _, l := range r.lines {
		total += int64(len(l))
	}
	total += int64(r.curLine.Len())
	for total > r.byteLimit && len(r.lines) > 0 {
		if len(r.lines) == 1 && r.curLine.Len() == 0 {
			drop := int(total - r.byteLimit)
			r.truncated += int64(drop)
			r.lines[0] = r.lines[0][drop:]
			total = r.byteLimit
			break
		}
		r.truncated += int64(len(r.lines[0]))
		total -= int64(len(r.lines[0]))
		r.lines = r.lines[1:]
	}
	if total > r.byteLimit && len(r.lines) == 0 && int64(r.curLine.Len()) > r.byteLimit {
		s := r.curLine.String()
		drop := len(s) - int(r.byteLimit)
		r.truncated += int64(drop)
		r.curLine.Reset()
		r.curLine.WriteString(s[drop:])
	}
}

func (r *outputRing) Snapshot() (string, int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	for _, l := range r.lines {
		b.WriteString(l)
	}
	if r.curLine.Len() > 0 {
		b.WriteString(r.curLine.String())
	}
	tail := b.String()
	if r.truncated > 0 {
		tail = "[…output truncated, " + strconv.FormatInt(r.truncated, 10) + " bytes dropped…]\n" + tail
	}
	return tail, r.truncated
}

func (r *outputRing) Result() (string, int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.curLine.Len() > 0 {
		r.pushLine(r.curLine.String())
		r.curLine.Reset()
		r.enforceLimits()
	}
	tail := strings.Join(r.lines, "")
	if r.truncated > 0 {
		tail = "[…output truncated, " + strconv.FormatInt(r.truncated, 10) + " bytes dropped…]\n" + tail
	}
	return tail, r.truncated
}

package sessionhost

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
)

type hostController struct {
	host *Host
}

func (c *hostController) Inspect(ctx context.Context) (sessionctl.InspectResponse, error) {
	return c.host.InspectControl(ctx)
}

func (c *hostController) Stage(ctx context.Context, req sessionctl.StageRequest) (sessionctl.StageResponse, error) {
	return c.host.StageControl(ctx, req)
}

func (c *hostController) Apply(
	ctx context.Context,
	cs *session.ChangeSet,
	expectedHash string,
	verifyHMAC func(effective session.ChangeSet) error,
) (sessionctl.ApplyResponse, error) {
	return c.host.ApplyControl(ctx, cs, expectedHash, verifyHMAC)
}

func (c *hostController) Discard(ctx context.Context) (sessionctl.DiscardResponse, error) {
	return c.host.DiscardControl(ctx)
}

func (c *hostController) OpenModal(ctx context.Context, req sessionctl.OpenModalRequest) (sessionctl.OpenModalResponse, error) {
	return c.host.OpenModalControl(ctx, req)
}

func (h *Host) startControlServer() error {
	if h.cfg.StateDir == "" {
		return nil
	}
	h.stateMu.Lock()
	meta := h.buildMetaLocked()
	h.stateMu.Unlock()

	srv, err := sessionctl.NewServer(sessionctl.ServerConfig{
		StateDir:    h.cfg.StateDir,
		PID:         h.hostPID,
		InitialMeta: meta,
		Controller:  &hostController{host: h},
	})
	if err != nil {
		return err
	}
	if err := srv.Start(); err != nil {
		return err
	}
	h.stateMu.Lock()
	h.ctlSrv = srv
	h.stateMu.Unlock()
	return nil
}

func (h *Host) closeControlServer() {
	h.stateMu.Lock()
	srv := h.ctlSrv
	h.stateMu.Unlock()
	if srv != nil {
		_ = srv.Close()
	}
}

func (h *Host) buildMetaLocked() sessionctl.Meta {
	st := h.sessionState
	var sock string
	if h.cfg.StateDir != "" {
		sock = sessionctl.SocketPath(h.cfg.StateDir, h.hostPID)
	}
	var convStore string
	if h.activeSpec != nil {
		convStore = h.activeSpec.ConversationStore
	}
	return sessionctl.Meta{
		SchemaVersion:     sessionctl.SchemaVersion,
		PID:               h.hostPID,
		AideSessionID:     st.AideSessionID,
		Socket:            sock,
		CWD:               st.CWD,
		ProjectRoot:       st.ProjectRoot,
		Profile:           st.Profile,
		Harness:           st.Harness,
		HarnessSessionID:  st.HarnessSessionID,
		ConversationStore: convStore,
		TTY:               h.ttyPath,
		Panes:             h.cfg.Panes,
	}
}

func (h *Host) syncControlMeta() {
	h.stateMu.Lock()
	h.metaSeq++
	seq := h.metaSeq
	meta := h.buildMetaLocked()
	srv := h.ctlSrv
	h.stateMu.Unlock()

	if srv == nil {
		return
	}
	h.metaMu.Lock()
	defer h.metaMu.Unlock()
	if seq < h.lastMetaSeq {
		return
	}
	h.lastMetaSeq = seq
	_ = srv.UpdateMeta(func(m *sessionctl.Meta) {
		m.AideSessionID = meta.AideSessionID
		m.CWD = meta.CWD
		m.ProjectRoot = meta.ProjectRoot
		m.Profile = meta.Profile
		m.Harness = meta.Harness
		m.HarnessSessionID = meta.HarnessSessionID
		m.ConversationStore = meta.ConversationStore
		if meta.TTY != "" {
			m.TTY = meta.TTY
		}
		m.Panes = meta.Panes
	})
}

func hostStateName(s HostState) string {
	switch s {
	case StatePassThrough:
		return "passthrough"
	case StateModalOpen:
		return "modal_open"
	case StateRestarting:
		return "restarting"
	default:
		return "unknown"
	}
}

// InspectControl builds the secret-free GET /v1/inspect response for this host.
func (h *Host) InspectControl(ctx context.Context) (sessionctl.InspectResponse, error) {
	h.syncTrackedSessionID(false)

	h.stateMu.Lock()
	st := h.sessionState.Clone()
	var staged *session.ChangeSet
	var stagedHash string
	if h.stagedChangeSet != nil {
		cp := *h.stagedChangeSet
		staged = &cp
		stagedHash = cp.Hash()
	}
	gen := h.genNum
	childPID := h.genPID
	var genStarted time.Time
	if h.curGen != nil {
		genStarted = h.curGen.started
	}
	meta := h.buildMetaLocked()
	srv := h.ctlSrv
	h.stateMu.Unlock()

	if srv != nil {
		srvMeta := srv.Meta()
		if srvMeta.StartTime > 0 {
			meta.StartTime = srvMeta.StartTime
		}
	}

	hostState := hostStateName(HostState(h.state.Load()))
	if h.cfg.BuildInspect != nil {
		resp, err := h.cfg.BuildInspect(ctx, st, staged, gen, childPID, hostState, meta)
		if err != nil {
			return sessionctl.InspectResponse{}, err
		}
		if resp != nil {
			resp.SchemaVersion = sessionctl.SchemaVersion
			if resp.Effective.Generation == 0 {
				resp.Effective.Generation = gen
			}
			if resp.Effective.StartTime.IsZero() {
				if !genStarted.IsZero() {
					resp.Effective.StartTime = genStarted.UTC()
				} else if meta.StartTime > 0 {
					resp.Effective.StartTime = sessionctl.TimeFromStartTimestamp(meta.StartTime)
				}
			}
			return *resp, nil
		}
	}

	fb := sessionctl.BuildFallbackInspect(st, staged, stagedHash, gen, childPID, hostState, meta, false)
	if fb.Effective.Generation == 0 {
		fb.Effective.Generation = gen
	}
	if fb.Effective.StartTime.IsZero() {
		if !genStarted.IsZero() {
			fb.Effective.StartTime = genStarted.UTC()
		} else if meta.StartTime > 0 {
			fb.Effective.StartTime = sessionctl.TimeFromStartTimestamp(meta.StartTime)
		}
	}
	return fb, nil
}

// StageControl validates and stages req.ChangeSet without restarting the child,
// emits OSC 7501 blocked, and optionally opens the modal on the host's runCtx.
func (h *Host) StageControl(ctx context.Context, req sessionctl.StageRequest) (sessionctl.StageResponse, error) {
	if req.ChangeSet.IsEmpty() {
		return sessionctl.StageResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusBadRequest,
			Code:       "empty_changeset",
			Message:    "change_set must not be empty",
		}
	}
	if err := req.ChangeSet.Validate(); err != nil {
		return sessionctl.StageResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusBadRequest,
			Code:       "invalid_changeset",
			Message:    err.Error(),
		}
	}

	h.stateMu.Lock()
	exiting := h.hostExiting
	restarting := h.isRestartInFlightLocked()
	profile := h.sessionState.Profile
	h.stateMu.Unlock()
	if exiting {
		return sessionctl.StageResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusConflict,
			Code:       "host_exiting",
			Message:    errHostExiting.Error(),
		}
	}
	if restarting {
		return sessionctl.StageResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusConflict,
			Code:       "restarting",
			Message:    errHostRestarting.Error(),
		}
	}

	if h.cfg.ValidateChangeSet != nil {
		if err := h.cfg.ValidateChangeSet(ctx, profile, req.ChangeSet); err != nil {
			var apiErr *sessionctl.APIError
			if errors.As(err, &apiErr) {
				return sessionctl.StageResponse{}, err
			}
			return sessionctl.StageResponse{}, &sessionctl.APIError{
				StatusCode: http.StatusUnprocessableEntity,
				Code:       "validation_failed",
				Message:    err.Error(),
			}
		}
	}

	if err := h.Stage(req.ChangeSet); err != nil {
		switch {
		case errors.Is(err, errHostRestarting):
			return sessionctl.StageResponse{}, &sessionctl.APIError{
				StatusCode: http.StatusConflict,
				Code:       "restarting",
				Message:    err.Error(),
			}
		case errors.Is(err, errHostExiting):
			return sessionctl.StageResponse{}, &sessionctl.APIError{
				StatusCode: http.StatusConflict,
				Code:       "host_exiting",
				Message:    err.Error(),
			}
		default:
			return sessionctl.StageResponse{}, &sessionctl.APIError{
				StatusCode: http.StatusBadRequest,
				Code:       "invalid_changeset",
				Message:    err.Error(),
			}
		}
	}

	modalOpened := false
	if req.OpenModal {
		modalOpened = h.OpenModal()
	}

	return sessionctl.StageResponse{
		SchemaVersion: sessionctl.SchemaVersion,
		PID:           h.hostPID,
		Staged:        req.ChangeSet,
		ChangeSetHash: req.ChangeSet.Hash(),
		ModalOpened:   modalOpened,
	}, nil
}

// ApplyControl resolves the target ChangeSet (explicit, staged, or empty),
// verifies HMAC authentication BEFORE checking exiting/hash/policy state,
// and executes validated restart.
func (h *Host) ApplyControl(
	ctx context.Context,
	cs *session.ChangeSet,
	expectedHash string,
	verifyHMAC func(effective session.ChangeSet) error,
) (sessionctl.ApplyResponse, error) {
	quiet := cs != nil && cs.Quiet
	hasExplicit := cs != nil && !cs.IsEmpty()

	h.stateMu.Lock()
	var target session.ChangeSet
	if hasExplicit {
		target = *cs
	} else if h.stagedChangeSet != nil {
		target = *h.stagedChangeSet
	}
	h.stateMu.Unlock()

	if verifyHMAC != nil {
		if err := verifyHMAC(target); err != nil {
			return sessionctl.ApplyResponse{}, err
		}
	}

	h.stateMu.Lock()
	exiting := h.hostExiting
	restarting := h.isRestartInFlightLocked()
	var curTarget session.ChangeSet
	var curStagedHash string
	hasStaged := h.stagedChangeSet != nil && !h.stagedChangeSet.IsEmpty()
	if h.stagedChangeSet != nil {
		curStagedHash = h.stagedChangeSet.Hash()
	} else {
		curStagedHash = (session.ChangeSet{}).Hash()
	}
	if hasExplicit {
		curTarget = *cs
	} else if h.stagedChangeSet != nil {
		curTarget = *h.stagedChangeSet
	}
	h.stateMu.Unlock()

	if exiting {
		return sessionctl.ApplyResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusConflict,
			Code:       "host_exiting",
			Message:    "session host is exiting",
		}
	}
	if restarting {
		return sessionctl.ApplyResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusConflict,
			Code:       "restarting",
			Message:    errHostRestarting.Error(),
		}
	}

	expectedStagedHash := sessionctl.ExpectedStagedHashFromContext(ctx)
	targetHash := curTarget.Hash()
	if expectedStagedHash != "" && expectedStagedHash != curStagedHash {
		return sessionctl.ApplyResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusConflict,
			Code:       "hash_mismatch",
			Message:    "staged changes were modified after inspection; re-inspect and confirm again",
		}
	}
	if verifyHMAC == nil && !hasExplicit && expectedHash == "" && expectedStagedHash == "" && hasStaged {
		return sessionctl.ApplyResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusConflict,
			Code:       "hash_mismatch",
			Message:    "change_set_hash is required to apply staged changes",
		}
	}
	if (!hasExplicit && targetHash != target.Hash()) || (expectedHash != "" && expectedHash != targetHash) {
		return sessionctl.ApplyResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusConflict,
			Code:       "hash_mismatch",
			Message:    "change_set_hash does not match target change set",
		}
	}

	if !curTarget.IsEmpty() {
		if err := curTarget.Validate(); err != nil {
			return sessionctl.ApplyResponse{}, &sessionctl.APIError{
				StatusCode: http.StatusBadRequest,
				Code:       "invalid_changeset",
				Message:    err.Error(),
			}
		}
	}
	if ctx.Err() != nil {
		return sessionctl.ApplyResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusRequestTimeout,
			Code:       "cancelled",
			Message:    ctx.Err().Error(),
		}
	}

	// Atomically claim the in-flight restart slot under stateMu before entering
	// requestRestart so concurrent ApplyControl / StageControl calls get 409 Conflict.
	h.stateMu.Lock()
	if h.hostExiting || h.curGen == nil {
		h.stateMu.Unlock()
		return sessionctl.ApplyResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusConflict,
			Code:       "host_exiting",
			Message:    "session host is exiting",
		}
	}
	if h.isRestartInFlightLocked() {
		h.stateMu.Unlock()
		return sessionctl.ApplyResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusConflict,
			Code:       "restarting",
			Message:    errHostRestarting.Error(),
		}
	}
	if !hasExplicit {
		var latest session.ChangeSet
		if h.stagedChangeSet != nil {
			latest = *h.stagedChangeSet
		}
		if latest.Hash() != targetHash {
			h.stateMu.Unlock()
			return sessionctl.ApplyResponse{}, &sessionctl.APIError{
				StatusCode: http.StatusConflict,
				Code:       "hash_mismatch",
				Message:    "change_set_hash does not match target change set",
			}
		}
	}
	expectedGen := h.genNum
	h.restartPreparing = true
	h.stateMu.Unlock()

	restartCtx := h.hostContext()
	if restartCtx == nil {
		restartCtx = context.WithoutCancel(ctx)
	}
	var csPtr *session.ChangeSet
	if !curTarget.IsEmpty() || quiet || curTarget.Quiet {
		cp := curTarget
		cp.Quiet = cp.Quiet || quiet
		csPtr = &cp
	}
	stale, err := h.requestRestart(restartCtx, csPtr, expectedGen, nil, true)
	if stale {
		return sessionctl.ApplyResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusConflict,
			Code:       "restarting",
			Message:    errHostRestarting.Error(),
		}
	}
	if err != nil {
		if errors.Is(err, errHostRestarting) {
			return sessionctl.ApplyResponse{}, &sessionctl.APIError{
				StatusCode: http.StatusConflict,
				Code:       "restarting",
				Message:    err.Error(),
			}
		}
		msg := err.Error()
		if errors.Is(err, errHostExiting) || strings.Contains(msg, "already exiting") || strings.Contains(msg, "no active child") {
			return sessionctl.ApplyResponse{}, &sessionctl.APIError{
				StatusCode: http.StatusConflict,
				Code:       "host_exiting",
				Message:    msg,
			}
		}
		return sessionctl.ApplyResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusUnprocessableEntity,
			Code:       "validation_failed",
			Message:    msg,
		}
	}

	h.stateMu.Lock()
	gen := h.genNum
	childPID := h.genPID
	st := h.sessionState.Clone()
	h.stateMu.Unlock()

	return sessionctl.ApplyResponse{
		SchemaVersion: sessionctl.SchemaVersion,
		PID:           h.hostPID,
		Generation:    gen,
		ChildPID:      childPID,
		ChangeSetHash: targetHash,
		State:         st,
	}, nil
}

// DiscardControl idempotently clears any staged ChangeSet and emits OSC 7501 clear.
func (h *Host) DiscardControl(_ context.Context) (sessionctl.DiscardResponse, error) {
	h.stateMu.Lock()
	wasStaged := h.stagedChangeSet != nil
	h.stagedChangeSet = nil
	h.stateMu.Unlock()

	h.EmitStageClear()
	h.EmitEPERMClear()

	return sessionctl.DiscardResponse{
		SchemaVersion: sessionctl.SchemaVersion,
		PID:           h.hostPID,
		Discarded:     wasStaged,
	}, nil
}

// OpenModalControl validates req and triggers opening the in-pane modal at the
// requested tab/section without requiring a staged ChangeSet.
func (h *Host) OpenModalControl(_ context.Context, req sessionctl.OpenModalRequest) (sessionctl.OpenModalResponse, error) {
	normTab, normSec, err := sessionctl.NormalizeModalTarget(req.Tab, req.Section)
	if err != nil {
		return sessionctl.OpenModalResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusBadRequest,
			Code:       "invalid_target",
			Message:    err.Error(),
		}
	}

	h.stateMu.Lock()
	exiting := h.hostExiting
	restarting := h.isRestartInFlightLocked()
	h.stateMu.Unlock()
	if exiting {
		return sessionctl.OpenModalResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusConflict,
			Code:       "host_exiting",
			Message:    errHostExiting.Error(),
		}
	}
	curState := HostState(h.state.Load())
	if restarting || curState == StateRestarting {
		return sessionctl.OpenModalResponse{}, &sessionctl.APIError{
			StatusCode: http.StatusConflict,
			Code:       "restarting",
			Message:    errHostRestarting.Error(),
		}
	}
	if curState == StateModalOpen {
		return sessionctl.OpenModalResponse{
			SchemaVersion: sessionctl.SchemaVersion,
			PID:           h.hostPID,
			Opened:        false,
			State:         hostStateName(curState),
			Tab:           normTab,
			Section:       normSec,
		}, nil
	}

	opened := h.openModalWithTarget(h.hostContext(), actionForModalTarget(normTab, normSec), normTab, normSec)
	return sessionctl.OpenModalResponse{
		SchemaVersion: sessionctl.SchemaVersion,
		PID:           h.hostPID,
		Opened:        opened,
		State:         hostStateName(HostState(h.state.Load())),
		Tab:           normTab,
		Section:       normSec,
	}, nil
}

func actionForModalTarget(tab, section string) HotkeyAction {
	switch tab {
	case "ask":
		return HotkeyAsk
	case "status":
		if section == "health" {
			return HotkeyDiagnostics
		}
		return HotkeyStatus
	case "permissions":
		switch section {
		case "capabilities":
			return HotkeyCapabilities
		case "paths":
			return HotkeySandbox
		}
	case "runtime":
		if section == "harnesses" {
			return HotkeyHarness
		}
		return HotkeyGateway
	}
	return HotkeyModal
}

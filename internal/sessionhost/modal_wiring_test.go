package sessionhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/jskswamy/aide/internal/diag"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
)

func TestHost_OpenModal_PopulatesLiveInspectAndDiagnoseWithoutRestart(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	ready := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		signaled := false
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				if !signaled && strings.Contains(outBuf.String(), "DIAG_LIVE_READY") {
					signaled = true
					close(ready)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	home := t.TempDir()
	stateDir := shortCtlDir(t)
	secretVal := "sk-super-secret-value-never-leak"

	var gotInspect *sessionctl.InspectResponse
	var gotHostPID int
	var gotStateDir string
	var gotDiagMD string
	var gotDiagErr error
	var gotValidateErr error
	var modalDone = make(chan struct{})

	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:  tty,
		OuterStdout: tty,
		Stderr:      io.Discard,
		HomeDir:     home,
		StateDir:    stateDir,
		HostPID:     7777,
		Diagnose:    false, // Must still capture outputRing for live Tab 3 'd' without restarting
		BuildInspect: func(_ context.Context, st session.State, staged *session.ChangeSet, gen, childPID int, hostState string, meta sessionctl.Meta) (*sessionctl.InspectResponse, error) {
			return &sessionctl.InspectResponse{
				SchemaVersion: sessionctl.SchemaVersion,
				Meta:          meta,
				Generation:    gen,
				ChildPID:      childPID,
				HostState:     hostState,
				State:         st,
				Staged:        staged,
				Effective: sessionctl.InspectPolicy{
					Profile:  st.Profile,
					EnvNames: []string{"API_KEY"},
				},
			}, nil
		},
		PrepareGeneration: func(_ context.Context, candidate session.State, cs *session.ChangeSet, _ int) (*GenerationSpec, error) {
			if cs != nil && cs.Gateway == "bad-gw" {
				return nil, errors.New("bad gateway bad-gw")
			}
			return &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", "true"},
				State:  candidate,
			}, nil
		},
		ModalRunner: &fakeModalRunner{
			run: func(ctx context.Context, req ModalRequest) (ModalResult, error) {
				defer close(modalDone)
				gotInspect = req.Inspect
				gotHostPID = req.HostPID
				gotStateDir = req.StateDir
				if req.BuildDiagnose != nil {
					gotDiagMD, gotDiagErr = req.BuildDiagnose(ctx)
				}
				if req.ValidateRestart != nil {
					gotValidateErr = req.ValidateRestart(ctx, &session.ChangeSet{Gateway: "bad-gw"})
				}
				return ModalResult{Outcome: ModalOutcomeClose}, nil
			},
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "printf 'DIAG_LIVE_READY\\n'; while IFS= read -r line; do [ \"$line\" = QUIT ] && exit 0; done"},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color", "API_KEY=" + secretVal},
			State:  testSessionState(t),
			DiagPre: diag.PreInput{
				AideVersion: "v-test",
				AgentBinary: "/bin/sh",
				Argv:        []string{"/bin/sh"},
				Env:         []string{"API_KEY=" + secretVal},
			},
		},
	})
	defer cleanup()

	<-ready
	_, _ = ptmx.Write([]byte{0x1D})
	<-modalDone

	if gotInspect == nil || gotInspect.Effective.Profile != "work" {
		t.Fatalf("expected live InspectResponse in ModalRequest, got %+v", gotInspect)
	}
	if gotHostPID != 7777 || gotStateDir != stateDir {
		t.Fatalf("got HostPID=%d StateDir=%q, want 7777 / %q", gotHostPID, gotStateDir, stateDir)
	}
	if gotDiagErr != nil {
		t.Fatalf("BuildDiagnose error: %v", gotDiagErr)
	}
	if !strings.Contains(gotDiagMD, "DIAG_LIVE_READY") {
		t.Fatalf("expected live output tail in diagnose report:\n%s", gotDiagMD)
	}
	if strings.Contains(gotDiagMD, secretVal) {
		t.Fatalf("diagnose report leaked secret value!")
	}
	if !strings.Contains(gotDiagMD, "API_KEY") {
		t.Fatalf("diagnose report missing redacted env key name API_KEY")
	}
	if gotValidateErr == nil || !strings.Contains(gotValidateErr.Error(), "bad gateway") {
		t.Fatalf("expected ValidateRestart error for bad-gw, got %v", gotValidateErr)
	}

	// Child must still be alive (zero restart) and exit cleanly on QUIT.
	_, _ = ptmx.Write([]byte("QUIT\n"))
	if runErr := <-errCh; runErr != nil {
		t.Fatalf("Host.Run error = %v", runErr)
	}
	cleanup()
}

func TestHost_OpenModal_BeforeRestartRollbackAndAfterRestartHooks(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
			}
			if rerr != nil {
				return
			}
		}
	}()

	waitForSubstr := func(sub string, count int) {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Count(outBuf.String(), sub) >= count {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for %q >= %d; out=%q", sub, count, outBuf.String())
	}

	var modalCount atomic.Int32
	var rollbackCount atomic.Int32
	var afterCount atomic.Int32
	var hostRef atomic.Pointer[Host]
	logFile := filepath.Join(t.TempDir(), "gens.log")

	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:  tty,
		OuterStdout: tty,
		Stderr:      io.Discard,
		HomeDir:     t.TempDir(),
		OnReady: func(h *Host) {
			hostRef.Store(h)
		},
		PrepareGeneration: func(_ context.Context, candidate session.State, cs *session.ChangeSet, gen int) (*GenerationSpec, error) {
			if cs != nil && cs.Gateway == "fail-prepare" {
				return nil, errors.New("prepare rejected")
			}
			script := fmt.Sprintf("echo GEN_%d >> %q; printf 'GEN_%d_READY\\n'; while IFS= read -r line; do [ \"$line\" = QUIT ] && exit 0; done", gen, logFile, gen)
			return &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", script},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  candidate,
			}, nil
		},
		ModalRunner: &fakeModalRunner{
			run: func(_ context.Context, _ ModalRequest) (ModalResult, error) {
				switch modalCount.Add(1) {
				case 1:
					// Case 1: RequestRestart fails -> BeforeRestart rollback must run, child stays on Gen 1.
					return ModalResult{
						Outcome:   ModalOutcomeRestart,
						ChangeSet: &session.ChangeSet{Gateway: "fail-prepare"},
						BeforeRestart: func(_ context.Context) (func(), error) {
							return func() { rollbackCount.Add(1) }, nil
						},
						AfterRestart: func(_ context.Context) error {
							afterCount.Add(1)
							return nil
						},
					}, nil
				case 2:
					// Case 2: ModalOutcomeOpenDashboard restores VT cleanly.
					return ModalResult{Outcome: ModalOutcomeOpenDashboard}, nil
				default:
					// Case 3: RequestRestart succeeds -> AfterRestart runs, Gen 2 starts.
					return ModalResult{
						Outcome:   ModalOutcomeRestart,
						ChangeSet: &session.ChangeSet{WithCaps: []string{"ssh"}},
						BeforeRestart: func(_ context.Context) (func(), error) {
							return func() { rollbackCount.Add(1) }, nil
						},
						AfterRestart: func(_ context.Context) error {
							afterCount.Add(1)
							return nil
						},
					}, nil
				}
			},
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", fmt.Sprintf("echo GEN_1 >> %q; printf 'GEN_1_READY\\n'; while IFS= read -r line; do [ \"$line\" = QUIT ] && exit 0; done", logFile)},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  testSessionState(t),
		},
	})
	defer cleanup()

	waitForSubstr("GEN_1_READY", 1)

	// 1. Trigger failing restart -> rollback runs, Gen 1 survives.
	_, _ = ptmx.Write([]byte{0x1D})
	deadline := time.Now().Add(3 * time.Second)
	for rollbackCount.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if rollbackCount.Load() != 1 || afterCount.Load() != 0 {
		t.Fatalf("expected rollback=1 after=0 on failed restart, got rollback=%d after=%d", rollbackCount.Load(), afterCount.Load())
	}
	waitForSubstr("\x1b[?1049l", 1)
	for h := hostRef.Load(); h != nil && HostState(h.state.Load()) != StatePassThrough; {
		time.Sleep(5 * time.Millisecond)
	}

	// 2. Trigger ModalOutcomeOpenDashboard -> restores VT cleanly.
	_, _ = ptmx.Write([]byte{0x1D})
	waitForSubstr("\x1b[?1049l", 2)
	for h := hostRef.Load(); h != nil && HostState(h.state.Load()) != StatePassThrough; {
		time.Sleep(5 * time.Millisecond)
	}

	// 3. Trigger succeeding restart -> Gen 2 spawns and AfterRestart runs.
	_, _ = ptmx.Write([]byte{0x1D})
	waitForSubstr("GEN_2_READY", 1)
	if got := strings.Count(outBuf.String(), "\x1b[?1049l"); got != 3 {
		t.Fatalf("expected exactly 3 alt-screen exits across 3 modal cycles, got %d", got)
	}
	if rollbackCount.Load() != 1 || afterCount.Load() != 1 {
		t.Fatalf("expected rollback=1 after=1 after successful restart, got rollback=%d after=%d", rollbackCount.Load(), afterCount.Load())
	}

	_, _ = ptmx.Write([]byte("QUIT\n"))
	if runErr := <-errCh; runErr != nil {
		t.Fatalf("Host.Run error = %v", runErr)
	}
	cleanup()
}

func TestHost_OpenModalRestartRace_Sweep(t *testing.T) {
	t.Parallel()

	const totalIters = 45
	const barrierIters = 30

	for iter := 0; iter < totalIters; iter++ {
		useBarrier := iter < barrierIters

		ptmx, tty, err := pty.Open()
		if err != nil {
			t.Fatalf("iter %d pty.Open: %v", iter, err)
		}
		_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

		var outBuf syncBuffer
		ready := make(chan struct{})
		drainDone := make(chan struct{})
		go func() {
			defer close(drainDone)
			tmp := make([]byte, 4096)
			signaled := false
			for {
				n, rerr := ptmx.Read(tmp)
				if n > 0 {
					_, _ = outBuf.Write(tmp[:n])
					if !signaled && strings.Contains(outBuf.String(), "RACE_GEN1_READY") {
						signaled = true
						close(ready)
					}
				}
				if rerr != nil {
					return
				}
			}
		}()

		var hostRef atomic.Pointer[Host]
		hostReady := make(chan struct{})
		modalStarted := make(chan struct{})
		applyInPrepare := make(chan struct{})
		var applySignalOnce atomic.Bool
		var beforeCount atomic.Int32
		var afterCount atomic.Int32
		var rollbackCount atomic.Int32
		modalJitter := time.Duration((iter%7)*120) * time.Microsecond
		prepJitter := time.Duration(((iter+3)%5)*150) * time.Microsecond

		errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
			OuterStdin:   tty,
			OuterStdout:  tty,
			Stderr:       io.Discard,
			HomeDir:      t.TempDir(),
			GraceTimeout: 100 * time.Millisecond,
			OnReady: func(h *Host) {
				hostRef.Store(h)
				close(hostReady)
			},
			PrepareGeneration: func(_ context.Context, candidate session.State, cs *session.ChangeSet, gen int) (*GenerationSpec, error) {
				if cs != nil && cs.Gateway == "gw-1" && applySignalOnce.CompareAndSwap(false, true) {
					close(applyInPrepare)
					if prepJitter > 0 {
						time.Sleep(prepJitter)
					}
				}
				script := fmt.Sprintf("trap 'exit 0' TERM; printf 'RACE_GEN%d_READY\\n'; while IFS= read -r line; do [ \"$line\" = QUIT ] && exit 0; done", gen)
				return &GenerationSpec{
					Binary: "/bin/sh",
					Args:   []string{"/bin/sh", "-c", script},
					Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
					State:  candidate,
				}, nil
			},
			ModalRunner: &fakeModalRunner{
				run: func(_ context.Context, _ ModalRequest) (ModalResult, error) {
					close(modalStarted)
					if useBarrier {
						<-applyInPrepare
					}
					if modalJitter > 0 {
						time.Sleep(modalJitter)
					}
					return ModalResult{
						Outcome:   ModalOutcomeRestart,
						ChangeSet: &session.ChangeSet{WithCaps: []string{"ssh"}},
						BeforeRestart: func(_ context.Context) (func(), error) {
							beforeCount.Add(1)
							return func() { rollbackCount.Add(1) }, nil
						},
						AfterRestart: func(_ context.Context) error {
							afterCount.Add(1)
							return nil
						},
					}, nil
				},
			},
			Initial: &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", "trap 'exit 0' TERM; printf 'RACE_GEN1_READY\\n'; while IFS= read -r line; do [ \"$line\" = QUIT ] && exit 0; done"},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  testSessionState(t),
			},
		})

		select {
		case <-ready:
		case <-time.After(5 * time.Second):
			cleanup()
			t.Fatalf("iter %d timeout waiting for RACE_GEN1_READY", iter)
		}
		select {
		case <-hostReady:
		case <-time.After(5 * time.Second):
			cleanup()
			t.Fatalf("iter %d timeout waiting for OnReady", iter)
		}

		h := hostRef.Load()
		_, _ = ptmx.Write([]byte{0x1D})
		select {
		case <-modalStarted:
		case <-time.After(5 * time.Second):
			cleanup()
			t.Fatalf("iter %d timeout waiting for modal start", iter)
		}

		type applyResult struct {
			resp sessionctl.ApplyResponse
			err  error
		}
		applyCh := make(chan applyResult, 1)
		go func() {
			if !useBarrier && prepJitter > 0 {
				time.Sleep(prepJitter)
			}
			resp, aerr := h.ApplyControl(context.Background(), &session.ChangeSet{Gateway: "gw-1"}, "", nil)
			applyCh <- applyResult{resp: resp, err: aerr}
		}()

		var res applyResult
		select {
		case res = <-applyCh:
		case <-time.After(5 * time.Second):
			cleanup()
			t.Fatalf("iter %d ABBA deadlock: ApplyControl timed out", iter)
		}
		// Wait for any in-flight modal goroutine to finish before checking counts.
		if res.err != nil {
			var apiErr *sessionctl.APIError
			if useBarrier || !errors.As(res.err, &apiErr) || apiErr.StatusCode != 409 || apiErr.Code != "restarting" {
				cleanup()
				t.Fatalf("iter %d ApplyControl err: %v", iter, res.err)
			}
		}

		h.modalWG.Wait()

		finalGen := h.CurrentGeneration()
		switch {
		case useBarrier:
			if res.resp.Generation != 2 || finalGen != 2 {
				cleanup()
				t.Fatalf("iter %d stale double-restart: applyGen=%d finalGen=%d, want both 2", iter, res.resp.Generation, finalGen)
			}
			if beforeCount.Load() != 0 || afterCount.Load() != 0 || rollbackCount.Load() != 0 {
				cleanup()
				t.Fatalf("iter %d stale modal hooks ran: before=%d after=%d rollback=%d", iter, beforeCount.Load(), afterCount.Load(), rollbackCount.Load())
			}
		case res.err != nil:
			// Modal won the race and rejected concurrent ApplyControl with 409 restarting.
			if finalGen != 2 || beforeCount.Load() != 1 || afterCount.Load() != 1 || rollbackCount.Load() != 0 {
				cleanup()
				t.Fatalf("iter %d modal-won race mismatch: finalGen=%d before=%d after=%d rollback=%d", iter, finalGen, beforeCount.Load(), afterCount.Load(), rollbackCount.Load())
			}
		default:
			if res.resp.Generation != finalGen || finalGen < 2 || finalGen > 3 {
				cleanup()
				t.Fatalf("iter %d unexpected generations: applyGen=%d finalGen=%d", iter, res.resp.Generation, finalGen)
			}
			if res.resp.Generation == 2 && (beforeCount.Load() != 0 || afterCount.Load() != 0) {
				cleanup()
				t.Fatalf("iter %d apply won gen=2 but stale modal hooks ran: before=%d after=%d", iter, beforeCount.Load(), afterCount.Load())
			}
			if res.resp.Generation == 3 && (beforeCount.Load() != 1 || afterCount.Load() != 1 || rollbackCount.Load() != 0) {
				cleanup()
				t.Fatalf("iter %d sequential gen=3 hook mismatch: before=%d after=%d rollback=%d", iter, beforeCount.Load(), afterCount.Load(), rollbackCount.Load())
			}
		}

		if gotState := HostState(h.state.Load()); gotState != StatePassThrough {
			cleanup()
			t.Fatalf("iter %d final HostState = %v, want StatePassThrough", iter, gotState)
		}

		_, _ = ptmx.Write([]byte("QUIT\n"))
		select {
		case runErr := <-errCh:
			if runErr != nil {
				cleanup()
				t.Fatalf("iter %d Host.Run err: %v", iter, runErr)
			}
		case <-time.After(5 * time.Second):
			cleanup()
			t.Fatalf("iter %d timeout waiting for Host.Run exit", iter)
		}
		cleanup()
	}
}

func TestHost_OpenModalRestartRace_NonRestartOutcomesVsApplyControl(t *testing.T) {
	t.Parallel()

	outcomes := []ModalOutcome{
		ModalOutcomeClose,
		ModalOutcomeOpenDashboard,
		ModalOutcomeForwardHotkey,
	}

	for _, outcome := range outcomes {
		for iter := 0; iter < 5; iter++ {
			ptmx, tty, err := pty.Open()
			if err != nil {
				t.Fatalf("pty.Open: %v", err)
			}
			_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

			var outBuf syncBuffer
			ready := make(chan struct{})
			drainDone := make(chan struct{})
			go func() {
				defer close(drainDone)
				tmp := make([]byte, 4096)
				signaled := false
				for {
					n, rerr := ptmx.Read(tmp)
					if n > 0 {
						_, _ = outBuf.Write(tmp[:n])
						if !signaled && strings.Contains(outBuf.String(), "NR_GEN1_READY") {
							signaled = true
							close(ready)
						}
					}
					if rerr != nil {
						return
					}
				}
			}()

			var hostRef atomic.Pointer[Host]
			hostReady := make(chan struct{})
			modalStarted := make(chan struct{})
			applyInPrepare := make(chan struct{})
			var once atomic.Bool

			errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
				OuterStdin:   tty,
				OuterStdout:  tty,
				Stderr:       io.Discard,
				HomeDir:      t.TempDir(),
				GraceTimeout: 100 * time.Millisecond,
				OnReady: func(h *Host) {
					hostRef.Store(h)
					close(hostReady)
				},
				PrepareGeneration: func(_ context.Context, candidate session.State, _ *session.ChangeSet, gen int) (*GenerationSpec, error) {
					if once.CompareAndSwap(false, true) {
						close(applyInPrepare)
					}
					script := fmt.Sprintf("trap 'exit 0' TERM; printf 'NR_GEN%d_READY\\n'; while IFS= read -r line; do [ \"$line\" = QUIT ] && exit 0; done", gen)
					return &GenerationSpec{
						Binary: "/bin/sh",
						Args:   []string{"/bin/sh", "-c", script},
						Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
						State:  candidate,
					}, nil
				},
				ModalRunner: &fakeModalRunner{
					run: func(_ context.Context, _ ModalRequest) (ModalResult, error) {
						close(modalStarted)
						<-applyInPrepare
						time.Sleep(time.Duration(iter*100) * time.Microsecond)
						res := ModalResult{Outcome: outcome}
						if outcome == ModalOutcomeForwardHotkey {
							res.ForwardBytes = []byte{0x1D}
						}
						return res, nil
					},
				},
				Initial: &GenerationSpec{
					Binary: "/bin/sh",
					Args:   []string{"/bin/sh", "-c", "trap 'exit 0' TERM; printf 'NR_GEN1_READY\\n'; while IFS= read -r line; do [ \"$line\" = QUIT ] && exit 0; done"},
					Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
					State:  testSessionState(t),
				},
			})

			<-ready
			<-hostReady
			h := hostRef.Load()

			_, _ = ptmx.Write([]byte{0x1D})
			<-modalStarted

			applyErrCh := make(chan error, 1)
			go func() {
				_, aerr := h.ApplyControl(context.Background(), &session.ChangeSet{Gateway: "gw-1"}, "", nil)
				applyErrCh <- aerr
			}()

			select {
			case aerr := <-applyErrCh:
				if aerr != nil {
					cleanup()
					t.Fatalf("outcome=%v iter=%d ApplyControl err: %v", outcome, iter, aerr)
				}
			case <-time.After(5 * time.Second):
				cleanup()
				t.Fatalf("outcome=%v iter=%d ApplyControl timed out", outcome, iter)
			}

			h.modalWG.Wait()
			if h.CurrentGeneration() != 2 || HostState(h.state.Load()) != StatePassThrough {
				cleanup()
				t.Fatalf("outcome=%v iter=%d unexpected gen=%d state=%v", outcome, iter, h.CurrentGeneration(), HostState(h.state.Load()))
			}

			_, _ = ptmx.Write([]byte("QUIT\n"))
			if runErr := <-errCh; runErr != nil {
				cleanup()
				t.Fatalf("outcome=%v iter=%d Host.Run err: %v", outcome, iter, runErr)
			}
			cleanup()
		}
	}
}

func TestHost_OpenModalRestartRace_ApplyFailsOpenModalProceeds(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	ready := make(chan struct{})
	gen2Ready := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		var r1, r2 bool
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				snap := outBuf.String()
				if !r1 && strings.Contains(snap, "AF_GEN1_READY") {
					r1 = true
					close(ready)
				}
				if !r2 && strings.Contains(snap, "AF_GEN2_READY") {
					r2 = true
					close(gen2Ready)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	var hostRef atomic.Pointer[Host]
	hostReady := make(chan struct{})
	modalStarted := make(chan struct{})
	applyInPrepare := make(chan struct{})
	modalExitedToRestart := make(chan struct{})
	var beforeCount atomic.Int32
	var afterCount atomic.Int32
	var rollbackCount atomic.Int32

	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       io.Discard,
		HomeDir:      t.TempDir(),
		GraceTimeout: 100 * time.Millisecond,
		OnReady: func(h *Host) {
			hostRef.Store(h)
			close(hostReady)
		},
		PrepareGeneration: func(_ context.Context, candidate session.State, cs *session.ChangeSet, gen int) (*GenerationSpec, error) {
			if cs != nil && cs.Gateway == "bad-gw" {
				close(applyInPrepare)
				// Wait briefly so openModal transitions StateModalOpen -> StateRestarting
				// and blocks on restartMu before ApplyControl fails PrepareGeneration.
				select {
				case <-modalExitedToRestart:
				case <-time.After(2 * time.Second):
				}
				time.Sleep(15 * time.Millisecond)
				return nil, errors.New("bad gateway")
			}
			script := fmt.Sprintf("trap 'exit 0' TERM; printf 'AF_GEN%d_READY\\n'; while IFS= read -r line; do [ \"$line\" = QUIT ] && exit 0; done", gen)
			return &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", script},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  candidate,
			}, nil
		},
		ModalRunner: &fakeModalRunner{
			run: func(_ context.Context, _ ModalRequest) (ModalResult, error) {
				close(modalStarted)
				<-applyInPrepare
				defer close(modalExitedToRestart)
				return ModalResult{
					Outcome:   ModalOutcomeRestart,
					ChangeSet: &session.ChangeSet{WithCaps: []string{"ssh"}},
					BeforeRestart: func(_ context.Context) (func(), error) {
						beforeCount.Add(1)
						return func() { rollbackCount.Add(1) }, nil
					},
					AfterRestart: func(_ context.Context) error {
						afterCount.Add(1)
						return nil
					},
				}, nil
			},
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "trap 'exit 0' TERM; printf 'AF_GEN1_READY\\n'; while IFS= read -r line; do [ \"$line\" = QUIT ] && exit 0; done"},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  testSessionState(t),
		},
	})
	defer cleanup()

	<-ready
	<-hostReady
	h := hostRef.Load()

	_, _ = ptmx.Write([]byte{0x1D})
	<-modalStarted

	applyErrCh := make(chan error, 1)
	go func() {
		_, aerr := h.ApplyControl(context.Background(), &session.ChangeSet{Gateway: "bad-gw"}, "", nil)
		applyErrCh <- aerr
	}()

	select {
	case aerr := <-applyErrCh:
		if aerr == nil || !strings.Contains(aerr.Error(), "bad gateway") {
			t.Fatalf("expected bad gateway error from ApplyControl, got %v", aerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ApplyControl timed out")
	}

	select {
	case <-gen2Ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for AF_GEN2_READY after ApplyControl failed")
	}

	h.modalWG.Wait()
	if h.CurrentGeneration() != 2 || HostState(h.state.Load()) != StatePassThrough {
		t.Fatalf("unexpected gen=%d state=%v", h.CurrentGeneration(), HostState(h.state.Load()))
	}
	if beforeCount.Load() != 1 || afterCount.Load() != 1 || rollbackCount.Load() != 0 {
		t.Fatalf("unexpected hook counts: before=%d after=%d rollback=%d", beforeCount.Load(), afterCount.Load(), rollbackCount.Load())
	}

	_, _ = ptmx.Write([]byte("QUIT\n"))
	if runErr := <-errCh; runErr != nil {
		t.Fatalf("Host.Run err: %v", runErr)
	}
	cleanup()
}

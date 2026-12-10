package sessionctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/session"
)

const (
	maxControlBodyBytes = 1 << 20 // 1 MiB
	serverCloseTimeout  = 500 * time.Millisecond
)

// Controller handles validated sessionctl API operations for a running host.
// Apply implementations MUST invoke verifyHMAC (when non-nil) before checking
// host_exiting, change_set_hash mismatches, or ChangeSet/policy validity so
// unauthenticated callers always receive 403 Forbidden.
type Controller interface {
	Inspect(ctx context.Context) (InspectResponse, error)
	Stage(ctx context.Context, req StageRequest) (StageResponse, error)
	Apply(ctx context.Context, cs *session.ChangeSet, expectedHash string, verifyHMAC func(effective session.ChangeSet) error) (ApplyResponse, error)
	Discard(ctx context.Context) (DiscardResponse, error)
}

// ModalOpener is an optional extension to Controller for opening the in-pane
// interactive modal targeting a specific tab and sub-section.
type ModalOpener interface {
	OpenModal(ctx context.Context, req OpenModalRequest) (OpenModalResponse, error)
}

// ServerConfig configures a per-instance sessionctl Unix HTTP server.
type ServerConfig struct {
	StateDir    string
	PID         int
	InitialMeta Meta
	Controller  Controller

	// Optional hooks for unit testing.
	Getuid       func() int
	ParentPID    func(int) (int, error)
	StartTime    func(int) (int64, error)
	CredFromConn func(net.Conn) (PeerCred, error)
	Now          func() time.Time
}

// Server serves GET /v1/inspect and POST /v1/{stage,apply,discard} over
// <stateDir>/ctl/<pid>/api.sock with kernel peer-PID ancestry rejection
// and ui-bridge.key HMAC verification on /v1/apply.
type Server struct {
	stateDir     string
	pid          int
	sockPath     string
	metaPath     string
	instanceDir  string
	ctrl         Controller
	hostUID      int
	parentLookup func(int) (int, error)
	startTimeFn  func(int) (int64, error)
	credFromConn func(net.Conn) (PeerCred, error)
	now          func() time.Time

	metaMu sync.Mutex
	meta   Meta
	closed bool

	ln      net.Listener
	httpSrv *http.Server
	serveWG sync.WaitGroup

	closeOnce sync.Once
	closeErr  error
}

type peerCredCtxKey struct{}

type peerCredResult struct {
	cred PeerCred
	err  error
}

// NewServer validates cfg and constructs a Server ready for Start().
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.StateDir == "" {
		return nil, errors.New("sessionctl: StateDir is required")
	}
	if cfg.PID <= 0 {
		return nil, fmt.Errorf("sessionctl: invalid PID %d", cfg.PID)
	}
	if cfg.Controller == nil {
		return nil, errors.New("sessionctl: Controller is required")
	}

	sockPath := SocketPath(cfg.StateDir, cfg.PID)
	if err := ValidateSocketPath(sockPath); err != nil {
		return nil, err
	}

	getuid := cfg.Getuid
	if getuid == nil {
		getuid = os.Getuid
	}
	parentLookup := cfg.ParentPID
	if parentLookup == nil {
		parentLookup = ParentPID
	}
	startTimeFn := cfg.StartTime
	if startTimeFn == nil {
		startTimeFn = ProcessStartTime
	}
	credFromConn := cfg.CredFromConn
	if credFromConn == nil {
		credFromConn = PeerCredFromConn
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	meta := cfg.InitialMeta
	meta.SchemaVersion = SchemaVersion
	meta.PID = cfg.PID
	meta.Socket = sockPath

	return &Server{
		stateDir:     cfg.StateDir,
		pid:          cfg.PID,
		sockPath:     sockPath,
		metaPath:     MetaPath(cfg.StateDir, cfg.PID),
		instanceDir:  InstanceDir(cfg.StateDir, cfg.PID),
		ctrl:         cfg.Controller,
		hostUID:      getuid(),
		parentLookup: parentLookup,
		startTimeFn:  startTimeFn,
		credFromConn: credFromConn,
		now:          nowFn,
		meta:         meta,
	}, nil
}

// Start ensures ui-bridge.key and 0700 control directories exist, binds api.sock
// with 0600 permissions, writes meta.json (0600) only after listen succeeds,
// and begins serving requests.
func (s *Server) Start() error {
	if err := ensureOwnerDir(s.stateDir); err != nil {
		return err
	}
	if _, err := EnsureUIBridgeKey(s.stateDir); err != nil {
		return err
	}
	if err := ensureOwnerDir(CtlDir(s.stateDir)); err != nil {
		return err
	}
	if err := ensureOwnerDir(s.instanceDir); err != nil {
		return err
	}

	if err := os.Remove(s.sockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("sessionctl: removing stale socket %q: %w", s.sockPath, err)
	}

	ln, err := net.Listen("unix", s.sockPath)
	if err != nil {
		return fmt.Errorf("sessionctl: listening on %q: %w", s.sockPath, err)
	}
	if err := os.Chmod(s.sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(s.sockPath)
		return fmt.Errorf("sessionctl: chmod socket %q: %w", s.sockPath, err)
	}

	s.metaMu.Lock()
	if s.meta.StartTime <= 0 {
		if st, serr := s.startTimeFn(s.pid); serr == nil && st > 0 {
			s.meta.StartTime = st
		} else {
			s.meta.StartTime = s.now().UnixMicro()
			if s.meta.StartTime <= 1_000_000_000 {
				s.meta.StartTime += 1_000_000_000
			}
		}
	}
	metaBytes, merr := encodeMetaJSON(s.meta)
	s.metaMu.Unlock()
	if merr != nil {
		_ = ln.Close()
		_ = os.Remove(s.sockPath)
		return merr
	}

	if err := fsutil.AtomicWrite(s.metaPath, metaBytes); err != nil {
		_ = ln.Close()
		_ = os.Remove(s.sockPath)
		return fmt.Errorf("sessionctl: writing meta.json: %w", err)
	}

	s.ln = ln
	s.httpSrv = &http.Server{
		Handler:           s.authMiddleware(s.routes()),
		ReadHeaderTimeout: 5 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			cred, credErr := s.credFromConn(c)
			return context.WithValue(ctx, peerCredCtxKey{}, peerCredResult{cred: cred, err: credErr})
		},
	}

	s.serveWG.Add(1)
	go func() {
		defer s.serveWG.Done()
		_ = s.httpSrv.Serve(ln)
	}()

	return nil
}

// SocketPath returns the bound Unix socket path.
func (s *Server) SocketPath() string {
	return s.sockPath
}

// Meta returns a copy of the current instance metadata.
func (s *Server) Meta() Meta {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	return s.meta
}

// UpdateMeta atomically updates meta.json under s.metaMu.
func (s *Server) UpdateMeta(fn func(*Meta)) error {
	if fn == nil {
		return nil
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	if s.closed {
		return nil
	}
	next := s.meta
	fn(&next)
	next.SchemaVersion = SchemaVersion
	next.PID = s.pid
	next.Socket = s.sockPath
	if next.StartTime <= 0 {
		next.StartTime = s.meta.StartTime
	}
	data, err := encodeMetaJSON(next)
	if err != nil {
		return err
	}
	if err := fsutil.AtomicWrite(s.metaPath, data); err != nil {
		return fmt.Errorf("sessionctl: updating meta.json: %w", err)
	}
	s.meta = next
	return nil
}

// Close idempotently shuts down the HTTP server, closes the Unix listener,
// and removes ctl/<pid>/.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		s.metaMu.Lock()
		s.closed = true
		s.metaMu.Unlock()

		var errs []error
		if s.httpSrv != nil {
			s.httpSrv.SetKeepAlivesEnabled(false)
			ctx, cancel := context.WithTimeout(context.Background(), serverCloseTimeout)
			if err := s.httpSrv.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, context.DeadlineExceeded) {
				errs = append(errs, err)
			}
			cancel()
			if err := s.httpSrv.Close(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs = append(errs, err)
			}
		}
		if s.ln != nil {
			if err := s.ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				errs = append(errs, err)
			}
		}
		s.serveWG.Wait()
		if err := os.RemoveAll(s.instanceDir); err != nil {
			errs = append(errs, err)
		}
		s.closeErr = errors.Join(errs...)
	})
	return s.closeErr
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		res, ok := r.Context().Value(peerCredCtxKey{}).(peerCredResult)
		if !ok || res.err != nil {
			writeJSONError(w, http.StatusForbidden, "forbidden", "peer credential verification failed")
			return
		}
		if res.cred.UID != s.hostUID {
			writeJSONError(w, http.StatusForbidden, "forbidden", "peer UID mismatch")
			return
		}
		if IsSelfOrDescendant(res.cred.PID, s.pid, s.parentLookup) {
			writeJSONError(w, http.StatusForbidden, "forbidden", "descendant or host process is forbidden from accessing api.sock")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) routes() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/inspect":
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
				return
			}
			s.handleInspect(w, r)

		case "/v1/stage":
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
				return
			}
			s.handleStage(w, r)

		case "/v1/apply":
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
				return
			}
			s.handleApply(w, r)

		case "/v1/discard":
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
				return
			}
			s.handleDiscard(w, r)

		case "/v1/open-modal":
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
				return
			}
			s.handleOpenModal(w, r)

		default:
			writeJSONError(w, http.StatusNotFound, "not_found", "unknown endpoint")
		}
	})
}

func (s *Server) handleInspect(w http.ResponseWriter, r *http.Request) {
	resp, err := s.ctrl.Inspect(r.Context())
	if err != nil {
		writeControllerError(w, err)
		return
	}
	resp.SchemaVersion = SchemaVersion
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleStage(w http.ResponseWriter, r *http.Request) {
	raw, err := readBoundedBody(w, r)
	if err != nil {
		writeBodyReadError(w, err)
		return
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "empty stage payload")
		return
	}
	var req StageRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	resp, err := s.ctrl.Stage(r.Context(), req)
	if err != nil {
		writeControllerError(w, err)
		return
	}
	resp.SchemaVersion = SchemaVersion
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleApply(w http.ResponseWriter, r *http.Request) {
	raw, err := readBoundedBody(w, r)
	if err != nil {
		writeBodyReadError(w, err)
		return
	}
	bodyHash := SHA256Hex(raw)
	hdrMAC := r.Header.Get("X-Aide-HMAC")

	if hdrMAC != "" {
		key, kerr := ReadUIBridgeKey(s.stateDir)
		if kerr != nil || !VerifyApplyHMAC(key, s.pid, bodyHash, hdrMAC) {
			writeJSONError(w, http.StatusForbidden, "invalid_hmac", "missing or invalid ui-bridge.key HMAC proof")
			return
		}
		targetCS, expectedHash, expectedStagedHash, perr := parseApplyPayload(raw)
		if perr != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_json", perr.Error())
			return
		}
		applyCtx := WithExpectedStagedHash(r.Context(), expectedStagedHash)
		resp, cerr := s.ctrl.Apply(applyCtx, targetCS, expectedHash, nil)
		if cerr != nil {
			writeControllerError(w, cerr)
			return
		}
		resp.SchemaVersion = SchemaVersion
		writeJSON(w, http.StatusOK, resp)
		return
	}

	// Fallback when X-Aide-HMAC header is absent: require wrapped ApplyRequest with hmac field.
	// Always verify HMAC before rejecting unknown fields (400) or checking host/hash state (409).
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		writeJSONError(w, http.StatusForbidden, "missing_hmac", "missing X-Aide-HMAC header")
		return
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &rawMap); err != nil {
		writeJSONError(w, http.StatusForbidden, "missing_hmac", "missing X-Aide-HMAC header")
		return
	}
	rawHMAC, hasHMAC := rawMap["hmac"]
	if !hasHMAC {
		writeJSONError(w, http.StatusForbidden, "missing_hmac", "missing X-Aide-HMAC header")
		return
	}
	var hmacStr string
	if err := json.Unmarshal(rawHMAC, &hmacStr); err != nil || strings.TrimSpace(hmacStr) == "" {
		writeJSONError(w, http.StatusForbidden, "missing_hmac", "empty hmac proof")
		return
	}
	key, kerr := ReadUIBridgeKey(s.stateDir)
	if kerr != nil {
		writeJSONError(w, http.StatusForbidden, "missing_key", "ui-bridge.key unavailable")
		return
	}

	var lenReq ApplyRequest
	strictErr := decodeStrictJSON(trimmed, &lenReq)
	if strictErr != nil {
		lenReq = ApplyRequest{HMAC: hmacStr}
		if rawCS, ok := rawMap["change_set"]; ok && len(bytes.TrimSpace(rawCS)) > 0 && !bytes.Equal(bytes.TrimSpace(rawCS), []byte("null")) {
			var cs session.ChangeSet
			if uerr := json.Unmarshal(rawCS, &cs); uerr == nil {
				lenReq.ChangeSet = &cs
			}
		}
		if rawHash, ok := rawMap["change_set_hash"]; ok {
			_ = json.Unmarshal(rawHash, &lenReq.ChangeSetHash)
		}
		if rawStagedHash, ok := rawMap["expected_staged_hash"]; ok {
			_ = json.Unmarshal(rawStagedHash, &lenReq.ExpectedStagedHash)
		}
	}

	verifyFn := func(effective session.ChangeSet) error {
		effHash := effective.Hash()
		hmacValid := VerifyApplyHMAC(key, s.pid, effHash, hmacStr) ||
			VerifyApplyHMAC(key, s.pid, bodyHash, hmacStr) ||
			(lenReq.ChangeSetHash != "" && VerifyApplyHMAC(key, s.pid, lenReq.ChangeSetHash, hmacStr))
		if !hmacValid {
			return &APIError{
				StatusCode: http.StatusForbidden,
				Code:       "invalid_hmac",
				Message:    "invalid ui-bridge.key HMAC proof",
			}
		}
		if strictErr != nil {
			return &APIError{
				StatusCode: http.StatusBadRequest,
				Code:       "invalid_json",
				Message:    strictErr.Error(),
			}
		}
		return nil
	}
	applyCtx := WithExpectedStagedHash(r.Context(), lenReq.ExpectedStagedHash)
	resp, cerr := s.ctrl.Apply(applyCtx, lenReq.ChangeSet, lenReq.ChangeSetHash, verifyFn)
	if cerr != nil {
		writeControllerError(w, cerr)
		return
	}
	resp.SchemaVersion = SchemaVersion
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDiscard(w http.ResponseWriter, r *http.Request) {
	resp, err := s.ctrl.Discard(r.Context())
	if err != nil {
		writeControllerError(w, err)
		return
	}
	resp.SchemaVersion = SchemaVersion
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleOpenModal(w http.ResponseWriter, r *http.Request) {
	raw, err := readBoundedBody(w, r)
	if err != nil {
		writeBodyReadError(w, err)
		return
	}
	var req OpenModalRequest
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := decodeStrictJSON(raw, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
	}
	normTab, normSec, nerr := NormalizeModalTarget(req.Tab, req.Section)
	if nerr != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_target", nerr.Error())
		return
	}
	req.Tab = normTab
	req.Section = normSec

	opener, ok := s.ctrl.(ModalOpener)
	if !ok {
		writeJSONError(w, http.StatusNotImplemented, "not_implemented", "open-modal is not supported by this controller")
		return
	}
	resp, cerr := opener.OpenModal(r.Context(), req)
	if cerr != nil {
		writeControllerError(w, cerr)
		return
	}
	resp.SchemaVersion = SchemaVersion
	writeJSON(w, http.StatusOK, resp)
}

func parseApplyPayload(raw []byte) (*session.ChangeSet, string, string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, "", "", nil
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &rawMap); err != nil {
		return nil, "", "", err
	}
	if len(rawMap) == 0 {
		return nil, "", "", nil
	}
	_, hasCS := rawMap["change_set"]
	_, hasHash := rawMap["change_set_hash"]
	_, hasStagedHash := rawMap["expected_staged_hash"]
	_, hasHMAC := rawMap["hmac"]
	if hasCS || hasHash || hasStagedHash || hasHMAC {
		var req ApplyRequest
		if err := decodeStrictJSON(trimmed, &req); err != nil {
			return nil, "", "", err
		}
		return req.ChangeSet, req.ChangeSetHash, req.ExpectedStagedHash, nil
	}
	var cs session.ChangeSet
	if err := decodeStrictJSON(trimmed, &cs); err != nil {
		return nil, "", "", err
	}
	return &cs, "", "", nil
}

func readBoundedBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	limited := http.MaxBytesReader(w, r.Body, maxControlBodyBytes)
	defer func() { _ = limited.Close() }()
	return io.ReadAll(limited)
}

func writeBodyReadError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "body_too_large", "request body exceeds 1 MiB limit")
		return
	}
	writeJSONError(w, http.StatusBadRequest, "read_error", err.Error())
}

func writeControllerError(w http.ResponseWriter, err error) {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		code := apiErr.Code
		if code == "" {
			code = "error"
		}
		writeJSONError(w, apiErr.StatusCode, code, apiErr.Message)
		return
	}
	writeJSONError(w, http.StatusInternalServerError, "internal_error", err.Error())
}

func writeJSONError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, ErrorResponse{
		SchemaVersion: SchemaVersion,
		Error:         msg,
		Code:          code,
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		http.Error(w, `{"schema_version":1,"error":"encoding response"}`, http.StatusInternalServerError)
		return
	}
	data = append(data, '\n')
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func encodeMetaJSON(meta Meta) ([]byte, error) {
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("sessionctl: encoding meta.json: %w", err)
	}
	return append(data, '\n'), nil
}

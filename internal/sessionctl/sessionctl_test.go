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
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/jskswamy/aide/internal/session"
)

func shortStateDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ac-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %q: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("mode(%q) = %#o, want %#o", path, got, want)
	}
}

func unixRawRequest(t *testing.T, sockPath, method, urlPath string, body []byte, headers map[string]string) (int, []byte) {
	t.Helper()
	cli := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", sockPath)
			},
		},
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, "http://aide.local"+urlPath, reader)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatalf("%s %s failed: %v", method, urlPath, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	return resp.StatusCode, b
}

func TestDefaultStateDirAndSocketLimits(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/custom/state")
	if got := DefaultStateDir("/home/user"); got != "/custom/state/aide" {
		t.Errorf("DefaultStateDir with XDG_STATE_HOME = %q, want /custom/state/aide", got)
	}

	t.Setenv("XDG_STATE_HOME", "relative/state")
	if got := DefaultStateDir("/home/user"); got != "/home/user/.local/state/aide" {
		t.Errorf("DefaultStateDir with relative XDG = %q, want /home/user/.local/state/aide", got)
	}

	if err := ValidateSocketPath(""); err == nil {
		t.Error("expected error for empty socket path")
	}
	limit := maxUnixSocketPathLen()
	okPath := strings.Repeat("a", limit)
	if err := ValidateSocketPath(okPath); err != nil {
		t.Errorf("ValidateSocketPath(len=%d) unexpected error: %v", limit, err)
	}
	tooLong := strings.Repeat("a", limit+1)
	if err := ValidateSocketPath(tooLong); err == nil {
		t.Errorf("ValidateSocketPath(len=%d) expected error", limit+1)
	}
}

func TestCapturePanesFromEnv_AllSixAndJSONShape(t *testing.T) {
	env := map[string]string{
		"REX_BLOCK":       "block:1",
		"HERDR_PANE":      "legacy-herdr",
		"TMUX_PANE":       "%3",
		"WEZTERM_PANE":    "9",
		"ZELLIJ_PANE_ID":  "terminal_2",
		"KITTY_WINDOW_ID": "14",
	}
	p := CapturePanesFromEnv(func(k string) string { return env[k] })
	if p.RexBlock != "block:1" || p.HerdrPane != "legacy-herdr" || p.TmuxPane != "%3" ||
		p.WeztermPane != "9" || p.ZellijPane != "terminal_2" || p.KittyWindow != "14" {
		t.Fatalf("unexpected Panes from HERDR_PANE fallback: %+v", p)
	}

	env["HERDR_PANE_ID"] = "preferred-herdr"
	p2 := CapturePanesFromEnv(func(k string) string { return env[k] })
	if p2.HerdrPane != "preferred-herdr" {
		t.Errorf("HERDR_PANE_ID did not take precedence: got %q", p2.HerdrPane)
	}
	if p2.IsEmpty() {
		t.Error("IsEmpty() = true on populated Panes")
	}
	if !p2.Matches("%3") || !p2.Matches("preferred-herdr") || p2.Matches("") || p2.Matches("missing") {
		t.Errorf("unexpected Matches() results on %+v", p2)
	}

	var empty Panes
	if !empty.IsEmpty() {
		t.Error("empty.IsEmpty() = false")
	}
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"rex_block", "herdr_pane", "tmux_pane", "wezterm_pane", "zellij_pane", "kitty_window"} {
		if !strings.Contains(string(raw), `"`+key+`":""`) {
			t.Errorf("empty Panes JSON missing non-omitted key %q: %s", key, string(raw))
		}
	}
}

func TestEnsureUIBridgeKey_AndHMAC(t *testing.T) {
	stateDir := shortStateDir(t)
	if _, err := ReadUIBridgeKey(stateDir); err == nil {
		t.Fatal("ReadUIBridgeKey should fail before key exists")
	}

	// Concurrent EnsureUIBridgeKey calls must converge on the same >=32-byte key.
	const workers = 8
	keys := make([][]byte, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			keys[i], errs[i] = EnsureUIBridgeKey(stateDir)
		}()
	}
	wg.Wait()
	for i := range workers {
		if errs[i] != nil {
			t.Fatalf("EnsureUIBridgeKey[%d]: %v", i, errs[i])
		}
		if len(keys[i]) < MinUIBridgeKeyLen {
			t.Fatalf("key[%d] too short: %d", i, len(keys[i]))
		}
		if !bytes.Equal(keys[i], keys[0]) {
			t.Fatalf("concurrent EnsureUIBridgeKey diverged: %q != %q", keys[i], keys[0])
		}
	}

	assertMode(t, stateDir, 0o700)
	keyPath := UIBridgeKeyPath(stateDir)
	assertMode(t, keyPath, 0o600)

	// Existing valid key must be preserved without overwriting, even with trailing newline.
	custom := strings.Repeat("ab", 20) + "\n"
	if err := os.WriteFile(keyPath, []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := EnsureUIBridgeKey(stateDir)
	if err != nil {
		t.Fatalf("EnsureUIBridgeKey preserve: %v", err)
	}
	assertMode(t, keyPath, 0o600)
	if string(got) != strings.TrimSpace(custom) {
		t.Errorf("EnsureUIBridgeKey overwrote existing key: got %q, want %q", got, strings.TrimSpace(custom))
	}

	// Verify SignApply + VerifyApplyHMAC.
	hashHex := SHA256Hex([]byte(`{"with_caps":["k8s"]}`))
	sig := SignApply([]byte(custom), 4242, hashHex)
	if !VerifyApplyHMAC(got, 4242, hashHex, sig) {
		t.Error("VerifyApplyHMAC failed for valid trimmed key")
	}
	if !VerifyApplyHMAC([]byte(custom), 4242, hashHex, sig+"\n") {
		t.Error("VerifyApplyHMAC should tolerate trailing newline on key and MAC")
	}
	if VerifyApplyHMAC(got, 4243, hashHex, sig) {
		t.Error("VerifyApplyHMAC accepted wrong PID")
	}
	if VerifyApplyHMAC(got, 4242, SHA256Hex([]byte(`{}`)), sig) {
		t.Error("VerifyApplyHMAC accepted wrong hash")
	}
	if VerifyApplyHMAC([]byte("too-short"), 4242, hashHex, sig) {
		t.Error("VerifyApplyHMAC accepted short key")
	}
	if VerifyApplyHMAC(got, 4242, hashHex, "not-hex") {
		t.Error("VerifyApplyHMAC accepted non-hex MAC")
	}

	// Pre-existing corrupt/short key must be replaced atomically and converge across concurrent callers.
	if err := os.WriteFile(keyPath, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	rkeys := make([][]byte, workers)
	rerrs := make([]error, workers)
	var rwg sync.WaitGroup
	for i := range workers {
		rwg.Add(1)
		go func() {
			defer rwg.Done()
			rkeys[i], rerrs[i] = EnsureUIBridgeKey(stateDir)
		}()
	}
	rwg.Wait()
	for i := range workers {
		if rerrs[i] != nil {
			t.Fatalf("EnsureUIBridgeKey replace[%d]: %v", i, rerrs[i])
		}
		if len(rkeys[i]) < MinUIBridgeKeyLen {
			t.Fatalf("replaced key[%d] too short: %d", i, len(rkeys[i]))
		}
		if !bytes.Equal(rkeys[i], rkeys[0]) {
			t.Fatalf("concurrent short-key replacement diverged: %q != %q", rkeys[i], rkeys[0])
		}
	}
	assertMode(t, keyPath, 0o600)

	// Symlinked ui-bridge.key must be refused without touching target.
	targetFile := filepath.Join(shortStateDir(t), "secret-target")
	if err := os.WriteFile(targetFile, []byte("do-not-overwrite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetFile, keyPath); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureUIBridgeKey(stateDir); err == nil {
		t.Error("EnsureUIBridgeKey should refuse symlinked ui-bridge.key")
	}
	if b, rerr := os.ReadFile(targetFile); rerr != nil || string(b) != "do-not-overwrite" {
		t.Errorf("symlink target was modified: %q, %v", string(b), rerr)
	}
}

func TestIsSelfOrDescendantAndLinuxProcStatParsers(t *testing.T) {
	tree := map[int]int{
		1:   1,   // init self-loop
		100: 1,   // sibling
		200: 100, // aidePID
		201: 200, // child
		202: 201, // grandchild
		300: 1,   // unrelated sibling
		301: 300, // sibling child
		400: 401, // synthetic cycle
		401: 400,
		500: 500, // non-PID-1 self-loop
	}
	lookup := func(pid int) (int, error) {
		ppid, ok := tree[pid]
		if !ok {
			return 0, errors.New("missing pid")
		}
		return ppid, nil
	}

	if !IsSelfOrDescendant(200, 200, lookup) {
		t.Error("self PID should be rejected")
	}
	if !IsSelfOrDescendant(201, 200, lookup) {
		t.Error("direct child should be rejected")
	}
	if !IsSelfOrDescendant(202, 200, lookup) {
		t.Error("grandchild should be rejected")
	}
	if IsSelfOrDescendant(301, 200, lookup) {
		t.Error("unrelated sibling child should be allowed")
	}
	if IsSelfOrDescendant(1, 200, lookup) {
		t.Error("PID 1 reaching ppid <= 1 without aidePID should be allowed")
	}
	if !IsSelfOrDescendant(0, 200, lookup) || !IsSelfOrDescendant(-5, 200, lookup) {
		t.Error("invalid peer PID should fail closed")
	}
	if !IsSelfOrDescendant(999, 200, lookup) {
		t.Error("lookup error should fail closed")
	}
	if !IsSelfOrDescendant(400, 200, lookup) {
		t.Error("PPID cycle must fail closed (true / 403)")
	}
	if !IsSelfOrDescendant(500, 200, lookup) {
		t.Error("non-PID-1 PPID self-loop must fail closed (true / 403)")
	}

	// Test Linux /proc/<pid>/stat parsing with spaces & parens in comm name.
	sampleStat := "12345 (my (weird) proc) S 12300 12345 12345 0 -1 4194304 1 0 0 0 0 0 0 0 20 0 1 0 987654 1234 56 18446744073709551615 0 0 0 0 0 0 0 0 0 0 0 0 17 0 0 0 0 0 0"
	ppid, ticks, err := parseLinuxProcStat(sampleStat)
	if err != nil {
		t.Fatalf("parseLinuxProcStat: %v", err)
	}
	if ppid != 12300 || ticks != 987654 {
		t.Errorf("parseLinuxProcStat = (%d, %d), want (12300, 987654)", ppid, ticks)
	}
	if btime, ok := parseLinuxBootTime("cpu 1 2 3\nbtime 1700000000\nprocesses 42\n"); !ok || btime != 1700000000 {
		t.Errorf("parseLinuxBootTime = (%d, %v), want (1700000000, true)", btime, ok)
	}
}

func TestPlatformPeerMetadata_Live(t *testing.T) {
	pid := os.Getpid()
	ppid, err := ParentPID(pid)
	if err != nil {
		t.Fatalf("ParentPID: %v", err)
	}
	if ppid != os.Getppid() {
		t.Errorf("ParentPID(%d) = %d, want %d", pid, ppid, os.Getppid())
	}
	st, err := ProcessStartTime(pid)
	if err != nil {
		t.Fatalf("ProcessStartTime: %v", err)
	}
	if st <= 1_000_000_000 {
		t.Errorf("ProcessStartTime = %d, want > 1_000_000_000", st)
	}
	if !IsProcessAlive(pid) {
		t.Error("IsProcessAlive(self) = false")
	}
	if IsProcessAlive(9999999) {
		t.Error("IsProcessAlive(9999999) = true")
	}

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close() }()
	defer func() { _ = tty.Close() }()
	ttyPath := TTYName(tty)
	if !strings.HasPrefix(ttyPath, "/dev/") {
		t.Errorf("TTYName(pty slave) = %q, want /dev/...", ttyPath)
	}
}

type mockController struct {
	mu           sync.Mutex
	inspectResp  InspectResponse
	staged       *session.ChangeSet
	stageErr     error
	applyErr     error
	applyCalls   int
	discardCalls int
}

func (m *mockController) Inspect(_ context.Context) (InspectResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	resp := m.inspectResp
	if m.staged != nil {
		cp := *m.staged
		resp.Staged = &cp
		resp.StagedHash = cp.Hash()
	}
	return resp, nil
}

func (m *mockController) Stage(_ context.Context, req StageRequest) (StageResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stageErr != nil {
		return StageResponse{}, m.stageErr
	}
	cp := req.ChangeSet
	m.staged = &cp
	return StageResponse{
		SchemaVersion: SchemaVersion,
		PID:           m.inspectResp.Meta.PID,
		Staged:        cp,
		ChangeSetHash: cp.Hash(),
		ModalOpened:   req.OpenModal,
	}, nil
}

func (m *mockController) Apply(_ context.Context, cs *session.ChangeSet, expectedHash string, verifyHMAC func(session.ChangeSet) error) (ApplyResponse, error) {
	m.mu.Lock()
	var target session.ChangeSet
	if cs != nil {
		target = *cs
	} else if m.staged != nil {
		target = *m.staged
	}
	m.mu.Unlock()

	if verifyHMAC != nil {
		if err := verifyHMAC(target); err != nil {
			return ApplyResponse{}, err
		}
	}
	if expectedHash != "" && expectedHash != target.Hash() {
		return ApplyResponse{}, &APIError{StatusCode: http.StatusConflict, Code: "hash_mismatch", Message: "hash mismatch"}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.applyCalls++
	if m.applyErr != nil {
		return ApplyResponse{}, m.applyErr
	}
	m.staged = nil
	return ApplyResponse{
		SchemaVersion: SchemaVersion,
		PID:           m.inspectResp.Meta.PID,
		Generation:    2,
		ChildPID:      9002,
		ChangeSetHash: target.Hash(),
		State:         m.inspectResp.State,
	}, nil
}

func (m *mockController) Discard(_ context.Context) (DiscardResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.discardCalls++
	was := m.staged != nil
	m.staged = nil
	return DiscardResponse{
		SchemaVersion: SchemaVersion,
		PID:           m.inspectResp.Meta.PID,
		Discarded:     was,
	}, nil
}

func TestServer_ClientLifecycleAuthAndEndpoints(t *testing.T) {
	stateDir := shortStateDir(t)
	aidePID := os.Getpid()
	ctrl := &mockController{
		inspectResp: InspectResponse{
			SchemaVersion: SchemaVersion,
			Meta: Meta{
				PID:           aidePID,
				AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
				Harness:       "claude",
				CWD:           "/tmp/proj",
				ProjectRoot:   "/tmp/proj",
			},
			Generation: 1,
			ChildPID:   1234,
			HostState:  "passthrough",
			State: session.State{
				Version:       1,
				AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
				CWD:           "/tmp/proj",
				Harness:       "claude",
				WithCaps:      []string{"docker"},
			},
		},
	}

	// Simulate an external sibling peer PID (not self or descendant of aidePID).
	siblingPID := aidePID + 100000
	srv, err := NewServer(ServerConfig{
		StateDir:    stateDir,
		PID:         aidePID,
		InitialMeta: ctrl.inspectResp.Meta,
		Controller:  ctrl,
		CredFromConn: func(_ net.Conn) (PeerCred, error) {
			return PeerCred{PID: siblingPID, UID: os.Getuid()}, nil
		},
		ParentPID: func(pid int) (int, error) {
			if pid == siblingPID {
				return 0, nil
			}
			return 0, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("Server.Start: %v", err)
	}
	defer func() { _ = srv.Close() }()

	assertMode(t, stateDir, 0o700)
	assertMode(t, CtlDir(stateDir), 0o700)
	assertMode(t, InstanceDir(stateDir, aidePID), 0o700)
	assertMode(t, MetaPath(stateDir, aidePID), 0o600)
	assertMode(t, srv.SocketPath(), 0o600)
	assertMode(t, UIBridgeKeyPath(stateDir), 0o600)

	cli := NewClient(srv.SocketPath())
	ctx := context.Background()

	// GET /v1/inspect
	insp, err := cli.Inspect(ctx)
	if err != nil {
		t.Fatalf("Client.Inspect: %v", err)
	}
	if insp.Meta.PID != aidePID || insp.State.Harness != "claude" {
		t.Errorf("unexpected inspect response: %+v", insp)
	}

	// POST /v1/stage (both wrapped via Client and flat raw ChangeSet JSON)
	stageResp, err := cli.Stage(ctx, StageRequest{
		ChangeSet: session.ChangeSet{WithCaps: []string{"k8s"}},
		OpenModal: true,
	})
	if err != nil {
		t.Fatalf("Client.Stage: %v", err)
	}
	if !stageResp.ModalOpened || stageResp.ChangeSetHash == "" {
		t.Errorf("unexpected stage response: %+v", stageResp)
	}

	stCode, stBody := unixRawRequest(t, srv.SocketPath(), http.MethodPost, "/v1/stage", []byte(`{"with_caps":["aws"],"open_modal":true}`), nil)
	if stCode != http.StatusOK || !strings.Contains(string(stBody), "aws") {
		t.Fatalf("flat POST /v1/stage = (%d, %s)", stCode, string(stBody))
	}

	// POST /v1/discard
	discResp, err := cli.Discard(ctx)
	if err != nil || !discResp.Discarded {
		t.Fatalf("Client.Discard = (%+v, %v)", discResp, err)
	}
	discResp2, err := cli.Discard(ctx)
	if err != nil || discResp2.Discarded {
		t.Fatalf("idempotent Client.Discard = (%+v, %v)", discResp2, err)
	}

	// POST /v1/apply without HMAC or invalid HMAC -> 403 before calling ctrl.Apply
	cNoHMAC, _ := unixRawRequest(t, srv.SocketPath(), http.MethodPost, "/v1/apply", []byte(`{"with_caps":["k8s"]}`), nil)
	if cNoHMAC != http.StatusForbidden {
		t.Errorf("missing HMAC status = %d, want 403", cNoHMAC)
	}
	cBadHMAC, _ := unixRawRequest(t, srv.SocketPath(), http.MethodPost, "/v1/apply", []byte(`{"with_caps":["k8s"]}`), map[string]string{
		"X-Aide-HMAC": strings.Repeat("0", 64),
	})
	if cBadHMAC != http.StatusForbidden {
		t.Errorf("bad HMAC status = %d, want 403", cBadHMAC)
	}
	if ctrl.applyCalls != 0 {
		t.Errorf("ctrl.Apply called %d times on rejected HMAC", ctrl.applyCalls)
	}

	// Valid Client.Apply (explicit ChangeSet + nil/staged)
	key, err := ReadUIBridgeKey(stateDir)
	if err != nil {
		t.Fatalf("ReadUIBridgeKey: %v", err)
	}
	applyResp, err := cli.Apply(ctx, key, aidePID, &session.ChangeSet{WithCaps: []string{"k8s"}})
	if err != nil {
		t.Fatalf("Client.Apply: %v", err)
	}
	if applyResp.Generation != 2 || applyResp.ChildPID != 9002 {
		t.Errorf("unexpected applyResp: %+v", applyResp)
	}

	// Wrapped ApplyRequest fallback without X-Aide-HMAC header
	cs := session.ChangeSet{WithCaps: []string{"terraform"}}
	wrappedReq, _ := json.Marshal(ApplyRequest{
		ChangeSet:     &cs,
		ChangeSetHash: cs.Hash(),
		HMAC:          SignApply(key, aidePID, cs.Hash()),
	})
	cWrap, wrapBody := unixRawRequest(t, srv.SocketPath(), http.MethodPost, "/v1/apply", wrappedReq, nil)
	if cWrap != http.StatusOK {
		t.Fatalf("wrapped ApplyRequest = (%d, %s)", cWrap, string(wrapBody))
	}

	// Wrapped ApplyRequest with mismatched ChangeSetHash + valid header HMAC -> 409
	badHashReq, _ := json.Marshal(ApplyRequest{
		ChangeSet:     &cs,
		ChangeSetHash: "deadbeef",
		HMAC:          SignApply(key, aidePID, "deadbeef"),
	})
	c409, _ := unixRawRequest(t, srv.SocketPath(), http.MethodPost, "/v1/apply", badHashReq, map[string]string{
		"X-Aide-HMAC": SignApply(key, aidePID, SHA256Hex(badHashReq)),
	})
	if c409 != http.StatusConflict {
		t.Errorf("hash mismatch status = %d, want 409", c409)
	}

	// Auth-before-oracle checks on POST /v1/apply:
	// 1. Invalid X-Aide-HMAC + unknown JSON field -> 403 (never 400)
	cBadHdrUnknown, _ := unixRawRequest(t, srv.SocketPath(), http.MethodPost, "/v1/apply", []byte(`{"unknown_field":1}`), map[string]string{
		"X-Aide-HMAC": strings.Repeat("0", 64),
	})
	if cBadHdrUnknown != http.StatusForbidden {
		t.Errorf("invalid X-Aide-HMAC + unknown field = %d, want 403", cBadHdrUnknown)
	}
	// 2. Valid X-Aide-HMAC + unknown JSON field -> 400
	unknownBody := []byte(`{"unknown_field":1}`)
	cValidHdrUnknown, _ := unixRawRequest(t, srv.SocketPath(), http.MethodPost, "/v1/apply", unknownBody, map[string]string{
		"X-Aide-HMAC": SignApply(key, aidePID, SHA256Hex(unknownBody)),
	})
	if cValidHdrUnknown != http.StatusBadRequest {
		t.Errorf("valid X-Aide-HMAC + unknown field = %d, want 400", cValidHdrUnknown)
	}
	// 3. No X-Aide-HMAC + wrapped ApplyRequest with forged hmac + wrong change_set_hash -> 403 (never 409)
	forgedHashReq, _ := json.Marshal(ApplyRequest{
		ChangeSet:     &cs,
		ChangeSetHash: "deadbeef",
		HMAC:          strings.Repeat("0", 64),
	})
	cForgedHash, _ := unixRawRequest(t, srv.SocketPath(), http.MethodPost, "/v1/apply", forgedHashReq, nil)
	if cForgedHash != http.StatusForbidden {
		t.Errorf("forged hmac + wrong change_set_hash = %d, want 403", cForgedHash)
	}
	// 4. No X-Aide-HMAC + wrapped ApplyRequest with forged hmac + unknown field -> 403 (never 400)
	forgedUnknownBody := []byte(fmt.Sprintf(`{"change_set":{"with_caps":["k8s"]},"unknown_field":1,"hmac":%q}`, strings.Repeat("0", 64)))
	cForgedUnknown, _ := unixRawRequest(t, srv.SocketPath(), http.MethodPost, "/v1/apply", forgedUnknownBody, nil)
	if cForgedUnknown != http.StatusForbidden {
		t.Errorf("forged hmac + unknown field = %d, want 403", cForgedUnknown)
	}
	// 5. No X-Aide-HMAC + wrapped ApplyRequest with valid hmac + unknown field -> 400
	validUnknownCS := session.ChangeSet{WithCaps: []string{"k8s"}}
	validUnknownBody := []byte(fmt.Sprintf(`{"change_set":{"with_caps":["k8s"]},"unknown_field":1,"hmac":%q}`, SignApply(key, aidePID, validUnknownCS.Hash())))
	cValidWrapUnknown, _ := unixRawRequest(t, srv.SocketPath(), http.MethodPost, "/v1/apply", validUnknownBody, nil)
	if cValidWrapUnknown != http.StatusBadRequest {
		t.Errorf("valid wrapped hmac + unknown field = %d, want 400", cValidWrapUnknown)
	}
	// 6. No X-Aide-HMAC + wrapped ApplyRequest with valid hmac signed over stale ChangeSetHash -> 409
	_, err = cli.Stage(ctx, StageRequest{ChangeSet: session.ChangeSet{WithCaps: []string{"k8s"}}})
	if err != nil {
		t.Fatalf("Stage before stale hash check: %v", err)
	}
	staleHash := "stale-staged-hash"
	staleWrapBody, _ := json.Marshal(ApplyRequest{
		ChangeSetHash: staleHash,
		HMAC:          SignApply(key, aidePID, staleHash),
	})
	cStaleWrap, _ := unixRawRequest(t, srv.SocketPath(), http.MethodPost, "/v1/apply", staleWrapBody, nil)
	if cStaleWrap != http.StatusConflict {
		t.Errorf("valid wrapped hmac over stale change_set_hash = %d, want 409", cStaleWrap)
	}

	// Unknown endpoint -> 404; wrong method -> 405; malformed JSON -> 400; >1MiB -> 413
	c404, _ := unixRawRequest(t, srv.SocketPath(), http.MethodGet, "/v1/unknown", nil, nil)
	if c404 != http.StatusNotFound {
		t.Errorf("GET /v1/unknown = %d, want 404", c404)
	}
	c405, _ := unixRawRequest(t, srv.SocketPath(), http.MethodDelete, "/v1/inspect", nil, nil)
	if c405 != http.StatusMethodNotAllowed {
		t.Errorf("DELETE /v1/inspect = %d, want 405", c405)
	}
	c400, _ := unixRawRequest(t, srv.SocketPath(), http.MethodPost, "/v1/stage", []byte("{bad"), nil)
	if c400 != http.StatusBadRequest {
		t.Errorf("malformed stage JSON = %d, want 400", c400)
	}
	big := bytes.Repeat([]byte("a"), maxControlBodyBytes+64)
	c413, _ := unixRawRequest(t, srv.SocketPath(), http.MethodPost, "/v1/stage", big, nil)
	if c413 != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body = %d, want 413", c413)
	}

	// UpdateMeta live updates meta.json
	if err := srv.UpdateMeta(func(m *Meta) {
		m.HarnessSessionID = "new-harness-sid-999"
	}); err != nil {
		t.Fatalf("UpdateMeta: %v", err)
	}
	rawMeta, err := os.ReadFile(MetaPath(stateDir, aidePID))
	if err != nil {
		t.Fatalf("ReadFile meta.json: %v", err)
	}
	if !strings.Contains(string(rawMeta), "new-harness-sid-999") {
		t.Errorf("meta.json missing updated harness_session_id: %s", string(rawMeta))
	}

	// Idempotent Close removes ctl/<pid>/
	if err := srv.Close(); err != nil {
		t.Fatalf("Close 1: %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("Close 2: %v", err)
	}
	if _, err := os.Stat(InstanceDir(stateDir, aidePID)); !os.IsNotExist(err) {
		t.Errorf("ctl/%d still exists after Close", aidePID)
	}
}

func TestServer_MissingKeyAndUIDMismatchReturn403(t *testing.T) {
	stateDir := shortStateDir(t)
	aidePID := os.Getpid()
	ctrl := &mockController{inspectResp: InspectResponse{Meta: Meta{PID: aidePID}}}

	// 1. UID mismatch -> 403 on all endpoints.
	srvUID, err := NewServer(ServerConfig{
		StateDir:   stateDir,
		PID:        aidePID,
		Controller: ctrl,
		Getuid:     func() int { return os.Getuid() + 1 },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srvUID.Start(); err != nil {
		t.Fatal(err)
	}
	code, _ := unixRawRequest(t, srvUID.SocketPath(), http.MethodGet, "/v1/inspect", nil, nil)
	if code != http.StatusForbidden {
		t.Errorf("UID mismatch GET /v1/inspect = %d, want 403", code)
	}
	_ = srvUID.Close()

	// 2. Missing ui-bridge.key -> POST /v1/apply returns 403.
	srvKey, err := NewServer(ServerConfig{
		StateDir:   stateDir,
		PID:        aidePID,
		Controller: ctrl,
		CredFromConn: func(_ net.Conn) (PeerCred, error) {
			return PeerCred{PID: aidePID + 100000, UID: os.Getuid()}, nil
		},
		ParentPID: func(int) (int, error) { return 1, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srvKey.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srvKey.Close() }()

	if err := os.Remove(UIBridgeKeyPath(stateDir)); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"with_caps":["k8s"]}`)
	code, _ = unixRawRequest(t, srvKey.SocketPath(), http.MethodPost, "/v1/apply", body, map[string]string{
		"X-Aide-HMAC": SignApply([]byte(strings.Repeat("x", 32)), aidePID, SHA256Hex(body)),
	})
	if code != http.StatusForbidden {
		t.Errorf("missing ui-bridge.key POST /v1/apply = %d, want 403", code)
	}
}

func TestServer_PPIDCycleAndSelfLoopReturn403(t *testing.T) {
	for _, tc := range []struct {
		name    string
		peerPID int
		tree    map[int]int
	}{
		{
			name:    "cycle",
			peerPID: 400,
			tree:    map[int]int{400: 401, 401: 400},
		},
		{
			name:    "self-loop",
			peerPID: 500,
			tree:    map[int]int{500: 500},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := shortStateDir(t)
			aidePID := os.Getpid()
			ctrl := &mockController{inspectResp: InspectResponse{Meta: Meta{PID: aidePID}}}
			srv, err := NewServer(ServerConfig{
				StateDir:   stateDir,
				PID:        aidePID,
				Controller: ctrl,
				CredFromConn: func(_ net.Conn) (PeerCred, error) {
					return PeerCred{PID: tc.peerPID, UID: os.Getuid()}, nil
				},
				ParentPID: func(pid int) (int, error) {
					ppid, ok := tc.tree[pid]
					if !ok {
						return 0, errors.New("missing")
					}
					return ppid, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := srv.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = srv.Close() }()

			code, _ := unixRawRequest(t, srv.SocketPath(), http.MethodGet, "/v1/inspect", nil, nil)
			if code != http.StatusForbidden {
				t.Errorf("%s GET /v1/inspect = %d, want 403", tc.name, code)
			}
		})
	}
}

func TestServer_RealKernelPeerPIDSubprocessAncestry403(t *testing.T) {
	if os.Getenv("AIDE_TEST_DIAL_SOCK") != "" {
		sock := os.Getenv("AIDE_TEST_DIAL_SOCK")
		cli := &http.Client{
			Timeout: 3 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", sock)
				},
			},
		}
		resp, err := cli.Get("http://aide.local/v1/inspect")
		if err != nil {
			fmt.Fprintf(os.Stderr, "dial err: %v\n", err)
			os.Exit(2)
		}
		_ = resp.Body.Close()
		fmt.Printf("HTTP=%d\n", resp.StatusCode)
		return
	}

	stateDir := shortStateDir(t)
	aidePID := os.Getpid()
	ctrl := &mockController{inspectResp: InspectResponse{Meta: Meta{PID: aidePID, Harness: "claude"}}}

	// Use REAL PeerCredFromConn and REAL ParentPID (no mocks!).
	srv, err := NewServer(ServerConfig{
		StateDir:   stateDir,
		PID:        aidePID,
		Controller: ctrl,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	// Direct child process dialing api.sock must receive HTTP 403.
	cmd := exec.Command(exe, "-test.run=^TestServer_RealKernelPeerPIDSubprocessAncestry403$")
	cmd.Env = append(os.Environ(), "AIDE_TEST_DIAL_SOCK="+srv.SocketPath())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child probe failed: %v\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "HTTP=403") {
		t.Errorf("child probe output = %q, want HTTP=403", string(out))
	}

	// Grandchild process (sh -> test binary) dialing api.sock must also receive HTTP 403.
	gcCmd := exec.Command("/bin/sh", "-c", fmt.Sprintf("%q -test.run=^TestServer_RealKernelPeerPIDSubprocessAncestry403$", exe))
	gcCmd.Env = append(os.Environ(), "AIDE_TEST_DIAL_SOCK="+srv.SocketPath())
	gcOut, err := gcCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("grandchild probe failed: %v\n%s", err, string(gcOut))
	}
	if !strings.Contains(string(gcOut), "HTTP=403") {
		t.Errorf("grandchild probe output = %q, want HTTP=403", string(gcOut))
	}
}

func TestDiscover_PrunesDeadCorruptAndReusedPID(t *testing.T) {
	stateDir := shortStateDir(t)
	ctlDir := CtlDir(stateDir)
	if err := ensureOwnerDir(ctlDir); err != nil {
		t.Fatal(err)
	}

	// 1. Dead PID -> pruned.
	deadDir := filepath.Join(ctlDir, "999998")
	_ = ensureOwnerDir(deadDir)
	_ = os.WriteFile(filepath.Join(deadDir, "meta.json"), []byte(`{"schema_version":1,"pid":999998,"start_time":1234567890}`), 0o600)

	// 2. Dead PID with corrupt JSON -> pruned.
	corruptDeadDir := filepath.Join(ctlDir, "999997")
	_ = ensureOwnerDir(corruptDeadDir)
	_ = os.WriteFile(filepath.Join(corruptDeadDir, "meta.json"), []byte(`{not-json`), 0o600)

	// 3. Live PID (self) with mismatched start_time=1 -> PID reuse guard prunes it.
	selfPID := os.Getpid()
	reuseDir := filepath.Join(ctlDir, strconv.Itoa(selfPID))
	_ = ensureOwnerDir(reuseDir)
	_ = os.WriteFile(filepath.Join(reuseDir, "meta.json"), []byte(fmt.Sprintf(`{"schema_version":1,"pid":%d,"start_time":1}`, selfPID)), 0o600)

	// 4. Two synthetic live PIDs with matching start times -> kept & sorted newest StartTime first.
	liveOld := 200001
	liveNew := 200002
	for _, tc := range []struct {
		pid   int
		start int64
	}{
		{liveOld, 1700000100},
		{liveNew, 1700000200},
	} {
		d := filepath.Join(ctlDir, strconv.Itoa(tc.pid))
		_ = ensureOwnerDir(d)
		b, _ := json.Marshal(Meta{
			SchemaVersion: SchemaVersion,
			PID:           tc.pid,
			StartTime:     tc.start,
			AideSessionID: fmt.Sprintf("sid-%d", tc.pid),
			Harness:       "claude",
		})
		_ = os.WriteFile(filepath.Join(d, "meta.json"), b, 0o600)
	}

	metas, err := DiscoverWithOptions(stateDir, DiscoverOptions{
		IsAlive: func(pid int) bool {
			return pid == selfPID || pid == liveOld || pid == liveNew
		},
		StartTime: func(pid int) (int64, error) {
			switch pid {
			case selfPID:
				return ProcessStartTime(selfPID)
			case liveOld:
				return 1700000100, nil
			case liveNew:
				return 1700000200, nil
			default:
				return 0, errors.New("dead")
			}
		},
	})
	if err != nil {
		t.Fatalf("DiscoverWithOptions: %v", err)
	}

	if len(metas) != 2 || metas[0].PID != liveNew || metas[1].PID != liveOld {
		t.Fatalf("Discover sorted results = %+v, want [%d, %d]", metas, liveNew, liveOld)
	}
	for _, pruned := range []string{deadDir, corruptDeadDir, reuseDir} {
		if _, statErr := os.Stat(pruned); !os.IsNotExist(statErr) {
			t.Errorf("expected stale dir %q to be pruned", pruned)
		}
	}
}

func TestDiscover_PublicEntry(t *testing.T) {
	stateDir := shortStateDir(t)
	// Missing ctl dir returns nil, nil.
	metas, err := Discover(stateDir)
	if err != nil || len(metas) != 0 {
		t.Fatalf("Discover(empty) = (%v, %v), want (nil, nil)", metas, err)
	}

	// Self PID with real start time is discovered and dead PID is pruned.
	ctlDir := CtlDir(stateDir)
	selfPID := os.Getpid()
	selfStart, err := ProcessStartTime(selfPID)
	if err != nil {
		t.Fatalf("ProcessStartTime(self): %v", err)
	}
	selfDir := filepath.Join(ctlDir, strconv.Itoa(selfPID))
	if err := ensureOwnerDir(selfDir); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(Meta{
		SchemaVersion: SchemaVersion,
		PID:           selfPID,
		StartTime:     selfStart,
		AideSessionID: "self-sid",
		Harness:       "claude",
	})
	if err := os.WriteFile(filepath.Join(selfDir, MetaFileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	deadDir := filepath.Join(ctlDir, "999996")
	_ = ensureOwnerDir(deadDir)
	_ = os.WriteFile(filepath.Join(deadDir, MetaFileName), []byte(`{"schema_version":1,"pid":999996,"start_time":1}`), 0o600)

	got, err := Discover(stateDir)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(got) != 1 || got[0].PID != selfPID || got[0].AideSessionID != "self-sid" {
		t.Fatalf("Discover = %+v, want single self Meta", got)
	}
	if _, statErr := os.Stat(deadDir); !os.IsNotExist(statErr) {
		t.Errorf("expected deadDir %q pruned by Discover", deadDir)
	}
}

func TestServer_OpenModalEndpoint(t *testing.T) {
	stateDir := shortStateDir(t)
	aidePID := os.Getpid()

	var openCalls []OpenModalRequest
	ctrl := &openModalMockController{
		mockController: mockController{
			inspectResp: InspectResponse{
				SchemaVersion: SchemaVersion,
				Meta: Meta{
					PID:           aidePID,
					AideSessionID: "550e8400-e29b-41d4-a716-446655440001",
					Harness:       "claude",
				},
				Generation: 1,
				HostState:  "passthrough",
			},
		},
		onOpen: func(req OpenModalRequest) (OpenModalResponse, error) {
			openCalls = append(openCalls, req)
			return OpenModalResponse{
				SchemaVersion: SchemaVersion,
				PID:           aidePID,
				Opened:        true,
				State:         "modal_open",
				Tab:           req.Tab,
				Section:       req.Section,
			}, nil
		},
	}

	srv, err := NewServer(ServerConfig{
		StateDir:    stateDir,
		PID:         aidePID,
		InitialMeta: ctrl.inspectResp.Meta,
		Controller:  ctrl,
		ParentPID: func(int) (int, error) {
			return 0, nil
		},
		CredFromConn: func(net.Conn) (PeerCred, error) {
			return PeerCred{PID: aidePID + 100000, UID: os.Getuid()}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() { _ = srv.Close() }()

	cli := NewClient(srv.SocketPath())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Valid explicit tab + section.
	resp, err := cli.OpenModal(ctx, OpenModalRequest{Tab: "status", Section: "health"})
	if err != nil {
		t.Fatalf("OpenModal(status, health): %v", err)
	}
	if !resp.Opened || resp.State != "modal_open" || resp.Tab != "status" || resp.Section != "health" {
		t.Fatalf("OpenModal resp = %+v", resp)
	}

	// Friendly alias "doctor" -> tab="status", section="health".
	respDoc, err := cli.OpenModal(ctx, OpenModalRequest{Tab: "doctor"})
	if err != nil {
		t.Fatalf("OpenModal(doctor): %v", err)
	}
	if respDoc.Tab != "status" || respDoc.Section != "health" {
		t.Fatalf("OpenModal(doctor) normalized = (%q, %q), want (status, health)", respDoc.Tab, respDoc.Section)
	}

	// Friendly alias "tools" -> tab="permissions".
	respTools, err := cli.OpenModal(ctx, OpenModalRequest{Tab: "tools"})
	if err != nil {
		t.Fatalf("OpenModal(tools): %v", err)
	}
	if respTools.Tab != "permissions" {
		t.Fatalf("OpenModal(tools) normalized = %q, want permissions", respTools.Tab)
	}

	// Unrecognized tab -> 400 Bad Request.
	_, err = cli.OpenModal(ctx, OpenModalRequest{Tab: "bogus"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("OpenModal(bogus) err = %v, want 400 APIError", err)
	}

	if len(openCalls) != 3 {
		t.Fatalf("openCalls = %d, want 3", len(openCalls))
	}

	// Descendant caller PID -> 403 Forbidden and zero controller invocations.
	t.Run("descendant_pid_forbidden_403", func(t *testing.T) {
		descStateDir := shortStateDir(t)
		descCalls := 0
		descCtrl := &openModalMockController{
			mockController: mockController{inspectResp: ctrl.inspectResp},
			onOpen: func(_ OpenModalRequest) (OpenModalResponse, error) {
				descCalls++
				return OpenModalResponse{}, nil
			},
		}
		descPID := aidePID + 200000
		descSrv, err := NewServer(ServerConfig{
			StateDir:    descStateDir,
			PID:         aidePID,
			InitialMeta: ctrl.inspectResp.Meta,
			Controller:  descCtrl,
			ParentPID: func(pid int) (int, error) {
				if pid == descPID {
					return aidePID, nil
				}
				return 0, nil
			},
			CredFromConn: func(net.Conn) (PeerCred, error) {
				return PeerCred{PID: descPID, UID: os.Getuid()}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewServer(descendant): %v", err)
		}
		if err := descSrv.Start(); err != nil {
			t.Fatalf("descSrv.Start: %v", err)
		}
		defer func() { _ = descSrv.Close() }()

		descCli := NewClient(descSrv.SocketPath())
		_, err = descCli.OpenModal(ctx, OpenModalRequest{Tab: "status", Section: "health"})
		var descErr *APIError
		if !errors.As(err, &descErr) || descErr.StatusCode != http.StatusForbidden {
			t.Fatalf("OpenModal from descendant PID err = %v, want 403 APIError", err)
		}
		if descCalls != 0 {
			t.Fatalf("expected 0 OpenModal calls for denied descendant PID, got %d", descCalls)
		}
	})
}

type openModalMockController struct {
	mockController
	onOpen func(req OpenModalRequest) (OpenModalResponse, error)
}

func (m *openModalMockController) OpenModal(_ context.Context, req OpenModalRequest) (OpenModalResponse, error) {
	return m.onOpen(req)
}

func TestTimeFromStartTimestamp_MicrosSecondsAndJSONMarshal(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	if got := TimeFromStartTimestamp(now.UnixMicro()); !got.Equal(now) {
		t.Fatalf("TimeFromStartTimestamp(UnixMicro) = %v, want %v", got, now)
	}
	if got := TimeFromStartTimestamp(now.Unix()); !got.Equal(now) {
		t.Fatalf("TimeFromStartTimestamp(Unix) = %v, want %v", got, now)
	}
	if got := TimeFromStartTimestamp(0); !got.IsZero() {
		t.Fatalf("TimeFromStartTimestamp(0) = %v, want zero", got)
	}

	resp := InspectResponse{
		SchemaVersion: SchemaVersion,
		Effective: InspectPolicy{
			StartTime: TimeFromStartTimestamp(now.UnixMicro()),
		},
	}
	if _, err := json.Marshal(resp); err != nil {
		t.Fatalf("json.Marshal(InspectResponse) failed: %v", err)
	}
}

func TestIsDescendantOrSelf_FailClosed(t *testing.T) {
	// Tree: 1 -> 100 (root) -> 200 -> 300. Unrelated: 1 -> 900. Cycle: 400 -> 401 -> 400.
	parents := map[int]int{
		100: 1,
		200: 100,
		300: 200,
		900: 1,
		400: 401,
		401: 400,
	}
	lookup := func(pid int) (int, error) {
		p, ok := parents[pid]
		if !ok {
			return 0, errors.New("no such process")
		}
		return p, nil
	}

	if !IsDescendantOrSelf(100, 100, lookup) {
		t.Error("self must return true")
	}
	if !IsDescendantOrSelf(300, 100, lookup) {
		t.Error("verified descendant must return true")
	}
	for _, tc := range []struct {
		name string
		peer int
		root int
	}{
		{"invalid-peer", 0, 100},
		{"invalid-root", 300, 0},
		{"unrelated", 900, 100},
		{"lookup-error", 777, 100},
		{"cycle", 400, 100},
	} {
		if IsDescendantOrSelf(tc.peer, tc.root, lookup) {
			t.Errorf("%s: expected false (fail closed)", tc.name)
		}
	}

	// Depth overflow (> 64 hops) must fail closed.
	deepLookup := func(pid int) (int, error) { return pid - 1, nil }
	if IsDescendantOrSelf(200, 100, deepLookup) {
		t.Error("depth overflow (>64 hops) must return false")
	}
}

func TestNormalizeModalTarget_SessionsHistory(t *testing.T) {
	for _, tc := range []struct {
		tab, sec         string
		wantTab, wantSec string
	}{
		{"switch", "", "switch", ""},
		{"switch", "history", "switch", "history"},
		{"switch", "active", "switch", "active"},
		{"sessions", "history", "switch", "history"},
		{"sessions", "active", "switch", "active"},
		{"sessions", "", "switch", ""},
		{"history", "", "switch", ""},
		{"", "history", "switch", "history"},
	} {
		gotTab, gotSec, err := NormalizeModalTarget(tc.tab, tc.sec)
		if err != nil || gotTab != tc.wantTab || gotSec != tc.wantSec {
			t.Errorf("NormalizeModalTarget(%q, %q) = (%q, %q, %v), want (%q, %q, nil)",
				tc.tab, tc.sec, gotTab, gotSec, err, tc.wantTab, tc.wantSec)
		}
	}
}

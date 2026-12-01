package osc

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
)

func TestGenerateInnerToken(t *testing.T) {
	tok1, err := GenerateInnerToken()
	if err != nil {
		t.Fatalf("GenerateInnerToken() error = %v", err)
	}
	tok2, err := GenerateInnerToken()
	if err != nil {
		t.Fatalf("GenerateInnerToken() second call error = %v", err)
	}
	if len(tok1) != 43 {
		t.Errorf("token length = %d, want 43", len(tok1))
	}
	if tok1 == tok2 {
		t.Errorf("generated duplicate tokens %q", tok1)
	}
	if strings.ContainsAny(tok1, "=:") {
		t.Errorf("token %q contains '=' or ':'", tok1)
	}
	raw, err := base64.RawURLEncoding.DecodeString(tok1)
	if err != nil {
		t.Fatalf("DecodeString(%q) error = %v", tok1, err)
	}
	if len(raw) != 32 {
		t.Errorf("decoded length = %d, want 32", len(raw))
	}
}

func TestSignAndVerify7577(t *testing.T) {
	body := "pid=1234:time=1795834000:argv=YWlkZQ=="
	token := "test-token-value"

	mac := Sign7577(body, token)
	if len(mac) != 64 {
		t.Fatalf("mac length = %d, want 64", len(mac))
	}
	sum := sha256.Sum256([]byte(body + ":" + token))
	want := hex.EncodeToString(sum[:])
	if mac != want {
		t.Errorf("Sign7577 = %q, want %q", mac, want)
	}
	if !Verify7577(body, mac, token) {
		t.Error("Verify7577 returned false for valid MAC")
	}
	if Verify7577(body, mac, "") {
		t.Error("Verify7577 returned true for empty token")
	}
	if Verify7577(body, "not-hex", token) {
		t.Error("Verify7577 returned true for invalid hex")
	}
	if Verify7577(body, strings.Repeat("0", 63)+"z", token) {
		t.Error("Verify7577 returned true for non-hex char")
	}
	if Verify7577(body+"x", mac, token) {
		t.Error("Verify7577 returned true for tampered body")
	}
	if Verify7577(body, mac, "wrong-token") {
		t.Error("Verify7577 returned true for wrong token")
	}
}

func TestFormatOuter7577(t *testing.T) {
	token := "outer-secret"
	if got := FormatOuter7577("", 123, 1000, []string{"aide"}, "/tmp", false); got != "" {
		t.Errorf("empty token returned %q, want empty", got)
	}
	if got := FormatOuter7577(token, 123, 1000, nil, "/tmp", false); got != "" {
		t.Errorf("empty argv with clear=false returned %q, want empty", got)
	}

	got := FormatOuter7577(token, 42, 1795834000, []string{"aide", "--resume", "uuid-1"}, "/work/dir", false)
	if !strings.HasPrefix(got, "\x1b]7577;") || !strings.HasSuffix(got, ST) {
		t.Fatalf("FormatOuter7577 missing framing: %q", got)
	}
	payload := strings.TrimSuffix(strings.TrimPrefix(got, "\x1b]7577;"), ST)
	idx := strings.LastIndex(payload, ":mac=")
	if idx < 0 {
		t.Fatalf("missing :mac= in %q", payload)
	}
	body := payload[:idx]
	mac := payload[idx+len(":mac="):]
	wantBody := "pid=42:time=1795834000:argv=" +
		base64.StdEncoding.EncodeToString([]byte("aide")) + "," +
		base64.StdEncoding.EncodeToString([]byte("--resume")) + "," +
		base64.StdEncoding.EncodeToString([]byte("uuid-1")) +
		":cwd=" + base64.StdEncoding.EncodeToString([]byte("/work/dir"))
	if body != wantBody {
		t.Errorf("body = %q, want %q", body, wantBody)
	}
	if !Verify7577(body, mac, token) {
		t.Error("FormatOuter7577 produced unverifiable MAC")
	}

	noCWD := FormatOuter7577(token, 42, 1795834000, []string{"aide"}, "", false)
	if strings.Contains(noCWD, ":cwd=") {
		t.Errorf("empty cwd should omit :cwd=, got %q", noCWD)
	}

	cleared := FormatOuter7577(token, 42, 1795834001, []string{"ignored"}, "/ignored", true)
	clearPayload := strings.TrimSuffix(strings.TrimPrefix(cleared, "\x1b]7577;"), ST)
	if strings.Contains(clearPayload, "argv=") || strings.Contains(clearPayload, "cwd=") {
		t.Errorf("clear=true should omit argv and cwd, got %q", clearPayload)
	}
	cIdx := strings.LastIndex(clearPayload, ":mac=")
	if cIdx < 0 {
		t.Fatalf("missing :mac= in clear payload %q", clearPayload)
	}
	if clearPayload[:cIdx] != "pid=42:time=1795834001:clear=1" {
		t.Errorf("clear body = %q", clearPayload[:cIdx])
	}
	if !Verify7577(clearPayload[:cIdx], clearPayload[cIdx+len(":mac="):], token) {
		t.Error("clear payload MAC failed verification")
	}
}

func TestFormat7501(t *testing.T) {
	blocked := Format7501Blocked("", "", "Permission change staged")
	wantMsg := base64.StdEncoding.EncodeToString([]byte("Permission change staged"))
	want := "\x1b]7501;state=blocked:kind=permission:id=aide-stage:app=aide:msg=" + wantMsg + ST
	if blocked != want {
		t.Errorf("Format7501Blocked = %q, want %q", blocked, want)
	}

	injected := Format7501Blocked("id:1;bad\n", "app:2\x1b", "")
	wantInjected := "\x1b]7501;state=blocked:kind=permission:id=id1bad:app=app2" + ST
	if injected != wantInjected {
		t.Errorf("sanitized blocked = %q, want %q", injected, wantInjected)
	}

	c1Injected := Format7501Blocked("id\u009c\u009dbad", "app\u0080\u009fok", "")
	wantC1 := "\x1b]7501;state=blocked:kind=permission:id=idbad:app=appok" + ST
	if c1Injected != wantC1 {
		t.Errorf("C1 sanitized blocked = %q, want %q", c1Injected, wantC1)
	}

	c1Fallback := Format7501Clear("\u009c\u009d")
	if c1Fallback != "\x1b]7501;state=clear:id=aide-stage"+ST {
		t.Errorf("C1-only fallback = %q", c1Fallback)
	}

	longApp := Format7501Blocked("custom", strings.Repeat("a", 40), "")
	if !strings.Contains(longApp, "app="+strings.Repeat("a", 32)+ST) {
		t.Errorf("app not truncated to 32 chars: %q", longApp)
	}

	clr := Format7501Clear("")
	if clr != "\x1b]7501;state=clear:id=aide-stage"+ST {
		t.Errorf("Format7501Clear = %q", clr)
	}
}

func TestFormat777Notify(t *testing.T) {
	t.Parallel()

	// Normal strings including colons and tilde paths.
	got := Format777Notify("aide: Permission denied (read)", "~/.ssh/id_ed25519 — press Ctrl+B m to allow")
	want := "\x1b]777;notify;aide: Permission denied (read);~/.ssh/id_ed25519 — press Ctrl+B m to allow" + ST
	if got != want {
		t.Errorf("Format777Notify normal = %q, want %q", got, want)
	}

	// Control characters (C0, DEL, C1) and semicolons are stripped while colons stay intact.
	injected := Format777Notify("title;\x1b[31m:ok\x07\n\r\u007f\u009f", "body;bad\x1b\\:path\u0080")
	wantInjected := "\x1b]777;notify;title[31m:ok;bodybad\\:path" + ST
	if injected != wantInjected {
		t.Errorf("Format777Notify sanitized = %q, want %q", injected, wantInjected)
	}

	// Empty or control/semicolon-only inputs fall back to defaults.
	fallback := Format777Notify("", "")
	wantFallback := "\x1b]777;notify;aide;Permission denied" + ST
	if fallback != wantFallback {
		t.Errorf("Format777Notify empty fallback = %q, want %q", fallback, wantFallback)
	}

	strippedFallback := Format777Notify(";\x1b\n\u009c ", " ; \x07\r\u0080")
	if strippedFallback != wantFallback {
		t.Errorf("Format777Notify stripped fallback = %q, want %q", strippedFallback, wantFallback)
	}
}

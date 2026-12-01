package osc

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

func buildChild7577(token string, pid int, ts int64, argv []string, term string, clearReport bool) string {
	s := FormatOuter7577(token, pid, ts, argv, "/repo", clearReport)
	if term == BEL {
		s = strings.TrimSuffix(s, ST) + BEL
	}
	return s
}

func TestTap_ValidChild7577(t *testing.T) {
	token, err := GenerateInnerToken()
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		argv []string
		term string
		want string
	}{
		{
			name: "pi --session with ST",
			argv: []string{"pi", "--session", "sess-pi-123"},
			term: ST,
			want: "sess-pi-123",
		},
		{
			name: "copilot --resume with BEL",
			argv: []string{"copilot", "--resume=sess-cop-456"},
			term: BEL,
			want: "sess-cop-456",
		},
		{
			name: "claude --session-id",
			argv: []string{"claude", "--session-id", "550e8400-e29b-41d4-a716-446655440000"},
			term: ST,
			want: "550e8400-e29b-41d4-a716-446655440000",
		},
		{
			name: "codex resume subcommand",
			argv: []string{"codex", "-c", "model_provider=corp", "resume", "codex-id-1"},
			term: ST,
			want: "codex-id-1",
		},
		{
			name: "amp threads continue subcommand",
			argv: []string{"amp", "threads", "continue", "amp-thread-9"},
			term: ST,
			want: "amp-thread-9",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotIDs []string
			tap := NewTap(token, func(id string) {
				gotIDs = append(gotIDs, id)
			})
			seq := buildChild7577(token, 100, 1795834000, tc.argv, tc.term, false)
			in := "before" + seq + "after"
			out := string(tap.Feed([]byte(in))) + string(tap.Flush())
			if out != "beforeafter" {
				t.Errorf("output = %q, want %q", out, "beforeafter")
			}
			if len(gotIDs) != 1 || gotIDs[0] != tc.want {
				t.Errorf("gotIDs = %v, want [%q]", gotIDs, tc.want)
			}
		})
	}

	// clear=1 must still be stripped and must NOT invoke onSessionID.
	var clearCalls int
	tap := NewTap(token, func(string) { clearCalls++ })
	clearSeq := buildChild7577(token, 100, 1795834000, []string{"pi", "--session", "x"}, ST, true)
	out := string(tap.Feed([]byte("a"+clearSeq+"b"))) + string(tap.Flush())
	if out != "ab" {
		t.Errorf("clear output = %q, want %q", out, "ab")
	}
	if clearCalls != 0 {
		t.Errorf("clearCalls = %d, want 0", clearCalls)
	}
}

func TestTap_ChunkSplits(t *testing.T) {
	token := "inner-token-123"
	seq := buildChild7577(token, 77, 1795834000, []string{"pi", "--session", "split-id"}, ST, false)
	input := []byte("hello " + seq + " world\x1b[32mOK\x1b[0m")

	// Feed 1 byte at a time across every boundary (ESC, ], 7577, ;, payload, ESC, \).
	var gotID string
	var calls int
	tap := NewTap(token, func(id string) {
		gotID = id
		calls++
	})
	var out bytes.Buffer
	for i := range input {
		out.Write(tap.Feed(input[i : i+1]))
	}
	out.Write(tap.Flush())

	wantOut := "hello  world\x1b[32mOK\x1b[0m"
	if out.String() != wantOut {
		t.Errorf("1-byte split output = %q, want %q", out.String(), wantOut)
	}
	if calls != 1 || gotID != "split-id" {
		t.Errorf("calls=%d gotID=%q, want calls=1 gotID=%q", calls, gotID, "split-id")
	}
}

func TestTap_ForgedAndMalformed(t *testing.T) {
	innerToken := "real-inner-token"
	forged := buildChild7577("wrong-token", 10, 100, []string{"pi", "--session", "forged-id"}, ST, false)
	tampered := strings.Replace(
		buildChild7577(innerToken, 10, 100, []string{"pi", "--session", "real-id"}, ST, false),
		"pid=10", "pid=11", 1,
	)
	missingMAC := "\x1b]7577;pid=10:time=100:argv=cGk=" + ST
	badHexMAC := "\x1b]7577;pid=10:time=100:argv=cGk=:mac=" + strings.Repeat("z", 64) + ST
	badArgv := func() string {
		body := "pid=10:time=100:argv=not_valid_base64!"
		return "\x1b]7577;" + body + ":mac=" + Sign7577(body, innerToken) + ST
	}()
	// Aborted 7577 followed immediately by another 7577 with valid ID
	abortedThenValid := "\x1b]7577;pid=10:bad\x1b]7577;" +
		strings.TrimPrefix(buildChild7577(innerToken, 10, 100, []string{"pi", "--session", "after-abort"}, ST, false), "\x1b]7577;")

	var gotIDs []string
	tap := NewTap(innerToken, func(id string) { gotIDs = append(gotIDs, id) })

	for _, seq := range []string{forged, tampered, missingMAC, badHexMAC, badArgv, "\x1b]7577\x07"} {
		out := string(tap.Feed([]byte("x"+seq+"y"))) + string(tap.Flush())
		if out != "xy" {
			t.Errorf("malformed/forged sequence leaked bytes: got %q", out)
		}
	}
	if len(gotIDs) != 0 {
		t.Errorf("expected 0 callbacks for forged/malformed sequences, got %v", gotIDs)
	}

	// Empty innerToken must reject everything and still strip.
	emptyTokTap := NewTap("", func(id string) { gotIDs = append(gotIDs, id) })
	outEmpty := string(emptyTokTap.Feed([]byte(forged))) + string(emptyTokTap.Flush())
	if outEmpty != "" || len(gotIDs) != 0 {
		t.Errorf("empty token tap leaked=%q ids=%v", outEmpty, gotIDs)
	}

	// Aborted 7577 followed by valid 7577 must still strip both and extract the valid ID.
	outAbort := string(tap.Feed([]byte("p"+abortedThenValid+"q"))) + string(tap.Flush())
	if outAbort != "pq" {
		t.Errorf("abortedThenValid leaked: %q", outAbort)
	}
	if len(gotIDs) != 1 || gotIDs[0] != "after-abort" {
		t.Errorf("abortedThenValid ids = %v, want [after-abort]", gotIDs)
	}

	// Unterminated > MaxOSCBytes payload must not OOM or leak OSC 7577 prefix.
	oversized := append([]byte("\x1b]7577;"), bytes.Repeat([]byte("A"), MaxOSCBytes+1024)...)
	oversized = append(oversized, []byte("tail")...)
	var overCalls int
	overTap := NewTap(innerToken, func(string) { overCalls++ })
	overOut := string(overTap.Feed(oversized)) + string(overTap.Flush())
	if strings.Contains(overOut, "\x1b]7577") {
		t.Errorf("oversized sequence leaked OSC 7577 prefix")
	}
	if !strings.HasSuffix(overOut, "tail") {
		t.Errorf("oversized recovery failed to pass subsequent normal output: tail missing")
	}
	if overCalls != 0 {
		t.Errorf("oversized sequence triggered %d callbacks", overCalls)
	}

	// Unterminated > MaxOSCBytes payload must not OOM, leak OSC 7577, or drop the triggering byte.
	oversizedExact := append([]byte("\x1b]7577;"), bytes.Repeat([]byte("A"), MaxOSCBytes)...)
	oversizedExact = append(oversizedExact, []byte("Z\x1b[32mOK\x1b[0m")...)
	exactTap := NewTap(innerToken, func(string) { overCalls++ })
	exactOut := string(exactTap.Feed(oversizedExact)) + string(exactTap.Flush())
	if exactOut != "Z\x1b[32mOK\x1b[0m" {
		t.Errorf("oversized exact recovery = %q, want %q", exactOut, "Z\x1b[32mOK\x1b[0m")
	}

	// Unterminated > MaxOSCBytes payload with 1-byte chunks must also preserve the triggering byte.
	oneByteTap := NewTap(innerToken, func(string) { overCalls++ })
	var oneByteOut bytes.Buffer
	for idx := range oversizedExact {
		oneByteOut.Write(oneByteTap.Feed(oversizedExact[idx : idx+1]))
	}
	oneByteOut.Write(oneByteTap.Flush())
	if oneByteOut.String() != "Z\x1b[32mOK\x1b[0m" {
		t.Errorf("oversized 1-byte recovery = %q, want %q", oneByteOut.String(), "Z\x1b[32mOK\x1b[0m")
	}

	// Trailing incomplete 7577 at EOF must be dropped by Flush.
	eofTap := NewTap(innerToken, nil)
	if out := string(eofTap.Feed([]byte("ok\x1b]7577;pid=1"))) + string(eofTap.Flush()); out != "ok" {
		t.Errorf("incomplete 7577 at EOF leaked: %q", out)
	}
}

func TestTap_PreservesOtherOSCAndUTF8(t *testing.T) {
	osc0 := "\x1b]0;Window Title\x07"
	osc8 := "\x1b]8;;https://example.com\x1b\\link\x1b]8;;\x1b\\"
	osc52 := "\x1b]52;c;" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("clip"), 200)) + ST
	osc7501 := Format7501Blocked("aide-stage", "aide", "pending")
	// UTF-8 bytes containing 0x9d continuation bytes (e.g. U+2500 '─' = E2 94 80, U+1F680 '🚀' = F0 9F 9A 80, U+009D in UTF-8 = C2 9D).
	utf8With9D := "box─rocket🚀ctrl\u009dtext"
	trailingEsc := "done\x1b"

	input := osc0 + osc8 + osc52 + osc7501 + utf8With9D + trailingEsc

	var calls int
	tap := NewTap("token", func(string) { calls++ })
	var out bytes.Buffer
	// Feed in awkward 3-byte chunks to split ESC, OSC codes, and UTF-8 bytes.
	for i := 0; i < len(input); i += 3 {
		end := i + 3
		if end > len(input) {
			end = len(input)
		}
		out.Write(tap.Feed([]byte(input[i:end])))
	}
	out.Write(tap.Flush())

	if out.String() != input {
		t.Errorf("passthrough mismatch:\ngot:  %q\nwant: %q", out.String(), input)
	}
	if calls != 0 {
		t.Errorf("unexpected callbacks: %d", calls)
	}
}

func TestExtractSessionID_EdgeCases(t *testing.T) {
	cases := []struct {
		argv []string
		want string
	}{
		{nil, ""},
		{[]string{"pi", "--session", "latest"}, ""},
		{[]string{"pi", "--session", "../evil"}, ""},
		{[]string{"pi", "--session", "-other"}, ""},
		{[]string{"pi", "--", "--session", "after-dash"}, ""},
		{[]string{"goose", "session", "--resume", "--name", "my-goose"}, "my-goose"},
		{[]string{"claude", "--resume=abc_123"}, "abc_123"},
		{[]string{"agy", "--conversation", "conv-9"}, "conv-9"},
	}
	for _, tc := range cases {
		if got := ExtractSessionID(tc.argv); got != tc.want {
			t.Errorf("ExtractSessionID(%v) = %q, want %q", tc.argv, got, tc.want)
		}
	}
}

package osc

import (
	"bytes"
	"encoding/base64"
	"path/filepath"
	"strconv"
	"strings"
)

type tapState int

const (
	tapNormal tapState = iota
	tapEsc
	tapOscCode
	tapIn7577
	tapIn7577Esc
)

// Tap is a streaming filter for child PTY output.
//
// All child OSC 7577 sequences (valid, forged, malformed, or oversized) are
// stripped from output so zero child OSC 7577 bytes ever leak to the outer
// terminal. Valid non-clear reports signed with innerToken invoke onSessionID
// with the extracted harness session ID. Unrelated OSC sequences (0, 8, 52,
// 7501, 133, etc.) and UTF-8 byte streams pass through untouched.
type Tap struct {
	innerToken  string
	onSessionID func(id string)

	state      tapState
	codeBuf    []byte
	payloadBuf []byte
}

// NewTap creates a streaming OSC 7577 filter for child PTY output.
func NewTap(innerToken string, onSessionID func(id string)) *Tap {
	return &Tap{
		innerToken:  innerToken,
		onSessionID: onSessionID,
		state:       tapNormal,
	}
}

// Feed processes an arbitrary chunk of child PTY stdout and returns the
// sanitized bytes safe to forward to outer stdout and the shadow VT.
func (t *Tap) Feed(chunk []byte) []byte {
	if len(chunk) == 0 {
		return nil
	}
	out := make([]byte, 0, len(chunk))
	i := 0
	for i < len(chunk) {
		switch t.state {
		case tapNormal:
			idx := bytes.IndexByte(chunk[i:], 0x1b)
			if idx < 0 {
				out = append(out, chunk[i:]...)
				i = len(chunk)
				continue
			}
			if idx > 0 {
				out = append(out, chunk[i:i+idx]...)
				i += idx
			}
			t.state = tapEsc
			i++

		case tapEsc:
			b := chunk[i]
			i++
			switch b {
			case ']':
				t.codeBuf = t.codeBuf[:0]
				t.state = tapOscCode
			case 0x1b:
				out = append(out, 0x1b)
			default:
				out = append(out, 0x1b, b)
				t.state = tapNormal
			}

		case tapOscCode:
			b := chunk[i]
			i++
			if b >= '0' && b <= '9' && len(t.codeBuf) < 8 {
				t.codeBuf = append(t.codeBuf, b)
				continue
			}
			if b == ';' && string(t.codeBuf) == "7577" {
				t.payloadBuf = t.payloadBuf[:0]
				t.state = tapIn7577
				continue
			}
			// Drop malformed headerless 7577 sequences like \x1b]7577\x07 so
			// child 7577 never leaks even without ';'.
			if string(t.codeBuf) == "7577" && b == 0x07 {
				t.codeBuf = t.codeBuf[:0]
				t.state = tapNormal
				continue
			}
			out = append(out, 0x1b, ']')
			out = append(out, t.codeBuf...)
			t.codeBuf = t.codeBuf[:0]
			if b == 0x1b {
				t.state = tapEsc
			} else {
				out = append(out, b)
				t.state = tapNormal
			}

		case tapIn7577:
			b := chunk[i]
			i++
			switch b {
			case 0x07:
				t.process7577(t.payloadBuf)
				t.payloadBuf = t.payloadBuf[:0]
				t.state = tapNormal
			case 0x1b:
				t.state = tapIn7577Esc
			default:
				if len(t.payloadBuf) < MaxOSCBytes {
					t.payloadBuf = append(t.payloadBuf, b)
				} else {
					// Bounded cap exceeded: drop buffered 7577 header/payload
					// and re-process b in tapNormal so an unterminated sequence
					// cannot OOM, black-hole the terminal, or drop byte b.
					t.payloadBuf = t.payloadBuf[:0]
					t.state = tapNormal
					i--
				}
			}

		case tapIn7577Esc:
			b := chunk[i]
			i++
			switch b {
			case '\\':
				t.process7577(t.payloadBuf)
				t.payloadBuf = t.payloadBuf[:0]
				t.state = tapNormal
			case 0x1b:
				// Aborted 7577 followed by a new ESC.
				t.payloadBuf = t.payloadBuf[:0]
				t.state = tapEsc
			case ']':
				// Aborted 7577 followed immediately by a new OSC introducer.
				t.payloadBuf = t.payloadBuf[:0]
				t.codeBuf = t.codeBuf[:0]
				t.state = tapOscCode
			default:
				t.payloadBuf = t.payloadBuf[:0]
				out = append(out, 0x1b, b)
				t.state = tapNormal
			}
		}
	}
	return out
}

// Flush returns any trailing non-7577 buffered bytes when the child stream
// ends. Incomplete child OSC 7577 sequences are dropped.
func (t *Tap) Flush() []byte {
	switch t.state {
	case tapEsc:
		t.state = tapNormal
		return []byte{0x1b}
	case tapOscCode:
		t.state = tapNormal
		if string(t.codeBuf) == "7577" {
			t.codeBuf = t.codeBuf[:0]
			return nil
		}
		out := make([]byte, 0, 2+len(t.codeBuf))
		out = append(out, 0x1b, ']')
		out = append(out, t.codeBuf...)
		t.codeBuf = t.codeBuf[:0]
		return out
	case tapIn7577, tapIn7577Esc:
		t.payloadBuf = t.payloadBuf[:0]
		t.state = tapNormal
		return nil
	case tapNormal:
		return nil
	default:
		t.state = tapNormal
		return nil
	}
}

func (t *Tap) process7577(payload []byte) {
	s := string(payload)
	idx := strings.LastIndex(s, ":mac=")
	if idx <= 0 {
		return
	}
	body := s[:idx]
	macHex := s[idx+len(":mac="):]
	if !Verify7577(body, macHex, t.innerToken) {
		return
	}

	var hasPID, hasTime, isClear bool
	var argvRaw string
	for _, part := range strings.Split(body, ":") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			return
		}
		switch k {
		case "pid":
			pid, err := strconv.Atoi(v)
			if err != nil || pid <= 0 {
				return
			}
			hasPID = true
		case "time":
			if _, err := strconv.ParseInt(v, 10, 64); err != nil {
				return
			}
			hasTime = true
		case "clear":
			if v == "1" {
				isClear = true
			}
		case "argv":
			argvRaw = v
		}
	}
	if !hasPID || !hasTime || isClear || argvRaw == "" {
		return
	}

	rawParts := strings.Split(argvRaw, ",")
	argv := make([]string, 0, len(rawParts))
	for _, enc := range rawParts {
		if enc == "" {
			return
		}
		dec, err := base64.StdEncoding.DecodeString(enc)
		if err != nil {
			return
		}
		argv = append(argv, string(dec))
	}

	if id := ExtractSessionID(argv); id != "" && t.onSessionID != nil {
		t.onSessionID(id)
	}
}

var sessionIDFlags = map[string]bool{
	"--session":      true,
	"--resume":       true,
	"--session-id":   true,
	"--conversation": true,
	"--name":         true,
}

// ExtractSessionID extracts a harness session ID from a decoded OSC 7577 argv.
// Returns "" if no valid session ID is found.
func ExtractSessionID(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			break
		}
		if name, val, hasEq := strings.Cut(arg, "="); hasEq {
			if sessionIDFlags[name] {
				if isValidExtractedID(val) {
					return val
				}
				return ""
			}
			continue
		}
		if sessionIDFlags[arg] {
			if i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "-") {
				if isValidExtractedID(argv[i+1]) {
					return argv[i+1]
				}
				return ""
			}
			continue
		}
	}

	base := filepath.Base(argv[0])
	switch base {
	case "codex":
		for i := 1; i < len(argv)-1; i++ {
			if argv[i] == "resume" && isValidExtractedID(argv[i+1]) {
				return argv[i+1]
			}
		}
	case "amp":
		for i := 1; i < len(argv)-2; i++ {
			if argv[i] == "threads" && argv[i+1] == "continue" && isValidExtractedID(argv[i+2]) {
				return argv[i+2]
			}
		}
	}
	return ""
}

func isValidExtractedID(id string) bool {
	if id == "" || id == "latest" || len(id) > 256 || strings.HasPrefix(id, "-") {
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

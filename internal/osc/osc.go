// Package osc implements Superlogical OSC 7577 (Program Resume Protocol)
// and OSC 7501 (Program Status Protocol) formatting, signing, verification,
// and streaming PTY output filtering.
package osc

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

const (
	// ST is the 7-bit String Terminator (ESC \).
	ST = "\x1b\\"
	// BEL is the Bell terminator accepted on input.
	BEL = "\x07"
	// MaxOSCBytes bounds buffered child OSC 7577 payloads to prevent OOM.
	MaxOSCBytes = 64 * 1024
)

// GenerateInnerToken returns a fresh 32-byte cryptographically random token
// encoded with base64.RawURLEncoding (43 characters).
func GenerateInnerToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("osc: generating inner token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// Sign7577 computes the 64-char lowercase hex SHA-256 MAC of body + ":" + token.
func Sign7577(body, token string) string {
	sum := sha256.Sum256([]byte(body + ":" + token))
	return hex.EncodeToString(sum[:])
}

// Verify7577 verifies macHex against body and token in constant time using hmac.Equal.
// Returns false if token == "" or macHex is not valid 64-char hex.
func Verify7577(body, macHex, token string) bool {
	if token == "" || len(macHex) != sha256.Size*2 {
		return false
	}
	got, err := hex.DecodeString(macHex)
	if err != nil || len(got) != sha256.Size {
		return false
	}
	want := sha256.Sum256([]byte(body + ":" + token))
	return hmac.Equal(got, want[:])
}

// FormatOuter7577 formats a signed OSC 7577 report terminated with ST (ESC \).
// Returns "" if token == "" or (!clearReport && len(argv) == 0).
//
// When clearReport is true:
//
//	\x1b]7577;pid=<pid>:time=<unixSec>:clear=1:mac=<hex64>\x1b\
//
// When clearReport is false:
//
//	\x1b]7577;pid=<pid>:time=<unixSec>:argv=<b64>,<b64>...[:cwd=<b64>]:mac=<hex64>\x1b\
func FormatOuter7577(token string, pid int, unixSec int64, argv []string, cwd string, clearReport bool) string {
	if token == "" || (!clearReport && len(argv) == 0) {
		return ""
	}
	var body string
	if clearReport {
		body = fmt.Sprintf("pid=%d:time=%d:clear=1", pid, unixSec)
	} else {
		encodedArgv := make([]string, len(argv))
		for i, a := range argv {
			encodedArgv[i] = base64.StdEncoding.EncodeToString([]byte(a))
		}
		body = fmt.Sprintf("pid=%d:time=%d:argv=%s", pid, unixSec, strings.Join(encodedArgv, ","))
		if cwd != "" {
			body += ":cwd=" + base64.StdEncoding.EncodeToString([]byte(cwd))
		}
	}
	mac := Sign7577(body, token)
	return "\x1b]7577;" + body + ":mac=" + mac + ST
}

// Format7501Blocked emits an ST-terminated OSC 7501 permission-blocked notification:
//
//	\x1b]7501;state=blocked:kind=permission:id=<id>:app=<app>[:msg=<b64>]\x1b\
//
// Empty id defaults to "aide-stage", empty app defaults to "aide".
func Format7501Blocked(id, app, msg string) string {
	cleanID := sanitize7501Token(id, "aide-stage", 0)
	cleanApp := sanitize7501Token(app, "aide", 32)
	out := fmt.Sprintf("\x1b]7501;state=blocked:kind=permission:id=%s:app=%s", cleanID, cleanApp)
	if msg != "" {
		out += ":msg=" + base64.StdEncoding.EncodeToString([]byte(msg))
	}
	return out + ST
}

// Format7501Clear emits an ST-terminated OSC 7501 clear notification:
//
//	\x1b]7501;state=clear:id=<id>\x1b\
//
// Empty id defaults to "aide-stage".
func Format7501Clear(id string) string {
	cleanID := sanitize7501Token(id, "aide-stage", 0)
	return fmt.Sprintf("\x1b]7501;state=clear:id=%s%s", cleanID, ST)
}

// Format777Notify emits an ST-terminated OSC 777 desktop/in-app notification:
//
//	\x1b]777;notify;<cleanTitle>;<cleanBody>\x1b\
//
// Empty title defaults to "aide"; empty body defaults to "Permission denied".
func Format777Notify(title, body string) string {
	cleanTitle := sanitize777Field(title, "aide", 0)
	cleanBody := sanitize777Field(body, "Permission denied", 0)
	return fmt.Sprintf("\x1b]777;notify;%s;%s%s", cleanTitle, cleanBody, ST)
}

func sanitize7501Token(s, fallback string, maxRunes int) string {
	return sanitizeOSCField(s, fallback, maxRunes, true)
}

func sanitize777Field(s, fallback string, maxRunes int) string {
	return sanitizeOSCField(s, fallback, maxRunes, false)
}

func sanitizeOSCField(s, fallback string, maxRunes int, stripColon bool) string {
	var b strings.Builder
	b.Grow(len(s))
	count := 0
	for _, r := range s {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == ';' || (stripColon && r == ':') {
			continue
		}
		if maxRunes > 0 && count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	res := strings.TrimSpace(b.String())
	if res == "" {
		return fallback
	}
	return res
}

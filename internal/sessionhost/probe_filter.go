package sessionhost

import (
	"bytes"
	"errors"
	"math"
	"time"

	"golang.org/x/sys/unix"
)

const (
	maxXTVersionReplyLen = 128
	maxDAReplyLen        = 64
)

// stripTerminalProbeReplies removes complete XTVERSION (\x1bP>|...\x1b\\) and
// DA1/DA2/DA3 (\x1b[?<params>c, \x1b[><params>c, \x1b[=<params>c) terminal
// capability responses from b while leaving all other bytes untouched.
//
// Called only when the child PTY still has ECHO enabled (cooked mode during
// startup/shutdown), so unsolicited or early probe replies are not echoed back
// onto stdout as caret notation (e.g. ^[P>|rex 1.0.1^[\^[[?62;22c).
//
// shortcut: stateless single-chunk filter; add cross-chunk buffering if a slow
// link or mux splits XTVERSION/DA1 replies across stdin reads.
func stripTerminalProbeReplies(b []byte) []byte {
	if !bytes.Contains(b, []byte{0x1b}) {
		return b
	}
	var out []byte
	copied := 0
	for i := 0; i < len(b); {
		if b[i] != 0x1b {
			i++
			continue
		}
		if end, ok := matchXTVersionReply(b, i); ok {
			out = append(out, b[copied:i]...)
			i = end
			copied = end
			continue
		}
		if end, ok := matchDAReply(b, i); ok {
			out = append(out, b[copied:i]...)
			i = end
			copied = end
			continue
		}
		i++
	}
	if copied == 0 {
		return b
	}
	return append(out, b[copied:]...)
}

// matchXTVersionReply matches DCS XTVERSION response: ESC P > | <printable> ESC \.
func matchXTVersionReply(b []byte, start int) (int, bool) {
	if start+6 > len(b) || b[start] != 0x1b || b[start+1] != 'P' || b[start+2] != '>' || b[start+3] != '|' {
		return 0, false
	}
	limit := min(start+maxXTVersionReplyLen, len(b))
	for j := start + 4; j+1 < limit; j++ {
		if b[j] == 0x1b && b[j+1] == '\\' {
			return j + 2, true
		}
		// Reject unexpected control characters inside version payload.
		if b[j] < 0x20 || b[j] == 0x7f {
			return 0, false
		}
	}
	return 0, false
}

// matchDAReply matches CSI DA1/DA2/DA3 responses: ESC [ (?|>|=) [0-9;]+ c
// containing at least one ASCII digit.
func matchDAReply(b []byte, start int) (int, bool) {
	if start+4 > len(b) || b[start] != 0x1b || b[start+1] != '[' {
		return 0, false
	}
	prefix := b[start+2]
	if prefix != '?' && prefix != '>' && prefix != '=' {
		return 0, false
	}
	limit := min(start+maxDAReplyLen, len(b))
	hasDigit := false
	for j := start + 3; j < limit; j++ {
		ch := b[j]
		if ch == 'c' {
			if hasDigit {
				return j + 1, true
			}
			return 0, false
		}
		if ch >= '0' && ch <= '9' {
			hasDigit = true
			continue
		}
		if ch != ';' {
			return 0, false
		}
	}
	return 0, false
}

// waitDrainStdin pauses briefly while stdinLoop is still running with
// drainingExit set and raw mode active, giving any in-flight terminal probe
// replies (XTVERSION/DA1) time to be absorbed before cooked-mode ECHO is
// restored on exit.
func waitDrainStdin(fd int, idleWait, maxWait time.Duration) {
	if fd < 0 || fd > math.MaxInt32 || idleWait <= 0 || maxWait <= 0 {
		return
	}
	deadline := time.Now().Add(maxWait)
	wait := idleWait
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			return
		}
		if wait > rem {
			wait = rem
		}
		ms := max(int(wait.Milliseconds()), 1)
		pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}} // #nosec G115 -- bounded above by math.MaxInt32
		n, err := unix.Poll(pfd, ms)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return
		}
		if n <= 0 || pfd[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 || pfd[0].Revents&unix.POLLIN == 0 {
			return
		}
		// Data arrived; give stdinLoop a brief moment to read and discard it,
		// then poll once more with a shorter window for any trailing bytes.
		time.Sleep(5 * time.Millisecond)
		wait = 10 * time.Millisecond
	}
}

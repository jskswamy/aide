package sessionhost

import (
	"strings"
	"sync"
)

const maxModalEscBuf = 256

type modalOutState int

const (
	modalOutGround modalOutState = iota
	modalOutESC
	modalOutCSI
	modalOutOSC
	modalOutOSCESC
	modalOutDCS
	modalOutDCSESC
	modalOutDropString
	modalOutDropStringESC
)

// modalOutputWriter is a mutex-guarded stateful streaming CSI/OSC/DCS filter
// wrapping Host's outer stdout writer. It strips forbidden terminal mode
// transitions (alt-screen 47/1047/1049, bracketed paste 2004), Kitty keyboard
// stack/set/query operations, and outbound terminal capability queries so
// embedded TUI sub-programs cannot disturb sessionhost's outer terminal state
// or provoke unsolicited replies into the child PTY.
type modalOutputWriter struct {
	mu         sync.Mutex
	host       *Host
	writeFn    func([]byte) (int, error)
	state      modalOutState
	escBuf     []byte
	overflowed bool
	prevCR     bool
	utf8Buf    [4]byte
	utf8Len    int
	utf8Need   int
	utf8Min2   byte
	utf8Max2   byte
}

func newModalOutputWriter(host *Host) *modalOutputWriter {
	return &modalOutputWriter{host: host}
}

func (w *modalOutputWriter) writeSink(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	if w.writeFn != nil {
		_, err := w.writeFn(b)
		return err
	}
	if w.host != nil {
		_, err := w.host.writeStdout(b)
		return err
	}
	return nil
}

// Write filters p and forwards permitted bytes to stdout. On success it always
// returns (len(p), nil) so callers never see io.ErrShortWrite when sequences
// are stripped or buffered across writes. Underlying writeStdout errors are
// propagated.
func (w *modalOutputWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	out := make([]byte, 0, len(p))
	for _, b := range p {
		out = w.feedByteLocked(out, b)
	}
	if err := w.writeSink(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Flush discards any trailing incomplete buffered escape sequence and resets
// the parser to ground state so partial escapes cannot swallow subsequent
// host-emitted VT restoration sequences. Must be called outside Host locks.
func (w *modalOutputWriter) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.escBuf = w.escBuf[:0]
	w.overflowed = false
	w.utf8Len = 0
	w.utf8Need = 0
	w.state = modalOutGround
	return nil
}

func (w *modalOutputWriter) resetEscLocked() {
	w.escBuf = w.escBuf[:0]
	w.overflowed = false
	w.utf8Len = 0
	w.utf8Need = 0
	w.state = modalOutGround
}

func (w *modalOutputWriter) appendEscLocked(b byte) {
	if w.overflowed {
		return
	}
	w.escBuf = append(w.escBuf, b)
	if len(w.escBuf) >= maxModalEscBuf {
		w.overflowed = true
		w.escBuf = w.escBuf[:0]
	}
}

func isC0OrDELOrC1(b byte) bool {
	return b < 0x20 || b == 0x7f || (b >= 0x80 && b <= 0x9f)
}

func (w *modalOutputWriter) feedByteLocked(out []byte, b byte) []byte {
	switch w.state {
	case modalOutGround:
		return w.feedGroundLocked(out, b)
	case modalOutESC:
		return w.feedESCLocked(out, b)
	case modalOutCSI:
		return w.feedCSILocked(out, b)
	case modalOutOSC:
		return w.feedOSCLocked(out, b)
	case modalOutOSCESC:
		return w.feedStringESCLocked(out, b, filterModalOSC)
	case modalOutDCS:
		return w.feedDCSLocked(out, b)
	case modalOutDCSESC:
		return w.feedStringESCLocked(out, b, filterModalDCS)
	case modalOutDropString:
		switch b {
		case 0x1b:
			w.state = modalOutDropStringESC
		case 0x18, 0x1a:
			w.resetEscLocked()
		}
		return out
	case modalOutDropStringESC:
		if b == '\\' {
			w.resetEscLocked()
			return out
		}
		w.overflowed = false
		w.escBuf = append(w.escBuf[:0], 0x1b)
		w.state = modalOutESC
		return w.feedESCLocked(out, b)
	}
	return append(out, b)
}

func (w *modalOutputWriter) feedCSILocked(out []byte, b byte) []byte {
	switch {
	case b == 0x1b:
		// Discard aborted CSI to prevent prefix splicing, then start a new ESC sequence.
		w.escBuf = append(w.escBuf[:0], 0x1b)
		w.overflowed = false
		w.state = modalOutESC
		return out
	case b == 0x18 || b == 0x1a:
		w.resetEscLocked()
		return out
	case isC0OrDELOrC1(b):
		// Drop embedded C0/DEL/C1 without buffering to prevent VT500 parser desync.
		return out
	case b >= 0x20 && b <= 0x3f:
		w.appendEscLocked(b)
		return out
	case b >= 0x40 && b <= 0x7e:
		if w.overflowed || len(w.escBuf)+1 >= maxModalEscBuf {
			w.resetEscLocked()
			return out
		}
		w.escBuf = append(w.escBuf, b)
		if kept := filterModalCSI(w.escBuf); len(kept) > 0 {
			out = append(out, kept...)
		}
		w.resetEscLocked()
		return out
	default:
		// b >= 0xa0: discard aborted CSI and return to ground.
		w.resetEscLocked()
		return out
	}
}

func (w *modalOutputWriter) feedOSCLocked(out []byte, b byte) []byte {
	switch b {
	case 0x07:
		w.utf8Len = 0
		w.utf8Need = 0
		if w.overflowed || len(w.escBuf)+1 >= maxModalEscBuf {
			w.resetEscLocked()
			return out
		}
		w.escBuf = append(w.escBuf, b)
		if kept := filterModalOSC(w.escBuf); len(kept) > 0 {
			out = append(out, kept...)
		}
		w.resetEscLocked()
		return out
	case 0x1b:
		w.utf8Len = 0
		w.utf8Need = 0
		w.appendEscLocked(b)
		w.state = modalOutOSCESC
		return out
	case 0x18, 0x1a:
		w.resetEscLocked()
		return out
	default:
		w.appendStringPayloadLocked(b)
		return out
	}
}

func (w *modalOutputWriter) feedDCSLocked(out []byte, b byte) []byte {
	switch b {
	case 0x1b:
		w.utf8Len = 0
		w.utf8Need = 0
		w.appendEscLocked(b)
		w.state = modalOutDCSESC
		return out
	case 0x18, 0x1a:
		w.resetEscLocked()
		return out
	default:
		w.appendStringPayloadLocked(b)
		return out
	}
}

// appendStringPayloadLocked validates RFC 3629 UTF-8 inside OSC/DCS payloads
// so valid multi-byte UTF-8 (e.g. "—" or emoji in OSC titles) is preserved
// while C0, DEL, standalone 8-bit C1, and UTF-8-encoded C1 are dropped.
func (w *modalOutputWriter) appendStringPayloadLocked(b byte) {
	if w.utf8Need > 0 {
		lo, hi := byte(0x80), byte(0xbf)
		if w.utf8Len == 1 {
			lo, hi = w.utf8Min2, w.utf8Max2
		}
		if b >= lo && b <= hi {
			w.utf8Buf[w.utf8Len] = b
			w.utf8Len++
			if w.utf8Len == w.utf8Need {
				for i := 0; i < w.utf8Len; i++ {
					w.appendEscLocked(w.utf8Buf[i])
				}
				w.utf8Len = 0
				w.utf8Need = 0
			}
			return
		}
		w.utf8Len = 0
		w.utf8Need = 0
	}
	if isC0OrDELOrC1(b) {
		return
	}
	if need, min2, max2, ok := utf8LeadBounds(b); ok {
		w.utf8Buf[0] = b
		w.utf8Len = 1
		w.utf8Need = need
		w.utf8Min2 = min2
		w.utf8Max2 = max2
		return
	}
	if b >= 0xa0 {
		return
	}
	w.appendEscLocked(b)
}

func (w *modalOutputWriter) feedStringESCLocked(out []byte, b byte, filter func([]byte) []byte) []byte {
	if b == '\\' {
		if w.overflowed || len(w.escBuf)+1 >= maxModalEscBuf {
			w.resetEscLocked()
			return out
		}
		w.escBuf = append(w.escBuf, b)
		if kept := filter(w.escBuf); len(kept) > 0 {
			out = append(out, kept...)
		}
		w.resetEscLocked()
		return out
	}
	// Previous ESC was not ST; discard aborted OSC/DCS to prevent prefix splicing
	// and handle the new ESC+b sequence.
	w.overflowed = false
	w.escBuf = append(w.escBuf[:0], 0x1b)
	w.state = modalOutESC
	return w.feedESCLocked(out, b)
}

func utf8LeadBounds(b byte) (need int, min2, max2 byte, ok bool) {
	switch {
	case b == 0xc2:
		// Exclude 0x80..0x9f so UTF-8 encoded C1 controls (U+0080..U+009F) are dropped.
		return 2, 0xa0, 0xbf, true
	case b >= 0xc3 && b <= 0xdf:
		return 2, 0x80, 0xbf, true
	case b == 0xe0:
		return 3, 0xa0, 0xbf, true
	case (b >= 0xe1 && b <= 0xec) || b == 0xee || b == 0xef:
		return 3, 0x80, 0xbf, true
	case b == 0xed:
		return 3, 0x80, 0x9f, true
	case b == 0xf0:
		return 4, 0x90, 0xbf, true
	case b >= 0xf1 && b <= 0xf3:
		return 4, 0x80, 0xbf, true
	case b == 0xf4:
		return 4, 0x80, 0x8f, true
	default:
		return 0, 0, 0, false
	}
}

func (w *modalOutputWriter) feedGroundLocked(out []byte, b byte) []byte {
	if w.utf8Need > 0 {
		lo, hi := byte(0x80), byte(0xbf)
		if w.utf8Len == 1 {
			lo, hi = w.utf8Min2, w.utf8Max2
		}
		if b >= lo && b <= hi {
			w.utf8Buf[w.utf8Len] = b
			w.utf8Len++
			w.prevCR = false
			if w.utf8Len == w.utf8Need {
				out = append(out, w.utf8Buf[:w.utf8Len]...)
				w.utf8Len = 0
				w.utf8Need = 0
			}
			return out
		}
		// Invalid continuation byte: drop the invalid lead prefix and re-process b in ground state.
		w.utf8Len = 0
		w.utf8Need = 0
	}
	if b == 0x1b {
		w.prevCR = false
		w.escBuf = append(w.escBuf[:0], 0x1b)
		w.overflowed = false
		w.state = modalOutESC
		return out
	}
	if b >= 0x80 && b <= 0x9f {
		// Standalone 8-bit C1 control byte outside a valid multi-byte UTF-8 sequence.
		w.prevCR = false
		return out
	}
	if need, min2, max2, ok := utf8LeadBounds(b); ok {
		w.utf8Buf[0] = b
		w.utf8Len = 1
		w.utf8Need = need
		w.utf8Min2 = min2
		w.utf8Max2 = max2
		w.prevCR = false
		return out
	}
	if b == '\n' && !w.prevCR {
		w.prevCR = false
		return append(out, '\r', '\n')
	}
	w.prevCR = (b == '\r')
	return append(out, b)
}

func (w *modalOutputWriter) feedESCLocked(out []byte, b byte) []byte {
	switch {
	case b == '[':
		w.escBuf = append(w.escBuf, b)
		w.state = modalOutCSI
	case b == ']':
		w.escBuf = append(w.escBuf, b)
		w.state = modalOutOSC
	case b == 'P':
		w.escBuf = append(w.escBuf, b)
		w.state = modalOutDCS
	case b == '_' || b == '^' || b == 'X':
		// APC (\x1b_), PM (\x1b^), SOS (\x1bX): drop until ST (\x1b\\).
		w.escBuf = w.escBuf[:0]
		w.overflowed = false
		w.state = modalOutDropString
	case b == 0x1b:
		// Discard aborted leading ESC and start a fresh ESC sequence.
		w.escBuf = append(w.escBuf[:0], 0x1b)
		w.overflowed = false
		w.state = modalOutESC
	case b == 0x18 || b == 0x1a || b == 'c' || b == 'Z' || b >= 0x80:
		// Drop CAN, SUB, RIS (\x1bc), DECID (\x1bZ), 8-bit C1, and invalid high bytes (>= 0xa0).
		w.resetEscLocked()
	case b < 0x20 || b == 0x7f:
		// Drop C0 and DEL while remaining in ESC state to prevent VT500 parser desync.
	default:
		out = append(out, w.escBuf...)
		out = append(out, b)
		w.prevCR = false
		w.resetEscLocked()
	}
	return out
}

func trimLeadingZeros(s string) string {
	trimmed := strings.TrimLeft(s, "0")
	if trimmed == "" {
		return "0"
	}
	return trimmed
}

func isEmptyOrZeros(s string) bool {
	return strings.TrimLeft(s, "0") == ""
}

func filterModalCSI(seq []byte) []byte {
	if len(seq) < 3 {
		return seq
	}
	final := seq[len(seq)-1]
	body := string(seq[2 : len(seq)-1])

	// DEC private mode set/reset: strip 47, 1047, 1049, 2004 (normalized for
	// leading zeros) while preserving mouse/cursor modes (1000, 1002, 1006, 25,
	// etc.) even in compound lists.
	if (final == 'h' || final == 'l') && strings.HasPrefix(body, "?") {
		params := strings.Split(body[1:], ";")
		var kept []string
		dropped := false
		for _, p := range params {
			switch trimLeadingZeros(p) {
			case "47", "1047", "1049", "2004":
				dropped = true
			default:
				kept = append(kept, p)
			}
		}
		if !dropped {
			return seq
		}
		if len(kept) == 0 {
			return nil
		}
		return []byte("\x1b[?" + strings.Join(kept, ";") + string(final))
	}

	// Kitty keyboard push/pop/set/query (\x1b[>...u, \x1b[<...u, \x1b[=...u, \x1b[?u).
	if final == 'u' && len(body) > 0 {
		switch body[0] {
		case '>', '<', '=', '?':
			return nil
		}
	}

	// Outbound terminal capability queries: DA1, DA2, DA3, XTVERSION, DECRQM, DSR, XTWINOPS.
	switch final {
	case 'c':
		if isEmptyOrZeros(body) {
			return nil
		}
		if (strings.HasPrefix(body, ">") || strings.HasPrefix(body, "=")) && isEmptyOrZeros(body[1:]) {
			return nil
		}
	case 'q':
		if strings.HasPrefix(body, ">") && isEmptyOrZeros(body[1:]) {
			return nil
		}
	case 'p':
		if strings.HasSuffix(body, "$") {
			return nil
		}
	case 'n':
		if strings.HasPrefix(body, "?") {
			return nil
		}
		switch trimLeadingZeros(body) {
		case "5", "6":
			return nil
		}
	case 't':
		first, _, _ := strings.Cut(body, ";")
		switch trimLeadingZeros(first) {
		case "14", "15", "16", "18", "19", "20", "21":
			return nil
		}
	}

	return seq
}

func filterModalOSC(seq []byte) []byte {
	if len(seq) < 3 {
		return seq
	}
	end := len(seq) - 1
	if seq[len(seq)-1] == '\\' && len(seq) >= 4 && seq[len(seq)-2] == 0x1b {
		end = len(seq) - 2
	}
	body := string(seq[2:end])
	cmd, rest, hasSep := strings.Cut(body, ";")
	if !hasSep {
		return seq
	}
	switch trimLeadingZeros(cmd) {
	case "4", "5", "10", "11", "12", "13", "14", "15", "16", "17", "18", "19", "52":
		for _, seg := range strings.Split(rest, ";") {
			if strings.TrimSpace(seg) == "?" {
				return nil
			}
		}
	}
	return seq
}

func filterModalDCS(seq []byte) []byte {
	if len(seq) < 4 {
		return seq
	}
	body := string(seq[2 : len(seq)-2])
	if strings.HasPrefix(body, "+q") || strings.HasPrefix(body, "$q") {
		return nil
	}
	return seq
}

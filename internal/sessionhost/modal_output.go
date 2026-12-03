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
)

// modalOutputWriter is a mutex-guarded stateful streaming CSI/OSC/DCS filter
// wrapping Host's outer stdout writer. It strips forbidden terminal mode
// transitions (alt-screen 47/1047/1049, bracketed paste 2004), Kitty keyboard
// stack/set/query operations, and outbound terminal capability queries so
// embedded TUI sub-programs cannot disturb sessionhost's outer terminal state
// or provoke unsolicited replies into the child PTY.
type modalOutputWriter struct {
	mu      sync.Mutex
	host    *Host
	writeFn func([]byte) (int, error)
	state   modalOutState
	escBuf  []byte
	prevCR  bool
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

// Flush emits any trailing incomplete buffered escape sequence and resets the
// parser to ground state. Must be called outside Host locks.
func (w *modalOutputWriter) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if len(w.escBuf) == 0 {
		w.state = modalOutGround
		return nil
	}
	pending := make([]byte, len(w.escBuf))
	copy(pending, w.escBuf)
	w.escBuf = w.escBuf[:0]
	w.state = modalOutGround
	return w.writeSink(pending)
}

func (w *modalOutputWriter) feedByteLocked(out []byte, b byte) []byte {
	switch w.state {
	case modalOutGround:
		if b == 0x1b {
			w.prevCR = false
			w.escBuf = append(w.escBuf[:0], 0x1b)
			w.state = modalOutESC
			return out
		}
		if b == '\n' && !w.prevCR {
			w.prevCR = false
			return append(out, '\r', '\n')
		}
		w.prevCR = (b == '\r')
		return append(out, b)

	case modalOutESC:
		return w.feedESCLocked(out, b)

	case modalOutCSI:
		if b == 0x1b {
			// Aborted CSI; flush prior bytes and start a new ESC sequence.
			out = append(out, w.escBuf...)
			w.escBuf = append(w.escBuf[:0], 0x1b)
			w.state = modalOutESC
			return out
		}
		w.escBuf = append(w.escBuf, b)
		if b >= 0x40 && b <= 0x7e {
			if kept := filterModalCSI(w.escBuf); len(kept) > 0 {
				out = append(out, kept...)
			}
			w.escBuf = w.escBuf[:0]
			w.state = modalOutGround
			return out
		}
		if len(w.escBuf) >= maxModalEscBuf {
			out = append(out, w.escBuf...)
			w.escBuf = w.escBuf[:0]
			w.state = modalOutGround
		}
		return out

	case modalOutOSC:
		if b == 0x07 {
			w.escBuf = append(w.escBuf, b)
			if kept := filterModalOSC(w.escBuf); len(kept) > 0 {
				out = append(out, kept...)
			}
			w.escBuf = w.escBuf[:0]
			w.state = modalOutGround
			return out
		}
		w.escBuf = append(w.escBuf, b)
		if b == 0x1b {
			w.state = modalOutOSCESC
			return out
		}
		if len(w.escBuf) >= maxModalEscBuf {
			out = append(out, w.escBuf...)
			w.escBuf = w.escBuf[:0]
			w.state = modalOutGround
		}
		return out

	case modalOutOSCESC:
		if b == '\\' {
			w.escBuf = append(w.escBuf, b)
			if kept := filterModalOSC(w.escBuf); len(kept) > 0 {
				out = append(out, kept...)
			}
			w.escBuf = w.escBuf[:0]
			w.state = modalOutGround
			return out
		}
		// Previous ESC was not ST; flush aborted OSC up to ESC and handle new ESC+b.
		out = append(out, w.escBuf[:len(w.escBuf)-1]...)
		w.escBuf = append(w.escBuf[:0], 0x1b)
		w.state = modalOutESC
		return w.feedESCLocked(out, b)

	case modalOutDCS:
		w.escBuf = append(w.escBuf, b)
		if b == 0x1b {
			w.state = modalOutDCSESC
			return out
		}
		if len(w.escBuf) >= maxModalEscBuf {
			out = append(out, w.escBuf...)
			w.escBuf = w.escBuf[:0]
			w.state = modalOutGround
		}
		return out

	case modalOutDCSESC:
		if b == '\\' {
			w.escBuf = append(w.escBuf, b)
			if kept := filterModalDCS(w.escBuf); len(kept) > 0 {
				out = append(out, kept...)
			}
			w.escBuf = w.escBuf[:0]
			w.state = modalOutGround
			return out
		}
		// Previous ESC was not ST; flush aborted DCS up to ESC and handle new ESC+b.
		out = append(out, w.escBuf[:len(w.escBuf)-1]...)
		w.escBuf = append(w.escBuf[:0], 0x1b)
		w.state = modalOutESC
		return w.feedESCLocked(out, b)
	}
	return append(out, b)
}

func (w *modalOutputWriter) feedESCLocked(out []byte, b byte) []byte {
	switch b {
	case '[':
		w.escBuf = append(w.escBuf, b)
		w.state = modalOutCSI
	case ']':
		w.escBuf = append(w.escBuf, b)
		w.state = modalOutOSC
	case 'P':
		w.escBuf = append(w.escBuf, b)
		w.state = modalOutDCS
	case 0x1b:
		out = append(out, 0x1b)
		w.escBuf = append(w.escBuf[:0], 0x1b)
		w.state = modalOutESC
	default:
		out = append(out, w.escBuf...)
		out = append(out, b)
		w.escBuf = w.escBuf[:0]
		w.state = modalOutGround
	}
	return out
}

func filterModalCSI(seq []byte) []byte {
	if len(seq) < 3 {
		return seq
	}
	final := seq[len(seq)-1]
	body := string(seq[2 : len(seq)-1])

	// DEC private mode set/reset: strip 47, 1047, 1049, 2004 while preserving
	// mouse/cursor modes (1000, 1002, 1006, 25, etc.) even in compound lists.
	if (final == 'h' || final == 'l') && strings.HasPrefix(body, "?") {
		params := strings.Split(body[1:], ";")
		var kept []string
		dropped := false
		for _, p := range params {
			switch p {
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

	// Outbound terminal capability queries: DA1, DA2, XTVERSION, DECRQM, DSR.
	switch final {
	case 'c':
		if body == "" || body == "0" || body == ">" || body == ">0" {
			return nil
		}
	case 'q':
		if body == ">" || body == ">0" {
			return nil
		}
	case 'p':
		if strings.HasSuffix(body, "$") {
			return nil
		}
	case 'n':
		if body == "5" || body == "6" || body == "?6" {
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
	if strings.HasPrefix(body, "10;?") || strings.HasPrefix(body, "11;?") || strings.HasPrefix(body, "12;?") {
		return nil
	}
	return seq
}

func filterModalDCS(seq []byte) []byte {
	if len(seq) < 4 {
		return seq
	}
	body := string(seq[2 : len(seq)-2])
	if strings.HasPrefix(body, "+q") {
		return nil
	}
	return seq
}

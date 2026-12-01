package sessionhost

import (
	"sync"
	"sync/atomic"

	"go.mitchellh.com/libghostty"
)

// shadowVT serializes all operations on a libghostty.Terminal and any borrowed
// libghostty.Formatter handles behind a leaf mutex. No I/O or external lock
// acquisition may occur while mu is held.
type shadowVT struct {
	mu     sync.Mutex
	term   *libghostty.Terminal
	cols   uint16
	rows   uint16
	closed bool
}

func newShadowVT(cols, rows uint16) (*shadowVT, error) {
	if cols == 0 {
		cols = 80
	}
	if rows == 0 {
		rows = 24
	}
	t, err := libghostty.NewTerminal(libghostty.WithSize(cols, rows))
	if err != nil {
		return nil, err
	}
	return &shadowVT{
		term: t,
		cols: cols,
		rows: rows,
	}, nil
}

// Write feeds VT output bytes into the shadow terminal.
func (v *shadowVT) Write(p []byte) {
	if len(p) == 0 {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed || v.term == nil {
		return
	}
	_, _ = v.term.Write(p)
}

// WriteAndShouldEmit writes p into the shadow terminal and atomically checks
// whether state currently equals StatePassThrough. Pairing this with
// SnapshotVTAndSetState ensures zero dropped or duplicated chunks across
// ModalOpen -> PassThrough transitions without holding stdoutMu across VT calls
// in the wrong order.
func (v *shadowVT) WriteAndShouldEmit(p []byte, state *atomic.Int32) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.closed && v.term != nil && len(p) > 0 {
		_, _ = v.term.Write(p)
	}
	return state != nil && HostState(state.Load()) == StatePassThrough
}

// Resize resizes the shadow terminal. Zero dimensions are ignored.
func (v *shadowVT) Resize(cols, rows uint16) error {
	if cols == 0 || rows == 0 {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed || v.term == nil {
		return nil
	}
	if err := v.term.Resize(cols, rows, 0, 0); err != nil {
		return err
	}
	v.cols = cols
	v.rows = rows
	return nil
}

// Dimensions returns the current shadow terminal size.
func (v *shadowVT) Dimensions() (cols, rows uint16) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.cols, v.rows
}

// SnapshotPlain formats the active screen as plain text for modal backdrop
// rendering and EPERM path scanning.
func (v *shadowVT) SnapshotPlain() (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed || v.term == nil {
		return "", nil
	}
	f, err := libghostty.NewFormatter(
		v.term,
		libghostty.WithFormatterFormat(libghostty.FormatterFormatPlain),
		libghostty.WithFormatterTrim(true),
	)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return f.FormatString()
}

// SnapshotVTAndSetState captures a full VT restore sequence (including cursor,
// modes, scrolling region, keyboard, style, and hyperlinks via FormatterExtrasAll
// excluding the 6KB 256-color OSC 4 palette dump, with Trim=false) and
// atomically updates *state to nextState under v.mu.
func (v *shadowVT) SnapshotVTAndSetState(state *atomic.Int32, nextState HostState) ([]byte, libghostty.TerminalScreen, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if state != nil {
		state.Store(int32(nextState))
	}
	if v.closed || v.term == nil {
		return nil, 0, nil
	}
	scr, _ := v.term.ActiveScreen()
	extras := libghostty.FormatterExtrasAll &^ libghostty.FormatterExtraPalette
	opts := []libghostty.FormatterOption{
		libghostty.WithFormatterFormat(libghostty.FormatterFormatVT),
		libghostty.WithFormatterExtras(extras),
		libghostty.WithFormatterTrim(false),
	}
	if v.cols > 0 && v.rows > 0 {
		startRef, err1 := v.term.GridRef(libghostty.Point{Tag: libghostty.PointTagActive, X: 0, Y: 0})
		endRef, err2 := v.term.GridRef(libghostty.Point{Tag: libghostty.PointTagActive, X: v.cols - 1, Y: uint32(v.rows - 1)})
		if err1 == nil && err2 == nil {
			sel := &libghostty.Selection{Start: *startRef, End: *endRef}
			opts = append(opts, libghostty.WithFormatterSelection(sel))
		}
	}
	f, err := libghostty.NewFormatter(v.term, opts...)
	if err != nil {
		return nil, scr, err
	}
	defer f.Close()
	b, err := f.Format()
	return b, scr, err
}

// Close idempotently releases the underlying libghostty.Terminal.
func (v *shadowVT) Close() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return
	}
	v.closed = true
	if v.term != nil {
		v.term.Close()
		v.term = nil
	}
}

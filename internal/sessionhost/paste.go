package sessionhost

import (
	"context"
	"io"
	"slices"
	"strings"
	"sync"
)

const (
	pasteStartSeq = "\x1b[200~"
	pasteEndSeq   = "\x1b[201~"
	maxCSIBufLen  = 32
)

// HotkeyAction identifies which host hotkey (if any) was detected by pasteFilter.
type HotkeyAction int

const (
	// HotkeyNone indicates no host hotkey was detected in the chunk.
	HotkeyNone HotkeyAction = iota
	// HotkeyModal indicates the modal toggle key (preferences.tui_key) or prefix+menu was pressed.
	HotkeyModal
	// HotkeyReload indicates the silent hot-reload key or chord (preferences.reload_key or prefix+reload) was pressed.
	HotkeyReload
	// HotkeyCapabilities indicates the capabilities screen binding was pressed.
	HotkeyCapabilities
	// HotkeySandbox indicates the sandbox screen binding was pressed.
	HotkeySandbox
	// HotkeyGateway indicates the gateway screen binding was pressed.
	HotkeyGateway
	// HotkeyHarness indicates the harness switcher binding was pressed.
	HotkeyHarness
	// HotkeyDiagnostics indicates the diagnostics screen binding was pressed.
	HotkeyDiagnostics
	// HotkeyConfig indicates the standalone config overlay binding was pressed.
	HotkeyConfig
	// HotkeyStatus indicates the mid-session status/health tab binding was pressed.
	HotkeyStatus
	// HotkeyAsk indicates the mid-session Ask tab binding was pressed.
	HotkeyAsk
)

func (a HotkeyAction) isModalAction() bool {
	switch a {
	case HotkeyModal, HotkeyAsk, HotkeyCapabilities, HotkeySandbox, HotkeyGateway, HotkeyHarness, HotkeyDiagnostics, HotkeyConfig, HotkeyStatus:
		return true
	default:
		return false
	}
}

// ActionBindingSpec maps a single printable key or direct ctrl+<key> chord to a HotkeyAction.
type ActionBindingSpec struct {
	Action        HotkeyAction
	Key           byte
	IsDirectChord bool
}

// PrefixConfig configures prefix-leader and direct-chord scanning on pasteFilter.
// When Enabled is false and len(Bindings) == 0, legacy tuiKey / reloadKey scanning is used.
type PrefixConfig struct {
	Enabled   bool
	PrefixKey byte
	Bindings  []ActionBindingSpec
}

func (c PrefixConfig) isActive() bool {
	return c.Enabled || len(c.Bindings) > 0
}

func prefixConfigEqual(a, b PrefixConfig) bool {
	return a.Enabled == b.Enabled && a.PrefixKey == b.PrefixKey && slices.Equal(a.Bindings, b.Bindings)
}

// pasteFilter tracks terminal bracketed-paste boundaries (\x1b[200~..\x1b[201~)
// across arbitrary read chunk boundaries and extracts tuiKey, reloadKey, or
// prefix/chord hotkey presses that occur outside bracketed paste (in raw form,
// Kitty CSI u, or xterm modifyOtherKeys). All methods are safe for concurrent use.
type pasteFilter struct {
	mu         sync.Mutex
	tuiKey     byte
	reloadKey  []byte
	prefixCfg  PrefixConfig
	prefixHeld bool
	prefixGen  uint64
	inPaste    bool
	matchIdx   int
	escHeld    bool // used only when tuiKey == 0x1b (or 1-byte reloadKey == 0x1b)
	escGen     uint64
	reloadHeld bool // used when len(reloadKey) == 2 && reloadKey[0] != tuiKey
	reloadGen  uint64
	chordHeld  bool // used when len(reloadKey) == 2 && reloadKey[0] == tuiKey
	chordGen   uint64
	heldBytes     []byte // original raw or CSI bytes for held chord prefix
	csiBuf        []byte // buffered partial CSI sequence starting with 0x1b
	csiGen        uint64
	csiCrossChunk bool // true when buffered 0x1b arrived in a prior FeedAction chunk
	csiAllowEsc   bool // allowEscHotkey mode when csiBuf started buffering
}

func newPasteFilter(tuiKey byte) *pasteFilter {
	if tuiKey == 0 {
		tuiKey = 0x1D // default ctrl+]
	}
	return &pasteFilter{tuiKey: tuiKey}
}

func newPasteFilterWithReload(tuiKey byte, reloadKey []byte) *pasteFilter {
	pf := newPasteFilter(tuiKey)
	pf.SetReloadKey(reloadKey)
	return pf
}

// TUIKey returns the currently configured modal toggle key byte.
func (f *pasteFilter) TUIKey() byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tuiKey
}

// SetKeys updates both tuiKey and reloadKey atomically (e.g. after hot-reload).
func (f *pasteFilter) SetKeys(tuiKey byte, reloadKey []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if tuiKey == 0 {
		tuiKey = 0x1D
	}
	f.tuiKey = tuiKey
	f.setReloadKeyLocked(reloadKey)
}

// SetReloadKey configures the optional 1- or 2-byte silent-reload key sequence.
// Passing nil, an empty slice, or a 1-byte sequence identical to tuiKey
// disables reload-key detection.
func (f *pasteFilter) SetReloadKey(seq []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setReloadKeyLocked(seq)
}

// SetPrefixConfig configures prefix-leader and direct-chord scanning.
// Passing an empty PrefixConfig (Enabled == false && len(Bindings) == 0)
// restores legacy tuiKey / reloadKey scanning.
func (f *pasteFilter) SetPrefixConfig(cfg PrefixConfig) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := cfg
	cp.Bindings = slices.Clone(cfg.Bindings)
	f.prefixCfg = cp
	f.prefixHeld = false
	f.prefixGen++
}

// PrefixConfig returns a copy of the configured PrefixConfig.
func (f *pasteFilter) PrefixConfig() PrefixConfig {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.prefixCfg
	out.Bindings = slices.Clone(f.prefixCfg.Bindings)
	return out
}

// PendingPrefixGen reports whether the prefix leader key is currently held
// awaiting an action key, along with its generation counter.
func (f *pasteFilter) PendingPrefixGen() (bool, uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.prefixHeld, f.prefixGen
}

// CancelPendingPrefix clears a held prefix state if its generation matches gen,
// without leaking the swallowed prefix byte to the child PTY.
func (f *pasteFilter) CancelPendingPrefix(gen uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.prefixHeld || f.prefixGen != gen {
		return false
	}
	f.prefixHeld = false
	return true
}

func (f *pasteFilter) setReloadKeyLocked(seq []byte) {
	f.reloadHeld = false
	f.chordHeld = false
	f.heldBytes = nil
	f.reloadGen++
	f.chordGen++
	if len(seq) == 0 || len(seq) > 2 || (len(seq) == 1 && seq[0] == f.tuiKey) {
		f.reloadKey = nil
		return
	}
	f.reloadKey = slices.Clone(seq)
}

// InPaste reports whether the input stream is currently inside a bracketed paste.
func (f *pasteFilter) InPaste() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inPaste
}

// HasPendingEsc reports whether a standalone 0x1b is buffered awaiting
// disambiguation (possible only when tuiKey == 0x1b or 1-byte reloadKey == 0x1b).
func (f *pasteFilter) HasPendingEsc() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.escHeld
}

// PendingEscGen reports whether a standalone 0x1b is buffered along with its
// generation counter so stale timers never flush a newer Esc press.
func (f *pasteFilter) PendingEscGen() (bool, uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.escHeld, f.escGen
}

// PendingReloadGen reports whether the first byte of a non-tuiKey 2-byte
// reload chord is buffered along with its generation counter.
func (f *pasteFilter) PendingReloadGen() (bool, uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reloadHeld, f.reloadGen
}

// PendingChordGen reports whether a shared tuiKey/reloadKey prefix byte is
// buffered along with its generation counter.
func (f *pasteFilter) PendingChordGen() (bool, uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.chordHeld, f.chordGen
}

// PendingCSIGen reports whether a partial CSI/Esc sequence is buffered awaiting
// completion along with its generation counter.
func (f *pasteFilter) PendingCSIGen() (bool, uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.csiBuf) > 0, f.csiGen
}

func (f *pasteFilter) escActionLocked() HotkeyAction {
	if f.tuiKey == 0x1b {
		return HotkeyModal
	}
	if len(f.reloadKey) == 1 && f.reloadKey[0] == 0x1b {
		return HotkeyReload
	}
	return HotkeyNone
}

func (f *pasteFilter) takeHeldBytesLocked(fallback byte) []byte {
	if len(f.heldBytes) > 0 {
		out := f.heldBytes
		f.heldBytes = nil
		return out
	}
	return []byte{fallback}
}

// FlushPendingEsc flushes a held 0x1b when the disambiguation window expires,
// triggering the hotkey.
func (f *pasteFilter) FlushPendingEsc() (hotkey bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.escHeld {
		return false
	}
	f.escHeld = false
	f.matchIdx = 0
	return f.escActionLocked() != HotkeyNone
}

// FlushPendingEscGen flushes a held 0x1b only if its generation matches gen.
func (f *pasteFilter) FlushPendingEscGen(gen uint64) (hotkey bool) {
	return f.FlushPendingEscActionGen(gen) != HotkeyNone
}

// FlushPendingEscActionGen flushes a held 0x1b if its generation matches gen
// and returns the triggered HotkeyAction.
func (f *pasteFilter) FlushPendingEscActionGen(gen uint64) HotkeyAction {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.escHeld || f.escGen != gen {
		return HotkeyNone
	}
	f.escHeld = false
	f.matchIdx = 0
	return f.escActionLocked()
}

// FlushPendingReloadGen flushes a held non-tuiKey chord prefix byte when the
// chord window expires, returning the byte to forward to the child PTY.
func (f *pasteFilter) FlushPendingReloadGen(gen uint64) (byte, bool) {
	b, ok := f.FlushPendingReloadBytesGen(gen)
	if !ok || len(b) == 0 {
		return 0, false
	}
	return b[0], true
}

// FlushPendingReloadBytesGen flushes a held non-tuiKey chord prefix (raw byte or
// original CSI sequence) when the chord window expires.
func (f *pasteFilter) FlushPendingReloadBytesGen(gen uint64) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.reloadHeld || f.reloadGen != gen || len(f.reloadKey) != 2 {
		return nil, false
	}
	f.reloadHeld = false
	out := f.takeHeldBytesLocked(f.reloadKey[0])
	f.advanceMatchSlice(out, pasteStartSeq)
	return out, true
}

// FlushPendingChordGen flushes a held shared tuiKey/reloadKey prefix byte when
// the chord window expires, triggering the modal hotkey.
func (f *pasteFilter) FlushPendingChordGen(gen uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.chordHeld || f.chordGen != gen {
		return false
	}
	f.chordHeld = false
	f.heldBytes = nil
	f.matchIdx = 0
	return true
}

func (f *pasteFilter) resetCSIBufLocked() {
	f.csiBuf = f.csiBuf[:0]
	f.csiCrossChunk = false
	f.csiGen++
}

func (f *pasteFilter) prepareFeedLocked(chunk []byte, allowEscHotkey bool) (emit []byte, empty bool) {
	if len(chunk) == 0 {
		if !allowEscHotkey {
			if flushed := f.flushHeldOnBypassLocked(nil); len(flushed) > 0 {
				return flushed, true
			}
		}
		return nil, true
	}
	emit = make([]byte, 0, len(chunk))
	if !allowEscHotkey {
		emit = f.flushHeldOnBypassLocked(emit)
	}
	if len(f.csiBuf) > 0 && f.csiAllowEsc != allowEscHotkey {
		f.resetCSIBufLocked()
	}
	return emit, false
}

// DiscardPendingModalCSI discards any buffered CSI/Esc bytes captured while
// allowEscHotkey was false (StateModalOpen) so they cannot leak into the child
// PTY or splice with StatePassThrough input after modal close or restart.
func (f *pasteFilter) DiscardPendingModalCSI() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.csiBuf) > 0 && !f.csiAllowEsc {
		f.resetCSIBufLocked()
	}
}

// FlushPendingCSIGen flushes a partial CSI/Esc buffer when the disambiguation
// window expires without completing a CSI sequence.
func (f *pasteFilter) FlushPendingCSIGen(gen uint64, allowEscHotkey bool) (emit []byte, action HotkeyAction, tail []byte, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.csiBuf) == 0 || f.csiGen != gen {
		return nil, HotkeyNone, nil, false
	}
	if f.csiAllowEsc != allowEscHotkey {
		f.resetCSIBufLocked()
		return nil, HotkeyNone, nil, false
	}
	seq := slices.Clone(f.csiBuf)
	f.csiBuf = f.csiBuf[:0]
	f.csiCrossChunk = false
	if !allowEscHotkey {
		if len(seq) == 1 && seq[0] == 0x1b {
			seq = []byte("\x1b[27u")
		}
		f.advanceMatchSlice(seq, pasteStartSeq)
		return seq, HotkeyNone, nil, true
	}
	if f.prefixCfg.isActive() {
		return f.flushPendingPrefixCSILocked(seq)
	}
	hasTwoByteReload := len(f.reloadKey) == 2
	sharedChordPrefix := hasTwoByteReload && f.reloadKey[0] == f.tuiKey
	if f.chordHeld && sharedChordPrefix {
		f.chordHeld = false
		f.heldBytes = nil
		f.matchIdx = 0
		if len(seq) == 1 && seq[0] == f.reloadKey[1] {
			return nil, HotkeyReload, nil, true
		}
		if len(seq) == 1 && seq[0] == f.tuiKey {
			return nil, HotkeyModal, nil, true
		}
		return nil, HotkeyModal, seq, true
	}
	if f.reloadHeld && hasTwoByteReload && !sharedChordPrefix {
		f.reloadHeld = false
		held := f.takeHeldBytesLocked(f.reloadKey[0])
		if len(seq) == 1 && seq[0] == f.reloadKey[1] {
			f.matchIdx = 0
			return nil, HotkeyReload, nil, true
		}
		if len(seq) == 1 && seq[0] == f.tuiKey {
			f.advanceMatchSlice(held, pasteStartSeq)
			return held, HotkeyModal, nil, true
		}
		out := make([]byte, 0, len(held)+len(seq))
		out = append(out, held...)
		out = append(out, seq...)
		f.advanceMatchSlice(out, pasteStartSeq)
		return out, HotkeyNone, nil, true
	}
	if len(seq) == 1 && seq[0] == 0x1b {
		if act := f.escActionLocked(); act != HotkeyNone {
			f.matchIdx = 0
			return nil, act, nil, true
		}
	}
	f.advanceMatchSlice(seq, pasteStartSeq)
	return seq, HotkeyNone, nil, true
}

// Feed consumes chunk up to at most the first un-pasted tuiKey occurrence.
//
// It returns:
//   - emit: bytes to forward to the current sink (verbatim in pass-through mode;
//     see FeedAction for modal-mode cross-chunk Escape framing).
//   - hotkey: true if an un-pasted tuiKey was detected.
//   - tail: remaining unconsumed bytes in chunk after the detected tuiKey (if any).
func (f *pasteFilter) Feed(chunk []byte) (emit []byte, hotkey bool, tail []byte) {
	return f.FeedMode(chunk, true)
}

// FeedMode behaves like Feed, except when allowEscHotkey is false: when
// tuiKey == 0x1b, standalone 0x1b bytes pass through immediately without
// triggering hotkey; when tuiKey != 0x1b, trailing 0x1b still buffers for CSI
// hotkeys and cross-chunk aborted bare 0x1b upgrades to Kitty \x1b[27u.
func (f *pasteFilter) FeedMode(chunk []byte, allowEscHotkey bool) (emit []byte, hotkey bool, tail []byte) {
	emit, action, tail := f.FeedAction(chunk, allowEscHotkey)
	return emit, action == HotkeyModal, tail
}

func (f *pasteFilter) emitSliceLocked(emit, seq []byte) []byte {
	emit = append(emit, seq...)
	f.advanceMatchSlice(seq, pasteStartSeq)
	return emit
}

func (f *pasteFilter) startCSIBufLocked(allowEscHotkey bool, prefix ...byte) {
	f.csiBuf = append(f.csiBuf[:0], prefix...)
	f.csiCrossChunk = false
	f.csiAllowEsc = allowEscHotkey
	f.csiGen++
}

// flushModalAbortedCSILocked flushes an aborted CSI buffer while allowEscHotkey
// is false (StateModalOpen). Cross-chunk bare 0x1b is upgraded to self-delimiting
// Kitty Escape (\x1b[27u) so PipeInputBridge's unframed os.Pipe cannot coalesce
// Esc + the next byte into Alt+<key> in BubbleTea v2's parser.
func (f *pasteFilter) flushModalAbortedCSILocked(emit, flushed []byte, crossChunk bool) []byte {
	if crossChunk && len(flushed) == 1 && flushed[0] == 0x1b {
		return f.emitSliceLocked(emit, []byte("\x1b[27u"))
	}
	return f.emitSliceLocked(emit, flushed)
}

func (f *pasteFilter) stepPasteByteLocked(emit []byte, b byte) []byte {
	emit = append(emit, b)
	f.advanceMatch(b, pasteEndSeq)
	if f.matchIdx == len(pasteEndSeq) {
		f.inPaste = false
		f.matchIdx = 0
	}
	return emit
}

func (f *pasteFilter) emitPlainByteLocked(emit []byte, b byte) []byte {
	emit = append(emit, b)
	f.advanceMatch(b, pasteStartSeq)
	if f.matchIdx == len(pasteStartSeq) {
		f.inPaste = true
		f.matchIdx = 0
	}
	return emit
}

func (f *pasteFilter) flushHeldOnBypassLocked(emit []byte) []byte {
	f.prefixHeld = false
	if f.escHeld {
		f.escHeld = false
		emit = append(emit, 0x1b)
		f.advanceMatch(0x1b, pasteStartSeq)
	}
	if f.chordHeld {
		f.chordHeld = false
		held := f.takeHeldBytesLocked(f.tuiKey)
		emit = f.emitSliceLocked(emit, held)
	}
	if f.reloadHeld && len(f.reloadKey) == 2 {
		f.reloadHeld = false
		held := f.takeHeldBytesLocked(f.reloadKey[0])
		emit = f.emitSliceLocked(emit, held)
	}
	return emit
}

func (f *pasteFilter) flushAbortedCSILocked(emit, rest []byte, allowEscHotkey bool) ([]byte, HotkeyAction, []byte, bool) {
	crossChunk := f.csiCrossChunk
	f.csiCrossChunk = false
	flushed := slices.Clone(f.csiBuf)
	f.csiBuf = f.csiBuf[:0]
	if !allowEscHotkey {
		return f.flushModalAbortedCSILocked(emit, flushed, crossChunk), HotkeyNone, nil, false
	}

	hasTwoByteReload := len(f.reloadKey) == 2
	sharedChordPrefix := hasTwoByteReload && f.reloadKey[0] == f.tuiKey

	if f.chordHeld && sharedChordPrefix {
		f.chordHeld = false
		f.heldBytes = nil
		f.matchIdx = 0
		if len(flushed) == 1 && flushed[0] == f.reloadKey[1] {
			return emit, HotkeyReload, rest, true
		}
		if len(flushed) == 1 && flushed[0] == f.tuiKey {
			return emit, HotkeyModal, rest, true
		}
		tail := make([]byte, 0, len(flushed)+len(rest))
		tail = append(tail, flushed...)
		tail = append(tail, rest...)
		return emit, HotkeyModal, tail, true
	}

	if f.reloadHeld && hasTwoByteReload && !sharedChordPrefix {
		held := f.takeHeldBytesLocked(f.reloadKey[0])
		f.reloadHeld = false
		if len(flushed) == 1 && flushed[0] == f.reloadKey[1] {
			f.matchIdx = 0
			return emit, HotkeyReload, rest, true
		}
		emit = f.emitSliceLocked(emit, held)
		if len(flushed) == 1 && flushed[0] == f.tuiKey {
			f.matchIdx = 0
			return emit, HotkeyModal, rest, true
		}
	}

	if len(flushed) == 1 && flushed[0] == 0x1b {
		if act := f.escActionLocked(); act != HotkeyNone {
			f.matchIdx = 0
			return emit, act, rest, true
		}
	}

	return f.emitSliceLocked(emit, flushed), HotkeyNone, nil, false
}

// stepCSIBufLocked advances a buffered CSI (\x1b[...<final>) or SS3
// (\x1bO<final>) escape sequence by one byte. It returns consumed=true when b
// was absorbed into the sequence (and handled=true if a hotkey action fired).
func (f *pasteFilter) stepCSIBufLocked(
	emit []byte,
	b byte,
	restWithCurrent []byte,
	onComplete func(emit, seq, rest []byte) ([]byte, HotkeyAction, []byte, bool),
	onAbort func(emit, rest []byte) ([]byte, HotkeyAction, []byte, bool),
) (outEmit []byte, action HotkeyAction, tail []byte, consumed bool, handled bool) {
	switch {
	case len(f.csiBuf) == 1 && (b == '[' || b == 'O'):
		f.csiBuf = append(f.csiBuf, b)
		f.csiGen++
		return emit, HotkeyNone, nil, true, false
	case len(f.csiBuf) == 2 && f.csiBuf[1] == 'O' && b >= 0x20 && b <= 0x7E:
		f.csiBuf = append(f.csiBuf, b)
		seq := slices.Clone(f.csiBuf)
		f.csiBuf = f.csiBuf[:0]
		f.csiCrossChunk = false
		emit, action, tail, handled = onComplete(emit, seq, restWithCurrent[1:])
		return emit, action, tail, true, handled
	case len(f.csiBuf) >= 2 && f.csiBuf[1] == '[' && ((b >= '0' && b <= '9') || b == ';' || b == ':') && len(f.csiBuf) < maxCSIBufLen-1:
		f.csiBuf = append(f.csiBuf, b)
		f.csiGen++
		return emit, HotkeyNone, nil, true, false
	case len(f.csiBuf) >= 2 && f.csiBuf[1] == '[' && b >= 0x40 && b <= 0x7E:
		f.csiBuf = append(f.csiBuf, b)
		seq := slices.Clone(f.csiBuf)
		f.csiBuf = f.csiBuf[:0]
		f.csiCrossChunk = false
		emit, action, tail, handled = onComplete(emit, seq, restWithCurrent[1:])
		return emit, action, tail, true, handled
	default:
		emit, action, tail, handled = onAbort(emit, restWithCurrent)
		return emit, action, tail, false, handled
	}
}

// FeedAction consumes chunk up to at most the first un-pasted tuiKey or
// reloadKey occurrence. When allowEscHotkey is false (e.g. while modal is open),
// chord/reload/prefix holds are flushed and disabled, tuiKey == 0x1b passes
// through without closing the modal, and for tuiKey != 0x1b a trailing 0x1b
// buffers for CSI/SS3 sequences while upgrading cross-chunk aborted or
// timed-out bare 0x1b to Kitty \x1b[27u so PipeInputBridge cannot coalesce
// Esc + next byte into Alt.
func (f *pasteFilter) FeedAction(chunk []byte, allowEscHotkey bool) (emit []byte, action HotkeyAction, tail []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.prefixCfg.isActive() {
		return f.feedPrefixActionLocked(chunk, allowEscHotkey)
	}

	emit, empty := f.prepareFeedLocked(chunk, allowEscHotkey)
	if empty {
		return emit, HotkeyNone, nil
	}

	hasTwoByteReload := len(f.reloadKey) == 2
	sharedChordPrefix := hasTwoByteReload && f.reloadKey[0] == f.tuiKey

	for i := 0; i < len(chunk); i++ {
		b := chunk[i]
		if f.inPaste {
			emit = f.stepPasteByteLocked(emit, b)
			continue
		}

		if len(f.csiBuf) > 0 {
			var consumed, handled bool
			emit, action, tail, consumed, handled = f.stepCSIBufLocked(
				emit, b, chunk[i:],
				func(em, seq, rest []byte) ([]byte, HotkeyAction, []byte, bool) {
					return f.handleCompleteCSILocked(em, seq, rest, hasTwoByteReload, sharedChordPrefix, allowEscHotkey)
				},
				func(em, rest []byte) ([]byte, HotkeyAction, []byte, bool) {
					return f.flushAbortedCSILocked(em, rest, allowEscHotkey)
				},
			)
			if handled {
				return emit, action, tail
			}
			if consumed {
				continue
			}
		}

		if allowEscHotkey {
			if f.chordHeld && sharedChordPrefix {
				b0 := f.tuiKey
				b1 := f.reloadKey[1]
				if b0 == 0x1b && len(f.heldBytes) <= 1 && (b == '[' || b == 'O') {
					f.chordHeld = false
					f.heldBytes = nil
					f.startCSIBufLocked(allowEscHotkey, 0x1b, b)
					continue
				}
				if b == 0x1b {
					f.startCSIBufLocked(allowEscHotkey, 0x1b)
					continue
				}
				f.chordHeld = false
				f.heldBytes = nil
				if b == b1 {
					f.matchIdx = 0
					return emit, HotkeyReload, chunk[i+1:]
				}
				if b == b0 {
					f.matchIdx = 0
					return emit, HotkeyModal, chunk[i+1:]
				}
				f.matchIdx = 0
				return emit, HotkeyModal, chunk[i:]
			}

			if f.reloadHeld && hasTwoByteReload && !sharedChordPrefix {
				b0 := f.reloadKey[0]
				b1 := f.reloadKey[1]
				if b0 == 0x1b && len(f.heldBytes) <= 1 && (b == '[' || b == 'O') {
					f.reloadHeld = false
					f.heldBytes = nil
					f.startCSIBufLocked(allowEscHotkey, 0x1b, b)
					continue
				}
				if b == 0x1b {
					f.startCSIBufLocked(allowEscHotkey, 0x1b)
					continue
				}
				held := f.takeHeldBytesLocked(b0)
				f.reloadHeld = false
				if b == b1 {
					f.matchIdx = 0
					return emit, HotkeyReload, chunk[i+1:]
				}
				emit = f.emitSliceLocked(emit, held)
			}

			if f.escHeld {
				f.escHeld = false
				if b == '[' || b == 'O' {
					// CSI / SS3 / bracketed paste sequence, not standalone hotkey Esc.
					f.startCSIBufLocked(allowEscHotkey, 0x1b, b)
					continue
				}
				// Standalone 0x1b followed by another byte: trigger hotkey, keep chunk[i:] as tail.
				act := f.escActionLocked()
				f.matchIdx = 0
				return emit, act, chunk[i:]
			}
		}

		if b == 0x1b && f.tuiKey != 0x1b && (!allowEscHotkey || len(f.reloadKey) == 0 || f.reloadKey[0] != 0x1b) {
			f.startCSIBufLocked(allowEscHotkey, 0x1b)
			continue
		}

		if allowEscHotkey && hasTwoByteReload {
			if sharedChordPrefix {
				if b == f.tuiKey {
					f.chordHeld = true
					f.heldBytes = []byte{b}
					f.chordGen++
					continue
				}
			} else {
				if f.tuiKey == 0x1b {
					if b == 0x1b {
						f.escHeld = true
						f.escGen++
						continue
					}
				} else if b == f.tuiKey {
					f.matchIdx = 0
					return emit, HotkeyModal, chunk[i+1:]
				}
				if b == f.reloadKey[0] {
					f.reloadHeld = true
					f.heldBytes = []byte{b}
					f.reloadGen++
					continue
				}
			}
		} else {
			if f.tuiKey == 0x1b {
				if allowEscHotkey && b == 0x1b {
					f.escHeld = true
					f.escGen++
					continue
				}
			} else if b == f.tuiKey {
				f.matchIdx = 0
				return emit, HotkeyModal, chunk[i+1:]
			}
			if allowEscHotkey && len(f.reloadKey) == 1 {
				if f.reloadKey[0] == 0x1b {
					if b == 0x1b {
						f.escHeld = true
						f.escGen++
						continue
					}
				} else if b == f.reloadKey[0] {
					f.matchIdx = 0
					return emit, HotkeyReload, chunk[i+1:]
				}
			}
		}

		emit = f.emitPlainByteLocked(emit, b)
	}
	if len(f.csiBuf) > 0 {
		f.csiCrossChunk = true
	}
	return emit, HotkeyNone, nil
}

func (f *pasteFilter) handleCompleteCSILocked(
	emit, seq, rest []byte,
	hasTwoByteReload, sharedChordPrefix, allowEscHotkey bool,
) ([]byte, HotkeyAction, []byte, bool) {
	if string(seq) == pasteStartSeq {
		if allowEscHotkey {
			if f.chordHeld && sharedChordPrefix {
				f.chordHeld = false
				f.heldBytes = nil
				f.matchIdx = 0
				tail := make([]byte, 0, len(seq)+len(rest))
				tail = append(tail, seq...)
				tail = append(tail, rest...)
				return emit, HotkeyModal, tail, true
			}
			if f.reloadHeld && hasTwoByteReload && !sharedChordPrefix {
				f.reloadHeld = false
				held := f.takeHeldBytesLocked(f.reloadKey[0])
				emit = append(emit, held...)
				f.advanceMatchSlice(held, pasteStartSeq)
			}
		}
		f.inPaste = true
		f.matchIdx = 0
		emit = append(emit, seq...)
		return emit, HotkeyNone, nil, false
	}

	keyByte, isCtrl, isRelease, ok := parseCSIKeySeq(seq)

	if !allowEscHotkey {
		if ok && isCtrl && !isRelease && keyByte == f.tuiKey && f.tuiKey != 0x1b {
			f.matchIdx = 0
			return emit, HotkeyModal, rest, true
		}
		return f.emitSliceLocked(emit, seq), HotkeyNone, nil, false
	}

	if f.chordHeld && sharedChordPrefix {
		if isRelease {
			return emit, HotkeyNone, nil, false
		}
		f.chordHeld = false
		f.heldBytes = nil
		f.matchIdx = 0
		if ok {
			if keyByte == f.reloadKey[1] {
				return emit, HotkeyReload, rest, true
			}
			if keyByte == f.tuiKey {
				return emit, HotkeyModal, rest, true
			}
		}
		tail := make([]byte, 0, len(seq)+len(rest))
		tail = append(tail, seq...)
		tail = append(tail, rest...)
		return emit, HotkeyModal, tail, true
	}

	if f.reloadHeld && hasTwoByteReload && !sharedChordPrefix {
		if isRelease {
			return emit, HotkeyNone, nil, false
		}
		held := f.takeHeldBytesLocked(f.reloadKey[0])
		f.reloadHeld = false
		if ok && keyByte == f.reloadKey[1] {
			f.matchIdx = 0
			return emit, HotkeyReload, rest, true
		}
		emit = append(emit, held...)
		f.advanceMatchSlice(held, pasteStartSeq)
		if ok && isCtrl {
			if keyByte == f.tuiKey {
				f.matchIdx = 0
				return emit, HotkeyModal, rest, true
			}
			if keyByte == f.reloadKey[0] {
				f.reloadHeld = true
				f.heldBytes = seq
				f.reloadGen++
				return emit, HotkeyNone, nil, false
			}
		}
		emit = append(emit, seq...)
		f.advanceMatchSlice(seq, pasteStartSeq)
		return emit, HotkeyNone, nil, false
	}

	if ok && isCtrl && !isRelease {
		switch {
		case hasTwoByteReload && sharedChordPrefix:
			if keyByte == f.tuiKey {
				f.chordHeld = true
				f.heldBytes = seq
				f.chordGen++
				return emit, HotkeyNone, nil, false
			}
		case hasTwoByteReload:
			if keyByte == f.tuiKey {
				f.matchIdx = 0
				return emit, HotkeyModal, rest, true
			}
			if keyByte == f.reloadKey[0] {
				f.reloadHeld = true
				f.heldBytes = seq
				f.reloadGen++
				return emit, HotkeyNone, nil, false
			}
		default:
			if keyByte == f.tuiKey {
				f.matchIdx = 0
				return emit, HotkeyModal, rest, true
			}
			if len(f.reloadKey) == 1 && keyByte == f.reloadKey[0] {
				f.matchIdx = 0
				return emit, HotkeyReload, rest, true
			}
		}
	}

	emit = append(emit, seq...)
	f.advanceMatchSlice(seq, pasteStartSeq)
	return emit, HotkeyNone, nil, false
}

func normalizeActionKey(k byte) byte {
	if k >= 'A' && k <= 'Z' {
		return k + ('a' - 'A')
	}
	if k >= 0x01 && k <= 0x1A {
		return 'a' + k - 1
	}
	return k
}

func (f *pasteFilter) matchDirectChordLocked(k byte) (HotkeyAction, bool) {
	for _, b := range f.prefixCfg.Bindings {
		if b.IsDirectChord && b.Key == k {
			return b.Action, true
		}
	}
	return HotkeyNone, false
}

func (f *pasteFilter) matchPrefixBindingLocked(k byte) (HotkeyAction, bool) {
	nk := normalizeActionKey(k)
	for _, b := range f.prefixCfg.Bindings {
		if !b.IsDirectChord && b.Key == nk {
			return b.Action, true
		}
	}
	return HotkeyNone, false
}

func (f *pasteFilter) isPrefixKeyLocked(k byte) bool {
	return f.prefixCfg.Enabled && f.prefixCfg.PrefixKey != 0 && k == f.prefixCfg.PrefixKey
}

func (f *pasteFilter) feedPrefixActionLocked(chunk []byte, allowEscHotkey bool) (emit []byte, action HotkeyAction, tail []byte) {
	emit, empty := f.prepareFeedLocked(chunk, allowEscHotkey)
	if empty {
		return emit, HotkeyNone, nil
	}

	for i := 0; i < len(chunk); i++ {
		b := chunk[i]
		if f.inPaste {
			emit = f.stepPasteByteLocked(emit, b)
			continue
		}

		if len(f.csiBuf) > 0 {
			var consumed, handled bool
			emit, action, tail, consumed, handled = f.stepCSIBufLocked(
				emit, b, chunk[i:],
				func(em, seq, rest []byte) ([]byte, HotkeyAction, []byte, bool) {
					return f.handlePrefixCSILocked(em, seq, rest, allowEscHotkey)
				},
				func(em, rest []byte) ([]byte, HotkeyAction, []byte, bool) {
					return f.flushPrefixAbortedCSILocked(em, rest, allowEscHotkey)
				},
			)
			if handled {
				return emit, action, tail
			}
			if consumed {
				continue
			}
		}

		if b == 0x1b && (allowEscHotkey || f.tuiKey != 0x1b) {
			f.startCSIBufLocked(allowEscHotkey, 0x1b)
			continue
		}

		if allowEscHotkey {
			if f.prefixHeld {
				f.prefixHeld = false
				if f.isPrefixKeyLocked(b) {
					emit = append(emit, f.prefixCfg.PrefixKey)
					f.advanceMatch(f.prefixCfg.PrefixKey, pasteStartSeq)
					continue
				}
				if act, matched := f.matchPrefixBindingLocked(b); matched {
					f.matchIdx = 0
					return emit, act, chunk[i+1:]
				}
				// Unbound key cancels prefix mode without leaking prefix or key.
				continue
			}
			if act, matched := f.matchDirectChordLocked(b); matched {
				f.matchIdx = 0
				return emit, act, chunk[i+1:]
			}
			if f.isPrefixKeyLocked(b) {
				f.prefixHeld = true
				f.prefixGen++
				continue
			}
		} else if b != 0x1b && b == f.tuiKey {
			if act, matched := f.matchDirectChordLocked(b); matched && act == HotkeyModal {
				f.matchIdx = 0
				return emit, act, chunk[i+1:]
			}
		}

		emit = f.emitPlainByteLocked(emit, b)
	}
	if len(f.csiBuf) > 0 {
		f.csiCrossChunk = true
	}
	return emit, HotkeyNone, nil
}

func (f *pasteFilter) handlePrefixCSILocked(emit, seq, rest []byte, allowEscHotkey bool) ([]byte, HotkeyAction, []byte, bool) {
	if string(seq) == pasteStartSeq {
		f.prefixHeld = false
		f.inPaste = true
		f.matchIdx = 0
		emit = append(emit, seq...)
		return emit, HotkeyNone, nil, false
	}

	keyByte, isCtrl, isRelease, ok := parseCSIKeySeq(seq)

	if !allowEscHotkey {
		if ok && isCtrl && !isRelease && keyByte != 0x1b && keyByte == f.tuiKey {
			if act, matched := f.matchDirectChordLocked(keyByte); matched && act == HotkeyModal {
				f.matchIdx = 0
				return emit, act, rest, true
			}
		}
		return f.emitSliceLocked(emit, seq), HotkeyNone, nil, false
	}

	if f.prefixHeld {
		if isRelease {
			return emit, HotkeyNone, nil, false
		}
		f.prefixHeld = false
		if ok && isCtrl && f.isPrefixKeyLocked(keyByte) {
			emit = append(emit, f.prefixCfg.PrefixKey)
			f.advanceMatch(f.prefixCfg.PrefixKey, pasteStartSeq)
			return emit, HotkeyNone, nil, false
		}
		if ok {
			if act, matched := f.matchPrefixBindingLocked(keyByte); matched {
				f.matchIdx = 0
				return emit, act, rest, true
			}
		}
		// Unbound CSI key cancels prefix mode without leaking prefix or key.
		return emit, HotkeyNone, nil, false
	}

	if ok && isCtrl && !isRelease {
		if act, matched := f.matchDirectChordLocked(keyByte); matched {
			f.matchIdx = 0
			return emit, act, rest, true
		}
		if f.isPrefixKeyLocked(keyByte) {
			f.prefixHeld = true
			f.prefixGen++
			return emit, HotkeyNone, nil, false
		}
	}

	return f.emitSliceLocked(emit, seq), HotkeyNone, nil, false
}

func (f *pasteFilter) flushPrefixAbortedCSILocked(emit, rest []byte, allowEscHotkey bool) ([]byte, HotkeyAction, []byte, bool) {
	crossChunk := f.csiCrossChunk
	f.csiCrossChunk = false
	flushed := slices.Clone(f.csiBuf)
	f.csiBuf = f.csiBuf[:0]

	if !allowEscHotkey {
		return f.flushModalAbortedCSILocked(emit, flushed, crossChunk), HotkeyNone, nil, false
	}

	if len(flushed) == 1 && flushed[0] == 0x1b {
		if f.prefixHeld {
			f.prefixHeld = false
			if f.isPrefixKeyLocked(0x1b) {
				emit = append(emit, 0x1b)
				f.advanceMatch(0x1b, pasteStartSeq)
			}
			// Standalone Esc cancels prefix mode (swallow 0x1b).
			return emit, HotkeyNone, nil, false
		}
		if act, matched := f.matchDirectChordLocked(0x1b); matched {
			f.matchIdx = 0
			return emit, act, rest, true
		}
		if f.isPrefixKeyLocked(0x1b) {
			f.prefixHeld = true
			f.prefixGen++
			return emit, HotkeyNone, nil, false
		}
	} else if f.prefixHeld {
		f.prefixHeld = false
		return emit, HotkeyNone, nil, false
	}

	return f.emitSliceLocked(emit, flushed), HotkeyNone, nil, false
}

func (f *pasteFilter) flushPendingPrefixCSILocked(seq []byte) (emit []byte, action HotkeyAction, tail []byte, ok bool) {
	if f.prefixHeld {
		f.prefixHeld = false
		if len(seq) == 1 && seq[0] == 0x1b && f.isPrefixKeyLocked(0x1b) {
			f.advanceMatch(0x1b, pasteStartSeq)
			return []byte{0x1b}, HotkeyNone, nil, true
		}
		// Standalone Esc or partial CSI cancels prefix mode cleanly.
		return nil, HotkeyNone, nil, true
	}
	if len(seq) == 1 && seq[0] == 0x1b {
		if act, matched := f.matchDirectChordLocked(0x1b); matched {
			f.matchIdx = 0
			return nil, act, nil, true
		}
		if f.isPrefixKeyLocked(0x1b) {
			f.prefixHeld = true
			f.prefixGen++
			return nil, HotkeyNone, nil, true
		}
	}
	f.advanceMatchSlice(seq, pasteStartSeq)
	return seq, HotkeyNone, nil, true
}

// advanceMatchSlice steps advanceMatch across a slice of bytes.
func (f *pasteFilter) advanceMatchSlice(bs []byte, pattern string) {
	for _, b := range bs {
		f.advanceMatch(b, pattern)
	}
}

// advanceMatch steps a KMP-equivalent prefix matcher over pattern (whose first
// byte 0x1b never repeats at indices 1..len-1).
func (f *pasteFilter) advanceMatch(b byte, pattern string) {
	if b == pattern[f.matchIdx] {
		f.matchIdx++
		return
	}
	if b == pattern[0] {
		f.matchIdx = 1
		return
	}
	f.matchIdx = 0
}

// parseCSIKeySeq parses a complete CSI sequence (\x1b[...<final>) for Kitty
// CSI u or xterm modifyOtherKeys key events.
func parseCSIKeySeq(seq []byte) (keyByte byte, isCtrl bool, isRelease bool, ok bool) {
	if len(seq) < 4 || seq[0] != 0x1b || seq[1] != '[' {
		return 0, false, false, false
	}
	final := seq[len(seq)-1]
	body := string(seq[2 : len(seq)-1])
	switch final {
	case 'u':
		return parseKittyCSIu(body)
	case '~':
		return parseModifyOtherKeys(body)
	default:
		return 0, false, false, false
	}
}

func parseKittyCSIu(body string) (keyByte byte, isCtrl bool, isRelease bool, ok bool) {
	params := strings.Split(body, ";")
	if len(params) < 1 || len(params) > 3 {
		return 0, false, false, false
	}
	cpFields := strings.Split(params[0], ":")
	if len(cpFields) > 3 {
		return 0, false, false, false
	}
	cp, cpOK := parseUintParam(cpFields[0])
	if !cpOK {
		return 0, false, false, false
	}
	for _, extra := range cpFields[1:] {
		if extra != "" {
			if _, extraOK := parseUintParam(extra); !extraOK {
				return 0, false, false, false
			}
		}
	}

	mod := 1
	event := 1
	if len(params) >= 2 && params[1] != "" {
		modFields := strings.Split(params[1], ":")
		if len(modFields) > 2 {
			return 0, false, false, false
		}
		if modFields[0] != "" {
			m, mOK := parseUintParam(modFields[0])
			if !mOK || m < 1 {
				return 0, false, false, false
			}
			mod = m
		}
		if len(modFields) == 2 && modFields[1] != "" {
			ev, evOK := parseUintParam(modFields[1])
			if !evOK {
				return 0, false, false, false
			}
			event = ev
		}
	}
	if len(params) == 3 && params[2] != "" {
		for _, tField := range strings.Split(params[2], ":") {
			if _, tOK := parseUintParam(tField); !tOK {
				return 0, false, false, false
			}
		}
	}

	isRelease = event == 3
	activeMods := (mod - 1) &^ (64 | 128)
	keyByte, isCtrl, _, ok = mapCSICodepoint(cp, activeMods, isRelease)
	// Preserve isRelease even for non-ASCII/modifier keys (e.g. Left Control
	// \x1b[57442;1:3u) so held prefix/reload chords ignore key-release events.
	return keyByte, isCtrl, isRelease, ok
}

func parseModifyOtherKeys(body string) (keyByte byte, isCtrl bool, isRelease bool, ok bool) {
	params := strings.Split(body, ";")
	if len(params) != 3 || params[0] != "27" {
		return 0, false, false, false
	}
	mod, mOK := parseUintParam(params[1])
	if !mOK || mod < 1 {
		return 0, false, false, false
	}
	cp, cpOK := parseUintParam(params[2])
	if !cpOK {
		return 0, false, false, false
	}
	activeMods := (mod - 1) &^ (64 | 128)
	if activeMods != 4 && activeMods != 5 {
		return 0, false, false, false
	}
	return mapCSICodepoint(cp, activeMods, false)
}

func mapCSICodepoint(cp, activeMods int, isRelease bool) (keyByte byte, isCtrl bool, release bool, ok bool) {
	if cp < 0 || cp > 0x7F {
		return 0, false, false, false
	}
	ch := byte(cp)
	if ch >= 'A' && ch <= 'Z' {
		ch += 'a' - 'A'
	}
	switch activeMods {
	case 4:
		switch {
		case ch >= 'a' && ch <= 'z':
			return ch - 'a' + 1, true, isRelease, true
		case ch == '[' || ch == '\\' || ch == ']' || ch == '^' || ch == '_':
			return ch - '@', true, isRelease, true
		case ch == '6':
			return 0x1e, true, isRelease, true
		case ch == '-':
			return 0x1f, true, isRelease, true
		default:
			return 0, false, false, false
		}
	case 5: // Ctrl|Shift
		switch ch {
		case '6', '^':
			return 0x1e, true, isRelease, true
		case '-', '_':
			return 0x1f, true, isRelease, true
		default:
			return 0, false, false, false
		}
	case 0, 1:
		switch ch {
		case 0x1b, 0x0d, 0x09, 0x7f, ' ':
			return ch, false, isRelease, true
		}
		if ch < 0x21 || ch > 0x7E {
			return 0, false, false, false
		}
		return ch, false, isRelease, true
	default:
		return 0, false, false, false
	}
}

func parseUintParam(s string) (int, bool) {
	if s == "" || len(s) > 7 {
		return 0, false
	}
	val := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		val = val*10 + int(c-'0')
	}
	return val, true
}

// modalInputReader bridges chunks pushed by the host's single stdin goroutine
// into a non-blocking, immediately cancelable io.Reader for BubbleTea.
type modalInputReader struct {
	ctx      context.Context
	closedCh chan struct{}
	ch       chan []byte
	mu       sync.Mutex
	buf      []byte
	done     bool
}

func newModalInputReader(ctx context.Context) *modalInputReader {
	return &modalInputReader{
		ctx:      ctx,
		closedCh: make(chan struct{}),
		ch:       make(chan []byte, 64),
	}
}

func (r *modalInputReader) Push(p []byte) {
	if len(p) == 0 {
		return
	}
	cp := make([]byte, len(p))
	copy(cp, p)
	select {
	case <-r.ctx.Done():
	case <-r.closedCh:
	case r.ch <- cp:
	}
}

func (r *modalInputReader) Close() {
	r.mu.Lock()
	if !r.done {
		r.done = true
		close(r.closedCh)
	}
	r.mu.Unlock()
}

func (r *modalInputReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	if len(r.buf) > 0 {
		n := copy(p, r.buf)
		r.buf = r.buf[n:]
		r.mu.Unlock()
		return n, nil
	}
	r.mu.Unlock()

	select {
	case <-r.ctx.Done():
		return 0, io.EOF
	case <-r.closedCh:
		return 0, io.EOF
	case chunk := <-r.ch:
		n := copy(p, chunk)
		if n < len(chunk) {
			r.mu.Lock()
			r.buf = append(r.buf[:0], chunk[n:]...)
			r.mu.Unlock()
		}
		return n, nil
	}
}

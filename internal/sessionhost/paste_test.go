package sessionhost

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPasteFilter_SplitBracketedPaste1ByteChunks(t *testing.T) {
	t.Parallel()

	pf := newPasteFilter(0x1D)
	stream := []byte("\x1b[200~hello\x1dworld\x1b[201~after")
	var emitted []byte

	for _, b := range stream {
		emit, hotkey, tail := pf.Feed([]byte{b})
		if hotkey {
			t.Fatalf("unexpected hotkey inside/around paste (emitted=%q, tail=%q)", emitted, tail)
		}
		emitted = append(emitted, emit...)
	}
	if !bytes.Equal(emitted, stream) {
		t.Fatalf("emitted = %q, want %q", emitted, stream)
	}
	if pf.InPaste() {
		t.Fatal("filter still in paste state after pasteEnd")
	}

	// Subsequent hotkey outside paste triggers immediately.
	emit, hotkey, tail := pf.Feed([]byte{'x', 0x1D, '\n'})
	if !hotkey {
		t.Fatal("expected hotkey after paste ended")
	}
	if string(emit) != "x" || string(tail) != "\n" {
		t.Fatalf("emit=%q tail=%q, want \"x\", \"\\n\"", emit, tail)
	}
}

func TestPasteFilter_CustomTUIKeyAndMismatchRecovery(t *testing.T) {
	t.Parallel()

	pf := newPasteFilter(0x0B) // ctrl+k
	// Partial pasteStart aborted by a new pasteStart: \x1b[20\x1b[200~<0x0B>\x1b[201~
	chunk := []byte("\x1b[20\x1b[200~a\x0bb\x1b[201~")
	emit, hotkey, _ := pf.Feed(chunk)
	if hotkey {
		t.Fatal("0x0B inside paste after mismatch recovery should not trigger hotkey")
	}
	if !bytes.Equal(emit, chunk) {
		t.Fatalf("emit = %q, want %q", emit, chunk)
	}

	// Default 0x1D must pass straight through when custom key is 0x0B.
	emit2, hotkey2, _ := pf.Feed([]byte{0x1D, '\n'})
	if hotkey2 || !bytes.Equal(emit2, []byte{0x1D, '\n'}) {
		t.Fatalf("default 0x1D should pass through when tuiKey=0x0B; got emit=%q hotkey=%v", emit2, hotkey2)
	}
}

func TestPasteFilter_EscTUIKeyDisambiguation(t *testing.T) {
	t.Parallel()

	pf := newPasteFilter(0x1b)
	// CSI sequence starting with \x1b[ must pass through without triggering hotkey.
	emit, hotkey, _ := pf.Feed([]byte("\x1b[A"))
	if hotkey || string(emit) != "\x1b[A" {
		t.Fatalf("CSI sequence got emit=%q hotkey=%v", emit, hotkey)
	}

	// Standalone 0x1b flushed on timeout triggers hotkey.
	emit, hotkey, _ = pf.Feed([]byte{0x1b})
	if hotkey || len(emit) != 0 || !pf.HasPendingEsc() {
		t.Fatalf("expected held esc; got emit=%q hotkey=%v held=%v", emit, hotkey, pf.HasPendingEsc())
	}
	if !pf.FlushPendingEsc() {
		t.Fatal("expected FlushPendingEsc to return true")
	}
}

func TestModalInputReader_CancelUnblocksImmediately(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	r := newModalInputReader(ctx)

	r.Push([]byte("abc"))
	buf := make([]byte, 2)
	n, err := r.Read(buf)
	if err != nil || n != 2 || string(buf) != "ab" {
		t.Fatalf("first Read = (%q, %v), want \"ab\"", buf[:n], err)
	}
	n, err = r.Read(buf)
	if err != nil || n != 1 || string(buf[:1]) != "c" {
		t.Fatalf("second Read = (%q, %v), want \"c\"", buf[:n], err)
	}

	done := make(chan error, 1)
	go func() {
		_, rerr := r.Read(buf)
		done <- rerr
	}()
	cancel()

	select {
	case rerr := <-done:
		if rerr != io.EOF {
			t.Fatalf("canceled Read err = %v, want io.EOF", rerr)
		}
	case <-time.After(time.Second):
		t.Fatal("Read did not unblock promptly on context cancel")
	}
	r.Close()
}

func TestModalInputReader_ConcurrentPushReadCancelCloseRace(t *testing.T) {
	t.Parallel()

	for range 40 {
		ctx, cancel := context.WithCancel(context.Background())
		r := newModalInputReader(ctx)

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 16)
			for {
				if _, err := r.Read(buf); err != nil {
					return
				}
			}
		}()

		for w := range 4 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				payload := []byte{byte('a' + id), 'b', 'c'}
				for range 30 {
					r.Push(payload)
				}
			}(w)
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			r.Close()
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			cancel()
		}()

		wg.Wait()
	}
}

func TestPasteFilter_EscTUIKeyConcurrentRaceAndModalBypass(t *testing.T) {
	t.Parallel()

	pf := newPasteFilter(0x1b)

	// In modal mode (allowEscHotkey=false), standalone 0x1b must pass through immediately
	// without being held, while bracketed paste tracking remains functional.
	emit, hotkey, tail := pf.FeedMode([]byte{0x1b}, false)
	if hotkey || len(tail) != 0 || !bytes.Equal(emit, []byte{0x1b}) || pf.HasPendingEsc() {
		t.Fatalf("modal FeedMode(0x1b) = (%q, %v, %q) pending=%v, want ([0x1b], false, nil) pending=false",
			emit, hotkey, tail, pf.HasPendingEsc())
	}

	pasteChunk := []byte("\x1b[200~abc\x1bdef\x1b[201~")
	emitP, hotkeyP, _ := pf.FeedMode(pasteChunk, false)
	if hotkeyP || !bytes.Equal(emitP, pasteChunk) || pf.InPaste() {
		t.Fatalf("modal paste tracking failed: emit=%q hotkey=%v inPaste=%v", emitP, hotkeyP, pf.InPaste())
	}

	// Concurrent FeedMode + PendingEscGen + FlushPendingEscGen under -race.
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 100 {
				if (id+i)%2 == 0 {
					_, _, _ = pf.FeedMode([]byte{0x1b}, true)
					if pending, gen := pf.PendingEscGen(); pending {
						_ = pf.FlushPendingEscGen(gen)
					}
				} else {
					_, _, _ = pf.FeedMode([]byte{'x'}, (i%3) != 0)
					_ = pf.FlushPendingEsc()
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestPasteFilter_ReloadKey_SingleByteAndBracketedPaste(t *testing.T) {
	t.Parallel()

	pf := newPasteFilterWithReload(0x1D, []byte{0x1C}) // ctrl+] modal, ctrl+\ reload

	// Inside bracketed paste, 0x1C passes through without triggering reload.
	paste := []byte("\x1b[200~abc\x1cdef\x1b[201~")
	emit, act, tail := pf.FeedAction(paste, true)
	if act != HotkeyNone || !bytes.Equal(emit, paste) || len(tail) != 0 {
		t.Fatalf("inside paste got emit=%q act=%v tail=%q", emit, act, tail)
	}

	// Outside paste, 0x1C triggers HotkeyReload.
	emit, act, tail = pf.FeedAction([]byte{'x', 0x1C, 'y'}, true)
	if act != HotkeyReload || string(emit) != "x" || string(tail) != "y" {
		t.Fatalf("outside paste got emit=%q act=%v tail=%q, want x/HotkeyReload/y", emit, act, tail)
	}

	// tuiKey still triggers HotkeyModal.
	emit, act, tail = pf.FeedAction([]byte{'a', 0x1D, 'b'}, true)
	if act != HotkeyModal || string(emit) != "a" || string(tail) != "b" {
		t.Fatalf("tuiKey got emit=%q act=%v tail=%q, want a/HotkeyModal/b", emit, act, tail)
	}

	// While modal is open (allowEscHotkey=false), reloadKey is not intercepted.
	emit, act, tail = pf.FeedAction([]byte{0x1C}, false)
	if act != HotkeyNone || !bytes.Equal(emit, []byte{0x1C}) || len(tail) != 0 {
		t.Fatalf("modal reloadKey got emit=%q act=%v tail=%q", emit, act, tail)
	}
}

func TestPasteFilter_ReloadKey_TwoByteNonTUIPrefix(t *testing.T) {
	t.Parallel()

	pf := newPasteFilterWithReload(0x1D, []byte{0x01, 0x12}) // ctrl+a > ctrl+r

	// Split chunk match: 0x01 held, then 0x12 completes HotkeyReload.
	emit, act, tail := pf.FeedAction([]byte{'z', 0x01}, true)
	if act != HotkeyNone || string(emit) != "z" || len(tail) != 0 {
		t.Fatalf("prefix chunk got emit=%q act=%v tail=%q", emit, act, tail)
	}
	pending, gen := pf.PendingReloadGen()
	if !pending {
		t.Fatal("expected PendingReloadGen()=true after 0x01")
	}
	emit, act, tail = pf.FeedAction([]byte{0x12, 'k'}, true)
	if act != HotkeyReload || len(emit) != 0 || string(tail) != "k" {
		t.Fatalf("second chunk got emit=%q act=%v tail=%q, want ''/HotkeyReload/k", emit, act, tail)
	}
	if pf.FlushPendingReloadGen(gen); true {
		if p2, _ := pf.PendingReloadGen(); p2 {
			t.Fatal("expected PendingReloadGen()=false after match")
		}
	}

	// Mismatch flushes held 0x01 and processes next byte normally (including re-arming 0x01 or matching tuiKey).
	_, _, _ = pf.FeedAction([]byte{0x01}, true)
	emit, act, tail = pf.FeedAction([]byte{0x01, 0x12}, true)
	if act != HotkeyReload || !bytes.Equal(emit, []byte{0x01}) || len(tail) != 0 {
		t.Fatalf("0x01+0x01+0x12 got emit=%q act=%v tail=%q, want [0x01]/HotkeyReload/nil", emit, act, tail)
	}

	// Mismatch followed by tuiKey flushes 0x01 and triggers HotkeyModal.
	emit, act, tail = pf.FeedAction([]byte{0x01, 0x1D, 'm'}, true)
	if act != HotkeyModal || !bytes.Equal(emit, []byte{0x01}) || string(tail) != "m" {
		t.Fatalf("0x01+tuiKey got emit=%q act=%v tail=%q", emit, act, tail)
	}

	// Timeout flush emits 0x01.
	_, act, _ = pf.FeedAction([]byte{0x01}, true)
	if act != HotkeyNone {
		t.Fatalf("act = %v, want HotkeyNone", act)
	}
	_, gen = pf.PendingReloadGen()
	b0, ok := pf.FlushPendingReloadGen(gen)
	if !ok || b0 != 0x01 {
		t.Fatalf("FlushPendingReloadGen = (0x%02x, %v), want (0x01, true)", b0, ok)
	}
}

func TestPasteFilter_ReloadKey_SharedTUIPrefix(t *testing.T) {
	t.Parallel()

	pf := newPasteFilterWithReload(0x1D, []byte{0x1D, 'r'}) // ctrl+] modal, ctrl+]>r reload

	// ctrl+] then 'r' across chunks -> HotkeyReload.
	emit, act, tail := pf.FeedAction([]byte{0x1D}, true)
	if act != HotkeyNone || len(emit) != 0 || len(tail) != 0 {
		t.Fatalf("prefix 0x1D got emit=%q act=%v tail=%q", emit, act, tail)
	}
	pending, gen := pf.PendingChordGen()
	if !pending {
		t.Fatal("expected PendingChordGen()=true")
	}
	emit, act, tail = pf.FeedAction([]byte{'r', 'x'}, true)
	if act != HotkeyReload || len(emit) != 0 || string(tail) != "x" {
		t.Fatalf("0x1D+r got emit=%q act=%v tail=%q", emit, act, tail)
	}
	if pf.FlushPendingChordGen(gen) {
		t.Fatal("stale chord timer flushed after match")
	}

	// ctrl+] twice -> HotkeyModal (consumes second 0x1D).
	emit, act, tail = pf.FeedAction([]byte{0x1D, 0x1D, 'a'}, true)
	if act != HotkeyModal || len(emit) != 0 || string(tail) != "a" {
		t.Fatalf("0x1D+0x1D got emit=%q act=%v tail=%q, want ''/HotkeyModal/a", emit, act, tail)
	}

	// ctrl+] followed by another byte -> HotkeyModal preserving that byte in tail.
	emit, act, tail = pf.FeedAction([]byte{0x1D, 'q'}, true)
	if act != HotkeyModal || len(emit) != 0 || string(tail) != "q" {
		t.Fatalf("0x1D+q got emit=%q act=%v tail=%q, want ''/HotkeyModal/q", emit, act, tail)
	}

	// ctrl+] timeout -> HotkeyModal via FlushPendingChordGen.
	_, act, _ = pf.FeedAction([]byte{0x1D}, true)
	if act != HotkeyNone {
		t.Fatalf("act = %v, want HotkeyNone", act)
	}
	_, gen = pf.PendingChordGen()
	if !pf.FlushPendingChordGen(gen) {
		t.Fatal("expected FlushPendingChordGen to return true")
	}

	// Esc tuiKey + chord (ctrl+[>r) still lets CSI \x1b[A pass through.
	escPF := newPasteFilterWithReload(0x1b, []byte{0x1b, 'r'})
	emit, act, _ = escPF.FeedAction([]byte("\x1b[A"), true)
	if act != HotkeyNone || string(emit) != "\x1b[A" {
		t.Fatalf("CSI under esc chord got emit=%q act=%v", emit, act)
	}
}

func TestPasteFilter_KittyCSIuAndModifyOtherKeys(t *testing.T) {
	t.Parallel()

	// ctrl+p (0x10) via Kitty CSI u.
	pf := newPasteFilter(0x10)
	emit, act, tail := pf.FeedAction([]byte("ab\x1b[112;5ucd"), true)
	if act != HotkeyModal || string(emit) != "ab" || string(tail) != "cd" {
		t.Fatalf("Kitty ctrl+p got emit=%q act=%v tail=%q, want ab/HotkeyModal/cd", emit, act, tail)
	}

	// Lock modifiers (CapsLock=64 -> mod = 1+4+64 = 69) and press/repeat events.
	emit, act, tail = pf.FeedAction([]byte("\x1b[112;69:1u"), true)
	if act != HotkeyModal || len(emit) != 0 || len(tail) != 0 {
		t.Fatalf("Kitty ctrl+p+capslock got emit=%q act=%v tail=%q", emit, act, tail)
	}

	// Key release outside chord must pass through untouched.
	emit, act, tail = pf.FeedAction([]byte("\x1b[112;5:3u"), true)
	if act != HotkeyNone || string(emit) != "\x1b[112;5:3u" || len(tail) != 0 {
		t.Fatalf("Kitty release got emit=%q act=%v tail=%q", emit, act, tail)
	}

	// Split CSI sequence across reads.
	emit, act, tail = pf.FeedAction([]byte("\x1b[112;"), true)
	if act != HotkeyNone || len(emit) != 0 || len(tail) != 0 {
		t.Fatalf("split CSI part 1 got emit=%q act=%v tail=%q", emit, act, tail)
	}
	emit, act, tail = pf.FeedAction([]byte("5u!"), true)
	if act != HotkeyModal || len(emit) != 0 || string(tail) != "!" {
		t.Fatalf("split CSI part 2 got emit=%q act=%v tail=%q", emit, act, tail)
	}

	// xterm modifyOtherKeys: ctrl+p -> \x1b[27;5;112~
	emit, act, tail = pf.FeedAction([]byte("x\x1b[27;5;112~y"), true)
	if act != HotkeyModal || string(emit) != "x" || string(tail) != "y" {
		t.Fatalf("modifyOtherKeys ctrl+p got emit=%q act=%v tail=%q", emit, act, tail)
	}

	// Kitty CSI u inside bracketed paste must not trigger hotkey.
	paste := []byte("\x1b[200~\x1b[112;5u\x1b[201~")
	emit, act, tail = pf.FeedAction(paste, true)
	if act != HotkeyNone || !bytes.Equal(emit, paste) || len(tail) != 0 {
		t.Fatalf("Kitty inside paste got emit=%q act=%v tail=%q", emit, act, tail)
	}
}

func TestPasteFilter_KittyCSIuReloadChord(t *testing.T) {
	t.Parallel()

	// Non-TUI prefix: tuiKey=ctrl+p (0x10), reloadKey=ctrl+b>r ([0x02, 'r']).
	pf := newPasteFilterWithReload(0x10, []byte{0x02, 'r'})

	// \x1b[98;5:1u + \x1b[98;5:3u (release swallowed) + 'r' -> HotkeyReload.
	emit, act, tail := pf.FeedAction([]byte("\x1b[98;5:1u\x1b[98;5:3ur!"), true)
	if act != HotkeyReload || len(emit) != 0 || string(tail) != "!" {
		t.Fatalf("chord with release + raw r got emit=%q act=%v tail=%q", emit, act, tail)
	}

	// \x1b[98;5:1u + \x1b[98;5:3u + \x1b[114;1:1u -> HotkeyReload.
	emit, act, tail = pf.FeedAction([]byte("\x1b[98;5:1u\x1b[98;5:3u\x1b[114;1:1u?"), true)
	if act != HotkeyReload || len(emit) != 0 || string(tail) != "?" {
		t.Fatalf("chord with release + CSI r got emit=%q act=%v tail=%q", emit, act, tail)
	}

	// Bare B release \x1b[98;1:3u between ctrl+b and CSI r.
	emit, act, tail = pf.FeedAction([]byte("\x1b[98;5:1u\x1b[98;1:3u\x1b[114u"), true)
	if act != HotkeyReload || len(emit) != 0 || len(tail) != 0 {
		t.Fatalf("chord with bare B release + CSI r got emit=%q act=%v tail=%q", emit, act, tail)
	}

	// Chord mismatch flushes original CSI bytes (\x1b[98;5u) to child PTY.
	emit, act, tail = pf.FeedAction([]byte("\x1b[98;5ux"), true)
	if act != HotkeyNone || string(emit) != "\x1b[98;5ux" || len(tail) != 0 {
		t.Fatalf("chord mismatch got emit=%q act=%v tail=%q", emit, act, tail)
	}

	// Chord timeout flushes original CSI bytes (\x1b[98;5u).
	emit, act, _ = pf.FeedAction([]byte("\x1b[98;5u"), true)
	if act != HotkeyNone || len(emit) != 0 {
		t.Fatalf("prefix hold got emit=%q act=%v", emit, act)
	}
	pending, gen := pf.PendingReloadGen()
	if !pending {
		t.Fatal("expected PendingReloadGen()=true")
	}
	held, ok := pf.FlushPendingReloadBytesGen(gen)
	if !ok || string(held) != "\x1b[98;5u" {
		t.Fatalf("FlushPendingReloadBytesGen = (%q, %v), want (\\x1b[98;5u, true)", held, ok)
	}

	// Shared TUI prefix: tuiKey=ctrl+b (0x02), reloadKey=ctrl+b>r ([0x02, 'r']).
	sharedPF := newPasteFilterWithReload(0x02, []byte{0x02, 'r'})
	emit, act, tail = sharedPF.FeedAction([]byte("\x1b[98;5:1u\x1b[98;5:3u\x1b[114;1:1uz"), true)
	if act != HotkeyReload || len(emit) != 0 || string(tail) != "z" {
		t.Fatalf("shared prefix Kitty chord got emit=%q act=%v tail=%q", emit, act, tail)
	}

	// Shared TUI prefix double ctrl+b via Kitty -> HotkeyModal.
	emit, act, tail = sharedPF.FeedAction([]byte("\x1b[98;5:1u\x1b[98;5:3u\x1b[98;5:1um"), true)
	if act != HotkeyModal || len(emit) != 0 || string(tail) != "m" {
		t.Fatalf("shared prefix double Kitty ctrl+b got emit=%q act=%v tail=%q", emit, act, tail)
	}
}

func defaultTestPrefixConfig() PrefixConfig {
	return PrefixConfig{
		Enabled:   true,
		PrefixKey: 0x02, // ctrl+b
		Bindings: []ActionBindingSpec{
			{Action: HotkeyModal, Key: 'm'},
			{Action: HotkeyCapabilities, Key: 'c'},
			{Action: HotkeySandbox, Key: 's'},
			{Action: HotkeyGateway, Key: 'g'},
			{Action: HotkeyHarness, Key: 'h'},
			{Action: HotkeyDiagnostics, Key: 'd'},
			{Action: HotkeyStatus, Key: 'i'},
			{Action: HotkeyReload, Key: 'r'},
			{Action: HotkeyConfig, Key: 'u'},
		},
	}
}

func TestPasteFilter_PrefixBindings_RawAndKittyCSIu(t *testing.T) {
	t.Parallel()

	cases := []struct {
		key    byte
		csiCP  string
		action HotkeyAction
	}{
		{'m', "109", HotkeyModal},
		{'c', "99", HotkeyCapabilities},
		{'s', "115", HotkeySandbox},
		{'g', "103", HotkeyGateway},
		{'h', "104", HotkeyHarness},
		{'d', "100", HotkeyDiagnostics},
		{'i', "105", HotkeyStatus},
		{'r', "114", HotkeyReload},
		{'u', "117", HotkeyConfig},
	}

	for _, tc := range cases {
		pf := newPasteFilter(0x1D)
		pf.SetPrefixConfig(defaultTestPrefixConfig())

		// Raw bytes across split chunks: ctrl+b then action key.
		emit, act, tail := pf.FeedAction([]byte{'a', 0x02}, true)
		if act != HotkeyNone || string(emit) != "a" || len(tail) != 0 {
			t.Fatalf("key %q prefix emit=%q act=%v tail=%q", tc.key, emit, act, tail)
		}
		if pending, _ := pf.PendingPrefixGen(); !pending {
			t.Fatalf("key %q expected PendingPrefixGen=true", tc.key)
		}
		emit, act, tail = pf.FeedAction([]byte{tc.key, 'z'}, true)
		if act != tc.action || len(emit) != 0 || string(tail) != "z" {
			t.Fatalf("key %q raw got emit=%q act=%v tail=%q, want nil/%v/z", tc.key, emit, act, tail, tc.action)
		}
		if pending, _ := pf.PendingPrefixGen(); pending {
			t.Fatalf("key %q expected PendingPrefixGen=false after match", tc.key)
		}

		// Kitty CSI u press + ctrl+b key-release (:3u) + CSI u action key.
		seq := "\x1b[98;5:1u\x1b[98;5:3u\x1b[" + tc.csiCP + ";1u!"
		emit, act, tail = pf.FeedAction([]byte(seq), true)
		if act != tc.action || len(emit) != 0 || string(tail) != "!" {
			t.Fatalf("key %q kitty got emit=%q act=%v tail=%q, want nil/%v/!", tc.key, emit, act, tail, tc.action)
		}
	}

	// ctrl+b followed by ctrl+c (0x03 raw and CSI u) normalizes to 'c'.
	pf := newPasteFilter(0x1D)
	pf.SetPrefixConfig(defaultTestPrefixConfig())
	emit, act, tail := pf.FeedAction([]byte{0x02, 0x03, 'x'}, true)
	if act != HotkeyCapabilities || len(emit) != 0 || string(tail) != "x" {
		t.Fatalf("ctrl+b ctrl+c raw got emit=%q act=%v tail=%q", emit, act, tail)
	}
	emit, act, tail = pf.FeedAction([]byte("\x1b[98;5:1u\x1b[98;5:3u\x1b[99;5uy"), true)
	if act != HotkeyCapabilities || len(emit) != 0 || string(tail) != "y" {
		t.Fatalf("ctrl+b ctrl+c kitty got emit=%q act=%v tail=%q", emit, act, tail)
	}
}

func TestPasteFilter_PrefixDoublePressEscUnboundAndTimeout(t *testing.T) {
	t.Parallel()

	pf := newPasteFilter(0x1D)
	pf.SetPrefixConfig(defaultTestPrefixConfig())

	// Double-press raw ctrl+b ctrl+b forwards a single 0x02 and returns to Normal.
	emit, act, tail := pf.FeedAction([]byte{0x02, 0x02, 'k'}, true)
	if act != HotkeyNone || !bytes.Equal(emit, []byte{0x02, 'k'}) || len(tail) != 0 {
		t.Fatalf("double raw ctrl+b got emit=%x act=%v tail=%q, want [02 6b]/None", emit, act, tail)
	}
	if pending, _ := pf.PendingPrefixGen(); pending {
		t.Fatal("expected PendingPrefixGen=false after double ctrl+b")
	}

	// Double-press Kitty CSI u ctrl+b forwards a single literal 0x02.
	emit, act, tail = pf.FeedAction([]byte("\x1b[98;5:1u\x1b[98;5:3u\x1b[98;5:1u"), true)
	if act != HotkeyNone || !bytes.Equal(emit, []byte{0x02}) || len(tail) != 0 {
		t.Fatalf("double kitty ctrl+b got emit=%x act=%v tail=%q, want [02]/None", emit, act, tail)
	}

	// Esc (0x1b) standalone after ctrl+b cancels without leaking 0x02 or 0x1b.
	emit, act, tail = pf.FeedAction([]byte{0x02, 0x1b}, true)
	if act != HotkeyNone || len(emit) != 0 || len(tail) != 0 {
		t.Fatalf("ctrl+b + Esc got emit=%x act=%v tail=%q", emit, act, tail)
	}
	pending, csiGen := pf.PendingCSIGen()
	if !pending {
		t.Fatal("expected PendingCSIGen=true for trailing 0x1b")
	}
	fEmit, fAct, fTail, ok := pf.FlushPendingCSIGen(csiGen, true)
	if !ok || fAct != HotkeyNone || len(fEmit) != 0 || len(fTail) != 0 {
		t.Fatalf("FlushPendingCSIGen after Esc cancel = (%x, %v, %q, %v)", fEmit, fAct, fTail, ok)
	}
	if p, _ := pf.PendingPrefixGen(); p {
		t.Fatal("expected PendingPrefixGen=false after Esc flush")
	}

	// Esc followed immediately by 'x' in same chunk cancels prefix and emits 'x' (no 0x02 or 0x1b).
	emit, act, tail = pf.FeedAction([]byte{0x02, 0x1b, 'x'}, true)
	if act != HotkeyNone || string(emit) != "x" || len(tail) != 0 {
		t.Fatalf("ctrl+b + Esc + x got emit=%x act=%v tail=%q", emit, act, tail)
	}

	// Unbound key ('z') cancels prefix cleanly without leaking 0x02 or 'z'.
	emit, act, tail = pf.FeedAction([]byte{0x02, 'z', 'a'}, true)
	if act != HotkeyNone || string(emit) != "a" || len(tail) != 0 {
		t.Fatalf("ctrl+b + unbound z got emit=%x act=%v tail=%q", emit, act, tail)
	}

	// Timeout cancels PendingPrefixGen without leaking 0x02.
	emit, act, _ = pf.FeedAction([]byte{0x02}, true)
	if act != HotkeyNone || len(emit) != 0 {
		t.Fatalf("ctrl+b hold got emit=%x act=%v", emit, act)
	}
	p, gen := pf.PendingPrefixGen()
	if !p {
		t.Fatal("expected PendingPrefixGen=true")
	}
	if !pf.CancelPendingPrefix(gen) {
		t.Fatal("expected CancelPendingPrefix to return true")
	}
	if pf.CancelPendingPrefix(gen) {
		t.Fatal("expected stale CancelPendingPrefix to return false")
	}
	if p2, _ := pf.PendingPrefixGen(); p2 {
		t.Fatal("expected PendingPrefixGen=false after cancel")
	}
}

func TestPasteFilter_DirectChordAndPasteIsolation(t *testing.T) {
	t.Parallel()

	cfg := defaultTestPrefixConfig()
	cfg.Bindings = append(cfg.Bindings, ActionBindingSpec{
		Action:        HotkeyModal,
		Key:           0x10, // ctrl+p direct chord
		IsDirectChord: true,
	})
	pf := newPasteFilter(0x1D)
	pf.SetPrefixConfig(cfg)

	// Direct chord fires in one press (raw and Kitty CSI u).
	emit, act, tail := pf.FeedAction([]byte{'h', 0x10, 'i'}, true)
	if act != HotkeyModal || string(emit) != "h" || string(tail) != "i" {
		t.Fatalf("raw direct ctrl+p got emit=%q act=%v tail=%q", emit, act, tail)
	}
	emit, act, tail = pf.FeedAction([]byte("\x1b[112;5u!"), true)
	if act != HotkeyModal || len(emit) != 0 || string(tail) != "!" {
		t.Fatalf("kitty direct ctrl+p got emit=%q act=%v tail=%q", emit, act, tail)
	}

	// Legacy default 0x1D passes through when PrefixConfig is active.
	emit, act, _ = pf.FeedAction([]byte{0x1D}, true)
	if act != HotkeyNone || !bytes.Equal(emit, []byte{0x1D}) {
		t.Fatalf("legacy 0x1D under PrefixConfig got emit=%x act=%v", emit, act)
	}

	// Bracketed paste protects both prefix key (0x02) and direct chord (0x10).
	paste := []byte("\x1b[200~a\x02c\x10b\x1b[201~")
	emit, act, tail = pf.FeedAction(paste, true)
	if act != HotkeyNone || !bytes.Equal(emit, paste) || len(tail) != 0 {
		t.Fatalf("paste under PrefixConfig got emit=%q act=%v tail=%q", emit, act, tail)
	}

	// Modal open (allowEscHotkey=false) passes 0x02 and 0x10 through verbatim.
	emit, act, _ = pf.FeedAction([]byte{0x02, 0x10}, false)
	if act != HotkeyNone || !bytes.Equal(emit, []byte{0x02, 0x10}) {
		t.Fatalf("modal bypass under PrefixConfig got emit=%x act=%v", emit, act)
	}
}

func TestPasteFilter_SliceB_KittyModalOpenAndCrossChunkEsc(t *testing.T) {
	t.Parallel()

	t.Run("split-chunk Kitty Ctrl+] forwarded during StateModalOpen (direct and PrefixConfig)", func(t *testing.T) {
		t.Parallel()

		// Direct mode: \x1b[93;5u split across chunks while allowEscHotkey=false.
		pf := newPasteFilterWithReload(0x1d, []byte{0x12}) // Ctrl+], reload Ctrl+R
		emit, act, tail := pf.FeedAction([]byte("\x1b[93;"), false)
		if act != HotkeyNone || len(emit) != 0 || len(tail) != 0 {
			t.Fatalf("chunk 1: got (%q, %v, %q), want buffered", emit, act, tail)
		}
		emit, act, tail = pf.FeedAction([]byte("5uNEXT"), false)
		if act != HotkeyModal || len(emit) != 0 || string(tail) != "NEXT" {
			t.Fatalf("chunk 2: got (%q, %v, %q), want (\"\", HotkeyModal, \"NEXT\")", emit, act, tail)
		}

		// PrefixConfig mode: \x1b[93;5u split across chunks while allowEscHotkey=false.
		pfPfx := newPasteFilter(0x1d)
		pfPfx.SetPrefixConfig(PrefixConfig{
			Enabled:   true,
			PrefixKey: 0x02, // Ctrl+B
			Bindings: []ActionBindingSpec{
				{Action: HotkeyModal, Key: 0x1d, IsDirectChord: true},
				{Action: HotkeyReload, Key: 'r', IsDirectChord: false},
			},
		})
		emit, act, tail = pfPfx.FeedAction([]byte("\x1b[93"), false)
		if act != HotkeyNone || len(emit) != 0 || len(tail) != 0 {
			t.Fatalf("prefix chunk 1: got (%q, %v, %q), want buffered", emit, act, tail)
		}
		emit, act, tail = pfPfx.FeedAction([]byte(";5uTAIL"), false)
		if act != HotkeyModal || len(emit) != 0 || string(tail) != "TAIL" {
			t.Fatalf("prefix chunk 2: got (%q, %v, %q), want (\"\", HotkeyModal, \"TAIL\")", emit, act, tail)
		}
	})

	t.Run("Ctrl+Shift Ctrl+^ and Ctrl+_ match 0x1e and 0x1f in Kitty CSI u and modifyOtherKeys", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name   string
			tuiKey byte
			seq    string
		}{
			{"kitty_ctrl_shift_6", 0x1e, "\x1b[54;6u"},
			{"kitty_ctrl_shift_caret", 0x1e, "\x1b[94;6u"},
			{"mok_ctrl_shift_6", 0x1e, "\x1b[27;6;54~"},
			{"kitty_ctrl_shift_minus", 0x1f, "\x1b[45;6u"},
			{"kitty_ctrl_shift_underscore", 0x1f, "\x1b[95;6u"},
			{"mok_ctrl_shift_minus", 0x1f, "\x1b[27;6;45~"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				pf := newPasteFilter(tc.tuiKey)
				emit, act, tail := pf.FeedAction([]byte(tc.seq), false)
				if act != HotkeyModal || len(emit) != 0 || len(tail) != 0 {
					t.Fatalf("FeedAction(%q, false) = (%q, %v, %q), want HotkeyModal", tc.seq, emit, act, tail)
				}
			})
		}
	})

	t.Run("modal-open isolation ignores reload/prefix/Esc CSI and forwards non-hotkey Kitty CSI verbatim", func(t *testing.T) {
		t.Parallel()

		pf := newPasteFilterWithReload(0x1d, []byte{0x12}) // Ctrl+R reload
		// Kitty Ctrl+R (\x1b[114;5u) and Shift+Enter (\x1b[13;2u) pass verbatim when !allowEscHotkey.
		emit, act, tail := pf.FeedAction([]byte("\x1b[114;5u\x1b[13;2u"), false)
		if act != HotkeyNone || string(emit) != "\x1b[114;5u\x1b[13;2u" || len(tail) != 0 {
			t.Fatalf("direct modal-open isolation got (%q, %v, %q)", emit, act, tail)
		}

		// PrefixConfig: Ctrl+B (\x1b[98;5u) must not enter prefixHeld while !allowEscHotkey.
		pfPfx := newPasteFilter(0x1d)
		pfPfx.SetPrefixConfig(PrefixConfig{
			Enabled:   true,
			PrefixKey: 0x02,
			Bindings: []ActionBindingSpec{
				{Action: HotkeyModal, Key: 0x1d, IsDirectChord: true},
				{Action: HotkeyReload, Key: 'r', IsDirectChord: false},
			},
		})
		emit, act, tail = pfPfx.FeedAction([]byte("\x1b[98;5ur"), false)
		if act != HotkeyNone || string(emit) != "\x1b[98;5ur" || len(tail) != 0 {
			t.Fatalf("prefix modal-open isolation got (%q, %v, %q)", emit, act, tail)
		}
	})

	t.Run("cross-chunk bare 0x1b emits Kitty \\x1b[27u while same-chunk Alt+a stays untouched", func(t *testing.T) {
		t.Parallel()

		for _, usePrefix := range []bool{false, true} {
			pf := newPasteFilter(0x1d)
			if usePrefix {
				pf.SetPrefixConfig(PrefixConfig{
					Enabled:   true,
					PrefixKey: 0x02,
					Bindings:  []ActionBindingSpec{{Action: HotkeyModal, Key: 0x1d, IsDirectChord: true}},
				})
			}

			// Same-chunk Alt+a: preserved verbatim as []byte{0x1b, 'a'}.
			emit, act, _ := pf.FeedAction([]byte{0x1b, 'a'}, false)
			if act != HotkeyNone || string(emit) != "\x1ba" {
				t.Fatalf("usePrefix=%v same-chunk Alt+a = (%q, %v), want \"\\x1ba\"", usePrefix, emit, act)
			}

			// Cross-chunk bare 0x1b followed by 'a': emits self-delimiting \x1b[27u + 'a'.
			emit1, act1, _ := pf.FeedAction([]byte{0x1b}, false)
			if act1 != HotkeyNone || len(emit1) != 0 {
				t.Fatalf("usePrefix=%v chunk 1 bare 0x1b = (%q, %v), want buffered", usePrefix, emit1, act1)
			}
			emit2, act2, _ := pf.FeedAction([]byte{'a'}, false)
			if act2 != HotkeyNone || string(emit2) != "\x1b[27ua" {
				t.Fatalf("usePrefix=%v cross-chunk Esc+a = (%q, %v), want \"\\x1b[27ua\"", usePrefix, emit2, act2)
			}

			// Timed-out bare 0x1b during !allowEscHotkey emits self-delimiting \x1b[27u
			// so PipeInputBridge cannot coalesce it with a subsequent key into Alt+<key>.
			_, _, _ = pf.FeedAction([]byte{0x1b}, false)
			pending, gen := pf.PendingCSIGen()
			if !pending {
				t.Fatalf("usePrefix=%v expected PendingCSIGen=true", usePrefix)
			}
			fEmit, fAct, fTail, ok := pf.FlushPendingCSIGen(gen, false)
			if !ok || fAct != HotkeyNone || string(fEmit) != "\x1b[27u" || len(fTail) != 0 {
				t.Fatalf("usePrefix=%v FlushPendingCSIGen(false) = (%q, %v, %q, %v), want \\x1b[27u", usePrefix, fEmit, fAct, fTail, ok)
			}

			// Split-chunk SS3 application cursor keys (\x1b + OA, \x1bO + B) must
			// stay verbatim and never rewrite to \x1b[27uOA (which would close modal).
			for _, parts := range [][]string{
				{"\x1b", "OA"},
				{"\x1bO", "B"},
				{"\x1b", "O", "C"},
			} {
				var got strings.Builder
				for _, p := range parts {
					em, act, tail := pf.FeedAction([]byte(p), false)
					if act != HotkeyNone || len(tail) != 0 {
						t.Fatalf("usePrefix=%v SS3 %q -> act=%v tail=%q, want passthrough", usePrefix, parts, act, tail)
					}
					got.Write(em)
				}
				want := strings.Join(parts, "")
				if got.String() != want {
					t.Fatalf("usePrefix=%v split SS3 %q emitted %q, want %q", usePrefix, parts, got.String(), want)
				}
			}
		}
	})

	t.Run("modalInputReader forwards raw Kitty CSI u verbatim without downgrading", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := newModalInputReader(ctx)
		defer r.Close()

		r.Push([]byte("\x1b[13;2u\x1b[27u"))
		buf := make([]byte, 32)
		n, err := r.Read(buf)
		if err != nil || string(buf[:n]) != "\x1b[13;2u\x1b[27u" {
			t.Fatalf("Read after Push = (%q, %v), want raw Kitty CSI u", buf[:n], err)
		}
	})

	t.Run("cross-state csiBuf isolation and intermediate csiGen bump", func(t *testing.T) {
		t.Parallel()

		pf := newPasteFilter(0x1d)
		// Buffer bare 0x1b in modal mode (allowEscHotkey=false).
		_, _, _ = pf.FeedAction([]byte{0x1b}, false)
		pending, gen1 := pf.PendingCSIGen()
		if !pending {
			t.Fatal("expected PendingCSIGen=true")
		}
		// Intermediate '[' must bump csiGen so earlier timer cannot flush prematurely.
		_, _, _ = pf.FeedAction([]byte{'['}, false)
		pending, gen2 := pf.PendingCSIGen()
		if !pending || gen2 == gen1 {
			t.Fatalf("expected csiGen bump on '[': gen1=%d gen2=%d", gen1, gen2)
		}
		// Flushing with mismatched allowEscHotkey=true must discard modal-era csiBuf.
		if emit, act, tail, ok := pf.FlushPendingCSIGen(gen2, true); ok || len(emit) != 0 || act != HotkeyNone || len(tail) != 0 {
			t.Fatalf("cross-state FlushPendingCSIGen = (%q, %v, %q, %v), want discarded", emit, act, tail, ok)
		}
		// DiscardPendingModalCSI drops modal-era csiBuf without affecting passthrough csiBuf.
		_, _, _ = pf.FeedAction([]byte{0x1b}, false)
		pf.DiscardPendingModalCSI()
		if p, _ := pf.PendingCSIGen(); p {
			t.Fatal("expected DiscardPendingModalCSI to clear modal csiBuf")
		}
		_, _, _ = pf.FeedAction([]byte{0x1b}, true)
		pf.DiscardPendingModalCSI()
		if p, _ := pf.PendingCSIGen(); !p {
			t.Fatal("expected DiscardPendingModalCSI to keep passthrough csiBuf")
		}
	})

	t.Run("tuiKey 0x1b with 2-byte reloadKey shared and non-shared prefix", func(t *testing.T) {
		t.Parallel()

		// Shared prefix: tuiKey=0x1b, reloadKey=[0x1b, 'r']; double-tap 0x1b + timeout
		// must consume second 0x1b rather than returning it in tail.
		pfShared := newPasteFilterWithReload(0x1b, []byte{0x1b, 'r'})
		_, act, _ := pfShared.FeedAction([]byte{0x1b}, true)
		if act != HotkeyNone {
			t.Fatalf("first 0x1b act = %v, want HotkeyNone", act)
		}
		_, act, _ = pfShared.FeedAction([]byte{0x1b}, true)
		if act != HotkeyNone {
			t.Fatalf("second 0x1b act = %v, want HotkeyNone", act)
		}
		pending, gen := pfShared.PendingCSIGen()
		if !pending {
			t.Fatal("expected pending CSI on second 0x1b")
		}
		emit, act, tail, ok := pfShared.FlushPendingCSIGen(gen, true)
		if !ok || act != HotkeyModal || len(emit) != 0 || len(tail) != 0 {
			t.Fatalf("shared-prefix double 0x1b flush = (%q, %v, %q, %v), want HotkeyModal with empty tail", emit, act, tail, ok)
		}

		// Non-shared prefix: tuiKey=0x1b, reloadKey=[0x01, 'r']; 0x01 then 0x1b then timeout or 'x'.
		pfNonShared := newPasteFilterWithReload(0x1b, []byte{0x01, 'r'})
		_, _, _ = pfNonShared.FeedAction([]byte{0x01, 0x1b}, true)
		pending, gen = pfNonShared.PendingCSIGen()
		if !pending {
			t.Fatal("expected pending CSI after 0x01, 0x1b")
		}
		emit, act, tail, ok = pfNonShared.FlushPendingCSIGen(gen, true)
		if !ok || act != HotkeyModal || !bytes.Equal(emit, []byte{0x01}) || len(tail) != 0 {
			t.Fatalf("non-shared 0x01+0x1b timeout = (%q, %v, %q, %v), want emit=0x01 HotkeyModal", emit, act, tail, ok)
		}

		pfNonShared2 := newPasteFilterWithReload(0x1b, []byte{0x01, 'r'})
		emit, act, tail = pfNonShared2.FeedAction([]byte{0x01, 0x1b, 'x'}, true)
		if act != HotkeyModal || !bytes.Equal(emit, []byte{0x01}) || string(tail) != "x" {
			t.Fatalf("non-shared 0x01+0x1b+x = (%q, %v, %q), want emit=0x01 HotkeyModal tail=x", emit, act, tail)
		}

		// Reload timer expires while 0x1b is buffered in csiBuf: subsequent CSI timeout
		// or non-CSI abort must still trigger HotkeyModal via escActionLocked.
		pfTimerRace := newPasteFilterWithReload(0x1b, []byte{0x01, 'r'})
		_, _, _ = pfTimerRace.FeedAction([]byte{0x01, 0x1b}, true)
		rPend, rGen := pfTimerRace.PendingReloadGen()
		cPend, cGen := pfTimerRace.PendingCSIGen()
		if !rPend || !cPend {
			t.Fatalf("expected both reload and CSI pending, got reload=%v csi=%v", rPend, cPend)
		}
		b0, ok := pfTimerRace.FlushPendingReloadBytesGen(rGen)
		if !ok || !bytes.Equal(b0, []byte{0x01}) {
			t.Fatalf("FlushPendingReloadBytesGen = (%q, %v), want 0x01", b0, ok)
		}
		emit, act, tail, ok = pfTimerRace.FlushPendingCSIGen(cGen, true)
		if !ok || act != HotkeyModal || len(emit) != 0 || len(tail) != 0 {
			t.Fatalf("post-reload-timeout CSI flush = (%q, %v, %q, %v), want HotkeyModal", emit, act, tail, ok)
		}

		pfAbortRace := newPasteFilterWithReload(0x1b, []byte{0x01, 'r'})
		_, _, _ = pfAbortRace.FeedAction([]byte{0x01, 0x1b}, true)
		_, rGen = pfAbortRace.PendingReloadGen()
		_, _ = pfAbortRace.FlushPendingReloadBytesGen(rGen)
		emit, act, tail = pfAbortRace.FeedAction([]byte{'x'}, true)
		if act != HotkeyModal || len(emit) != 0 || string(tail) != "x" {
			t.Fatalf("post-reload-timeout CSI abort = (%q, %v, %q), want HotkeyModal tail=x", emit, act, tail)
		}
	})

	t.Run("Kitty modifier release :3u does not cancel held prefix or chord", func(t *testing.T) {
		t.Parallel()

		pf := newPasteFilter(0x1d)
		pf.SetPrefixConfig(PrefixConfig{
			Enabled:   true,
			PrefixKey: 0x02, // Ctrl+B
			Bindings: []ActionBindingSpec{
				{Key: 'c', Action: HotkeyCapabilities},
			},
		})
		// Ctrl+B press, B release, Left Control modifier release (57442;1:3u), then 'c'.
		emit, act, _ := pf.FeedAction([]byte("\x1b[98;5:1u\x1b[98;5:3u\x1b[57442;1:3uc"), true)
		if act != HotkeyCapabilities || len(emit) != 0 {
			t.Fatalf("prefix + modifier release + c = (%q, %v), want HotkeyCapabilities", emit, act)
		}
	})

	t.Run("Ctrl+6 and Ctrl+- without Shift match 0x1e and 0x1f", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name   string
			tuiKey byte
			seq    string
		}{
			{"kitty_ctrl_6", 0x1e, "\x1b[54;5u"},
			{"mok_ctrl_6", 0x1e, "\x1b[27;5;54~"},
			{"kitty_ctrl_minus", 0x1f, "\x1b[45;5u"},
			{"mok_ctrl_minus", 0x1f, "\x1b[27;5;45~"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pf := newPasteFilter(tc.tuiKey)
				emit, act, _ := pf.FeedAction([]byte(tc.seq), true)
				if act != HotkeyModal || len(emit) != 0 {
					t.Fatalf("seq %q -> (%q, %v), want HotkeyModal", tc.seq, emit, act)
				}
			})
		}
	})
}

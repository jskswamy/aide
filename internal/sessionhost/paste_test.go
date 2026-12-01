package sessionhost

import (
	"bytes"
	"context"
	"io"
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
	fEmit, fAct, fTail, ok := pf.FlushPendingCSIGen(csiGen)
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

func TestNormalizeModalInput_KittyCSIuAndModifyOtherKeys(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		{"esc", "\x1b[27u", "\x1b"},
		{"esc_mod1", "\x1b[27;1u", "\x1b"},
		{"enter", "\x1b[13u", "\r"},
		{"tab", "\x1b[9u", "\t"},
		{"shift_tab", "\x1b[9;2u", "\x1b[Z"},
		{"backspace_127", "\x1b[127u", "\x7f"},
		{"backspace_8", "\x1b[8u", "\x7f"},
		{"space", "\x1b[32u", " "},
		{"ctrl_c", "\x1b[99;5u", "\x03"},
		{"lbracket", "\x1b[91u", "["},
		{"rbracket", "\x1b[93u", "]"},
		{"shift_a", "\x1b[97;2u", "A"},
		{"drop_release", "\x1b[27;1:3u\x1b[99;5:3u", ""},
		{"mixed_stream", "hi\x1b[99;5:3u\x1b[27u!", "hi\x1b!"},
		{"modifyOtherKeys_ctrl_c", "\x1b[27;5;99~", "\x03"},
		{"modifyOtherKeys_shift_tab", "\x1b[27;2;9~", "\x1b[Z"},
		{"preserve_mouse_sgr", "\x1b[<35;10;20M\x1b[<0;5;5m", "\x1b[<35;10;20M\x1b[<0;5;5m"},
		{"preserve_arrows", "\x1b[A\x1b[B\x1b[C\x1b[D\x1b[Z", "\x1b[A\x1b[B\x1b[C\x1b[D\x1b[Z"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := string(NormalizeModalInput([]byte(tc.in)))
			if got != tc.want {
				t.Fatalf("NormalizeModalInput(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	// modalInputReader.Push drops pure release sequences and normalizes Esc.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := newModalInputReader(ctx)
	defer r.Close()

	r.Push([]byte("\x1b[99;5:3u"))
	r.Push([]byte("\x1b[27u"))
	buf := make([]byte, 8)
	n, err := r.Read(buf)
	if err != nil || n != 1 || buf[0] != 0x1b {
		t.Fatalf("Read after Push = (%q, %v), want [0x1b]", buf[:n], err)
	}
}

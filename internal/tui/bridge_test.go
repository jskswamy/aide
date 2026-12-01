package tui_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/tui"
)

func TestPipeInputBridgeSequentialHandoffs(t *testing.T) {
	t.Parallel()

	srcR, srcW := io.Pipe()
	bridge := tui.NewPipeInputBridge(srcR)
	defer bridge.Close()

	// Phase 1: simulate modal reading "abc".
	p1, clean1, err := bridge.NextPipe(context.Background())
	if err != nil {
		t.Fatalf("NextPipe 1: %v", err)
	}
	if _, err := srcW.Write([]byte("abc")); err != nil {
		t.Fatalf("write phase 1: %v", err)
	}
	buf1 := make([]byte, 3)
	if _, err := io.ReadFull(p1, buf1); err != nil {
		t.Fatalf("read phase 1: %v", err)
	}
	if string(buf1) != "abc" {
		t.Fatalf("phase 1 got %q, want abc", buf1)
	}
	clean1()

	// Phase 2: simulate dashboard reading "def" via BridgedInputFromContext.
	p2, clean2, err := bridge.NextPipe(context.Background())
	if err != nil {
		t.Fatalf("NextPipe 2: %v", err)
	}
	ctx2 := tui.WithBridgedInput(context.Background(), p2)
	gotFile := tui.BridgedInputFromContext(ctx2)
	if gotFile != p2 {
		t.Fatalf("BridgedInputFromContext = %v, want %v", gotFile, p2)
	}
	if _, err := srcW.Write([]byte("def")); err != nil {
		t.Fatalf("write phase 2: %v", err)
	}
	buf2 := make([]byte, 3)
	if _, err := io.ReadFull(gotFile, buf2); err != nil {
		t.Fatalf("read phase 2: %v", err)
	}
	if string(buf2) != "def" {
		t.Fatalf("phase 2 got %q, want def", buf2)
	}
	clean2()

	// Phase 3: simulate modal re-entry reading remaining bytes until EOF.
	p3, clean3, err := bridge.NextPipe(context.Background())
	if err != nil {
		t.Fatalf("NextPipe 3: %v", err)
	}
	if _, err := srcW.Write([]byte("ghi")); err != nil {
		t.Fatalf("write phase 3: %v", err)
	}
	_ = srcW.Close()

	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		_, rerr := io.Copy(&out, p3)
		done <- rerr
	}()
	select {
	case rerr := <-done:
		if rerr != nil {
			t.Fatalf("copy phase 3: %v", rerr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for phase 3 EOF")
	}
	clean3()
	if out.String() != "ghi" {
		t.Fatalf("phase 3 got %q, want ghi", out.String())
	}
}

func TestPipeInputBridgeNilSafetyAndContext(t *testing.T) {
	t.Parallel()

	if got := tui.BridgedInputFromContext(context.TODO()); got != nil {
		t.Fatalf("BridgedInputFromContext(TODO) = %v, want nil", got)
	}
	var nilBridge *tui.PipeInputBridge
	nilBridge.Close()
	if _, clean, err := nilBridge.NextPipe(context.TODO()); err == nil {
		clean()
		t.Fatal("expected error from nil bridge NextPipe")
	} else {
		clean()
	}

	b := tui.NewPipeInputBridge(nil)
	defer b.Close()
	pr, clean, err := b.NextPipe(context.TODO())
	if err != nil {
		t.Fatalf("NextPipe on nil src: %v", err)
	}
	defer clean()
	data, err := io.ReadAll(pr)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(data) != 0 {
		t.Fatalf("expected empty read on nil src, got %q", data)
	}
	var f *os.File
	ctx := tui.WithBridgedInput(context.TODO(), f)
	if tui.BridgedInputFromContext(ctx) != nil {
		t.Fatal("expected nil *os.File from context")
	}
}

func TestPipeInputBridgeEOFAndContextCanceled(t *testing.T) {
	t.Parallel()

	// 1. Mid-stream EOF drains buffered chunk then reaches EOF, and subsequent NextPipe hits immediate EOF.
	srcR, srcW := io.Pipe()
	bridge := tui.NewPipeInputBridge(srcR)
	defer bridge.Close()

	p1, clean1, err := bridge.NextPipe(context.Background())
	if err != nil {
		t.Fatalf("NextPipe 1: %v", err)
	}
	if _, err := srcW.Write([]byte("tail")); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = srcW.Close()

	got1, err := io.ReadAll(p1)
	if err != nil {
		t.Fatalf("ReadAll p1: %v", err)
	}
	clean1()
	if string(got1) != "tail" {
		t.Fatalf("p1 = %q, want tail", got1)
	}

	p2, clean2, err := bridge.NextPipe(context.Background())
	if err != nil {
		t.Fatalf("NextPipe 2 after EOF: %v", err)
	}
	got2, err := io.ReadAll(p2)
	if err != nil {
		t.Fatalf("ReadAll p2: %v", err)
	}
	clean2()
	if len(got2) != 0 {
		t.Fatalf("expected empty read after EOF, got %q", got2)
	}

	// 2. context.Canceled closes active pipe promptly without blocking cleanup or breaking next pipe.
	srcR2, srcW2 := io.Pipe()
	defer func() { _ = srcW2.Close() }()
	bridge2 := tui.NewPipeInputBridge(srcR2)
	defer bridge2.Close()

	ctx, cancel := context.WithCancel(context.Background())
	p3, clean3, err := bridge2.NextPipe(ctx)
	if err != nil {
		t.Fatalf("NextPipe 3: %v", err)
	}
	readDone := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(p3)
		readDone <- b
	}()
	cancel()

	select {
	case b := <-readDone:
		if len(b) != 0 {
			t.Fatalf("expected empty read on cancel, got %q", b)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for p3 EOF after context.Canceled")
	}
	clean3()

	// Next pipe after cancellation must still forward bytes from srcR2.
	p4, clean4, err := bridge2.NextPipe(context.Background())
	if err != nil {
		t.Fatalf("NextPipe 4: %v", err)
	}
	defer clean4()
	if _, err := srcW2.Write([]byte("ok")); err != nil {
		t.Fatalf("write p4: %v", err)
	}
	buf4 := make([]byte, 2)
	if _, err := io.ReadFull(p4, buf4); err != nil {
		t.Fatalf("ReadFull p4: %v", err)
	}
	if string(buf4) != "ok" {
		t.Fatalf("p4 = %q, want ok", buf4)
	}
}

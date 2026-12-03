package sessionhost

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/creack/pty"
)

func TestModalOutputWriter_FiltersForbiddenSequencesAndPreservesAllowed(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "plain text and SGR",
			in:   "\x1b[32mhello\x1b[0m\r\n",
			want: "\x1b[32mhello\x1b[0m\r\n",
		},
		{
			name: "bare LF translated to CRLF for raw outer TTY without doubling CRLF",
			in:   "line1\nline2\r\nline3\n",
			want: "line1\r\nline2\r\nline3\r\n",
		},
		{
			name: "standalone forbidden DEC modes stripped",
			in:   "A\x1b[?47h\x1b[?1047l\x1b[?1049h\x1b[?1049l\x1b[?2004h\x1b[?2004lB",
			want: "AB",
		},
		{
			name: "compound DEC modes strip only forbidden params and keep mouse and cursor",
			in:   "\x1b[?2004;1002;1006;1049l\x1b[?25;1049h\x1b[?1000;1002;1006h",
			want: "\x1b[?1002;1006l\x1b[?25h\x1b[?1000;1002;1006h",
		},
		{
			name: "Kitty stack set and query stripped while RCP preserved",
			in:   "X\x1b[>1u\x1b[>0u\x1b[<u\x1b[<2u\x1b[=1;1u\x1b[?u\x1b[uY",
			want: "X\x1b[uY",
		},
		{
			name: "outbound CSI capability queries stripped",
			in:   "1\x1b[c\x1b[0c\x1b[>c\x1b[>0c\x1b[>q\x1b[>0q\x1b[?2004$p\x1b[6n\x1b[5n\x1b[?6n2",
			want: "12",
		},
		{
			name: "OSC 10 11 12 queries stripped for BEL and ST while other OSC preserved",
			in:   "\x1b]10;?\x07\x1b]11;?\x1b\\\x1b]12;?\x07\x1b]0;my-title\x07\x1b]7501;k=v\x1b\\",
			want: "\x1b]0;my-title\x07\x1b]7501;k=v\x1b\\",
		},
		{
			name: "DCS XTGETTCAP stripped while other DCS preserved",
			in:   "A\x1bP+q544e\x1b\\\x1bP1$r0m\x1b\\B",
			want: "A\x1bP1$r0m\x1b\\B",
		},
		{
			name: "non-CSI/OSC/DCS ESC sequences pass through",
			in:   "\x1b7hello\x1b8",
			want: "\x1b7hello\x1b8",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Test both single write and 1-byte streaming writes.
			for _, byteByByte := range []bool{false, true} {
				var out bytes.Buffer
				w := &modalOutputWriter{writeFn: out.Write}
				if byteByByte {
					for i := 0; i < len(tc.in); i++ {
						n, err := w.Write([]byte{tc.in[i]})
						if err != nil || n != 1 {
							t.Fatalf("byte %d: Write = (%d, %v), want (1, nil)", i, n, err)
						}
					}
				} else {
					n, err := w.Write([]byte(tc.in))
					if err != nil || n != len(tc.in) {
						t.Fatalf("Write = (%d, %v), want (%d, nil)", n, err, len(tc.in))
					}
				}
				if err := w.Flush(); err != nil {
					t.Fatalf("Flush: %v", err)
				}
				if got := out.String(); got != tc.want {
					t.Errorf("byteByByte=%v: got %q, want %q", byteByByte, got, tc.want)
				}
			}
		})
	}
}

func TestModalOutputWriter_OverflowFlushAndErrorPropagation(t *testing.T) {
	t.Run("256-byte escape cap flushes oversized OSC without dropping bytes", func(t *testing.T) {
		var out bytes.Buffer
		w := &modalOutputWriter{writeFn: out.Write}
		longOSC := "\x1b]52;c;" + strings.Repeat("A", 300) + "\x07"
		n, err := w.Write([]byte(longOSC))
		if err != nil || n != len(longOSC) {
			t.Fatalf("Write = (%d, %v), want (%d, nil)", n, err, len(longOSC))
		}
		if err := w.Flush(); err != nil {
			t.Fatalf("Flush: %v", err)
		}
		if out.String() != longOSC {
			t.Fatalf("oversized OSC mismatch: len=%d, want %d", out.Len(), len(longOSC))
		}
	})

	t.Run("Flush emits trailing incomplete escape bytes", func(t *testing.T) {
		var out bytes.Buffer
		w := &modalOutputWriter{writeFn: out.Write}
		if n, err := w.Write([]byte("hi\x1b[?10")); err != nil || n != 7 {
			t.Fatalf("Write = (%d, %v)", n, err)
		}
		if out.String() != "hi" {
			t.Fatalf("before Flush got %q, want %q", out.String(), "hi")
		}
		if err := w.Flush(); err != nil {
			t.Fatalf("Flush: %v", err)
		}
		if out.String() != "hi\x1b[?10" {
			t.Fatalf("after Flush got %q, want %q", out.String(), "hi\x1b[?10")
		}
	})

	t.Run("propagates underlying write error", func(t *testing.T) {
		boom := errors.New("broken pipe")
		w := &modalOutputWriter{
			writeFn: func(_ []byte) (int, error) {
				return 0, boom
			},
		}
		_, err := w.Write([]byte("hello"))
		if !errors.Is(err, boom) {
			t.Fatalf("Write err = %v, want %v", err, boom)
		}
	})

	t.Run("concurrent writes safe under race detector", func(t *testing.T) {
		var mu sync.Mutex
		var out bytes.Buffer
		w := &modalOutputWriter{
			writeFn: func(p []byte) (int, error) {
				mu.Lock()
				defer mu.Unlock()
				return out.Write(p)
			},
		}
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 20 {
					_, _ = w.Write([]byte("ok\x1b[?1049l\x1b[>1u"))
				}
			}()
		}
		wg.Wait()
		_ = w.Flush()
		if strings.Contains(out.String(), "\x1b[?1049l") || strings.Contains(out.String(), "\x1b[>1u") {
			t.Fatalf("forbidden sequence leaked under concurrency: %q", out.String())
		}
	})
}

func TestModalTransitions_SingleKittyPushAndPopBalance(t *testing.T) {
	// Verify openModal emits a single alt-screen Kitty push (\x1b[>0u) after
	// entering alt-screen + reset, and restoreVTFromModal emits a single pop
	// (\x1b[<u) for both Primary and Alternate child screens (with \x1b[?1049l
	// emitted only when restoring Primary).
	for _, childAlt := range []bool{false, true} {
		name := "primary"
		if childAlt {
			name = "alternate"
		}
		t.Run(name, func(t *testing.T) {
			outR, outW, err := os.Pipe()
			if err != nil {
				t.Fatalf("os.Pipe: %v", err)
			}
			defer func() { _ = outR.Close() }()

			var outBuf bytes.Buffer
			readDone := make(chan struct{})
			go func() {
				defer close(readDone)
				_, _ = io.Copy(&outBuf, outR)
			}()

			vt, err := newShadowVT(80, 24)
			if err != nil {
				t.Fatalf("newShadowVT: %v", err)
			}
			defer vt.Close()
			if childAlt {
				vt.Write([]byte("\x1b[?1049h\x1b[2JALT_CHILD"))
			} else {
				vt.Write([]byte("PRIMARY_CHILD\r\n"))
			}

			runnerDone := make(chan struct{})
			h := &Host{
				cfg: Config{
					GetWinsize: func(_ *os.File) (*pty.Winsize, error) {
						return &pty.Winsize{Cols: 80, Rows: 24}, nil
					},
					ModalRunner: &fakeModalRunner{
						run: func(_ context.Context, req ModalRequest) (ModalResult, error) {
							defer close(runnerDone)
							// Attempt forbidden emissions that modalOutputWriter must block.
							_, _ = req.Output.Write([]byte("MODAL\x1b[?1049l\x1b[>1u\x1b]11;?\x07"))
							return ModalResult{Outcome: ModalOutcomeClose}, nil
						},
					},
				},
				stdin:  outR,
				stdout: outW,
				stderr: &bytes.Buffer{},
				vt:     vt,
				runCtx: context.Background(),
			}
			h.state.Store(int32(StatePassThrough))

			if !h.openModal(context.Background(), HotkeyModal) {
				t.Fatal("openModal returned false")
			}
			<-runnerDone
			h.modalWG.Wait()
			_ = outW.Close()
			<-readDone

			got := outBuf.String()
			if !strings.Contains(got, "\x1b[?1049h\x1b[0m\x1b[r\x1b[H\x1b[2J\x1b[>0u") {
				t.Errorf("missing expected single-push entry sequence in:\n%q", got)
			}
			if pushes := strings.Count(got, "\x1b[>0u"); pushes != 1 {
				t.Errorf("Kitty push count = %d, want 1 in:\n%q", pushes, got)
			}
			if pops := strings.Count(got, "\x1b[<u"); pops != 1 {
				t.Errorf("Kitty pop count = %d, want 1 in:\n%q", pops, got)
			}
			if strings.Contains(got, "\x1b[>1u") || strings.Contains(got, "\x1b]11;?") {
				t.Errorf("modalOutputWriter leaked forbidden sequence in:\n%q", got)
			}
			altExits := strings.Count(got, "\x1b[?1049l")
			if childAlt && altExits != 0 {
				t.Errorf("child on alternate screen: expected 0 \\x1b[?1049l emissions, got %d", altExits)
			}
			if !childAlt && altExits != 1 {
				t.Errorf("child on primary screen: expected 1 \\x1b[?1049l emission, got %d", altExits)
			}
		})
	}
}

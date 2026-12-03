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
			in:   "1\x1b[c\x1b[0c\x1b[000c\x1b[>c\x1b[>0c\x1b[>000c\x1b[=c\x1b[=0c\x1b[=000c\x1b[>q\x1b[>0q\x1b[>000q\x1b[?2004$p\x1b[6n\x1b[006n\x1b[5n\x1b[005n\x1b[?6n\x1b[?996n2",
			want: "12",
		},
		{
			name: "leading zero DEC private modes stripped while preserving others",
			in:   "\x1b[?047h\x1b[?0001047l\x1b[?0001049h\x1b[?002004;1002l",
			want: "\x1b[?1002l",
		},
		{
			name: "XTWINOPS query t sequences stripped while resize preserved",
			in:   "A\x1b[14t\x1b[014;2t\x1b[15t\x1b[16t\x1b[18t\x1b[19t\x1b[20t\x1b[21t\x1b[8;24;80tB",
			want: "A\x1b[8;24;80tB",
		},
		{
			name: "OSC queries stripped for BEL and ST including leading zeros and chained segments",
			in:   "\x1b]10;?\x07\x1b]011; ? \x1b\\\x1b]10;rgb:ffff/ffff/ffff;?\x07\x1b]12;?\x07\x1b]17;?\x07\x1b]4;0;?\x07\x1b]05;1;?\x1b\\\x1b]52;c;?\x07\x1b]52;c;SGVsbG8=\x07\x1b]0;my-title?\x07\x1b]8;;https://example.com/?a=1\x1b\\\x1b]7501;k=?\x1b\\",
			want: "\x1b]52;c;SGVsbG8=\x07\x1b]0;my-title?\x07\x1b]8;;https://example.com/?a=1\x1b\\\x1b]7501;k=?\x1b\\",
		},
		{
			name: "DCS XTGETTCAP and DECRQSS stripped while other DCS preserved",
			in:   "A\x1bP+q544e\x1b\\\x1bP$qm\x1b\\\x1bP1$r0m\x1b\\B",
			want: "A\x1bP1$r0m\x1b\\B",
		},
		{
			name: "APC PM SOS strings dropped until ST",
			in:   "A\x1b_Gi=1;payload\x1b\\B\x1b^private-msg\x1b\\C\x1bXsos-data\x1b\\D",
			want: "ABCD",
		},
		{
			name: "C1 controls stripped while valid UTF-8 box-drawing and symbols preserved",
			in:   "╭─│╰•©🚀\x9b31m\x9d0;x\x07\x90foo\xc2\x80\xc2\x9b\xc2\x9fOK",
			want: "╭─│╰•©🚀31m0;x\x07fooOK",
		},
		{
			name: "non-CSI/OSC/DCS ESC sequences pass through and ground LF normalizes",
			in:   "\x1b7hello\x1b8\nnext",
			want: "\x1b7hello\x1b8\r\nnext",
		},
		{
			name: "mid-CSI OSC DCS 0x1b aborts discard partial prefix and recover cleanly for next sequence",
			in:   "A\x1b[?10\x1b[32mG\x1b[0m\x1b]0;abc\x1b[31mR\x1b[0m\x1bPfoo\x1b[34mB\x1b[0m",
			want: "A\x1b[32mG\x1b[0m\x1b[31mR\x1b[0m\x1b[34mB\x1b[0m",
		},
		{
			name: "aborted-escape prefix splicing blocked across CSI OSC and DCS",
			in:   "\x1b[?1049\x1b[>1ul|\x1b[>1\x1b[?1049lu|\x1b]11;?\x1b[?1049h\x07|\x1bP+q544e\x1b[?1049h\x1b\\",
			want: "l|u|\x07|\x1b\\",
		},
		{
			name: "CAN abort resets partial UTF-8 decoder state before ground C1 byte",
			in:   "\x1b]0;\xc3\x18\x80OK",
			want: "OK",
		},
		{
			name: "ESC followed by DEL C0 CAN SUB C1 or ESC does not desync VT parser",
			in:   "\x1b\x7f[?1049l\x1b\x00[?1049l\x1b\x00]11;?\x07\x1b\n[?1049l\x1b\x18A\x1b\x1aB\x1b\x9b?1049l\x1b\x1b[?1049lC",
			want: "AB?1049lC",
		},
		{
			name: "embedded NUL DEL CR C1 CAN SUB and high bytes inside CSI OSC DCS cannot bypass filtering",
			in:   "\x1b[?1049\x7fl\x1b[?1049\rl\x1b[\x00>1u\x1b[?1049\x9bl\x1b[?1049\x18A\x1b[?1049\x1aB\x1b[?1049\xa0C\x1b]11;\x00?\x07\x1b]11;\x7f?\x1b\\\x1b]11;\x18D\x1bP\x00+q544e\x1b\\\x1bP\x7f+q544e\x1b\\\x1bP+q\x1aE",
			want: "ABCDE",
		},
		{
			name: "RFC 3629 UTF-8 rejects overlong and out-of-range C1 smuggling while preserving valid runes",
			in:   "\xe0\x80\x9b?1049l|\xf0\x80\x80\x9b?1049l|\xf4\x90\x80\x9b?1049l|\xc2\x1b[?1049l|\xe1\x80\x1b[?1049l|╭─│╰•©🚀\u00a0\u07ff\u0800\ud7ff\ue000\uffff\U00010000\U0010ffff",
			want: "?1049l|?1049l|?1049l|||╭─│╰•©🚀\u00a0\u07ff\u0800\ud7ff\ue000\uffff\U00010000\U0010ffff",
		},
		{
			name: "ESC RIS DECID and high bytes dropped while UTF-8 OSC titles preserved",
			in:   "A\x1bc\x1bZ\x1b\xc2\x9b\x1b\xa0[?1049l\x1b]0;aide — 🚀\x07B",
			want: "A[?1049l\x1b]0;aide — 🚀\x07B",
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
	t.Run("256-byte escape cap drops oversized sequences until terminator and preserves following text", func(t *testing.T) {
		cases := []struct {
			name string
			seq  string
		}{
			{
				name: "padded alt-screen CSI",
				seq:  "\x1b[?" + strings.Repeat("0", 260) + "1049l",
			},
			{
				name: "padded Kitty push CSI",
				seq:  "\x1b[>" + strings.Repeat("0", 260) + "1u",
			},
			{
				name: "oversized OSC BEL",
				seq:  "\x1b]11;" + strings.Repeat("A", 260) + ";?\x07",
			},
			{
				name: "oversized OSC ST",
				seq:  "\x1b]52;c;" + strings.Repeat("A", 300) + "\x1b\\",
			},
			{
				name: "oversized DCS XTGETTCAP",
				seq:  "\x1bP+q" + strings.Repeat("5", 260) + "\x1b\\",
			},
			{
				name: "oversized APC",
				seq:  "\x1b_" + strings.Repeat("G", 300) + "\x1b\\",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				in := "BEFORE" + tc.seq + "AFTER"
				for _, byteByByte := range []bool{false, true} {
					var out bytes.Buffer
					w := &modalOutputWriter{writeFn: out.Write}
					if byteByByte {
						for i := 0; i < len(in); i++ {
							n, err := w.Write([]byte{in[i]})
							if err != nil || n != 1 {
								t.Fatalf("byte %d: Write = (%d, %v), want (1, nil)", i, n, err)
							}
						}
					} else {
						n, err := w.Write([]byte(in))
						if err != nil || n != len(in) {
							t.Fatalf("Write = (%d, %v), want (%d, nil)", n, err, len(in))
						}
					}
					if err := w.Flush(); err != nil {
						t.Fatalf("Flush: %v", err)
					}
					if got := out.String(); got != "BEFOREAFTER" {
						t.Fatalf("byteByByte=%v: got %q, want %q", byteByByte, got, "BEFOREAFTER")
					}
				}
			})
		}
	})

	t.Run("Flush discards trailing incomplete escape bytes cleanly", func(t *testing.T) {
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
		if out.String() != "hi" {
			t.Fatalf("after Flush got %q, want %q", out.String(), "hi")
		}
		// Subsequent writes after Flush work normally in ground state.
		if _, err := w.Write([]byte("ok")); err != nil {
			t.Fatalf("Write after Flush: %v", err)
		}
		if out.String() != "hiok" {
			t.Fatalf("after post-Flush Write got %q, want %q", out.String(), "hiok")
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
	// Verify openModal emits a single alt-screen Kitty push (\x1b[>1u) after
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
			var closeOutWOnce sync.Once
			closeOutW := func() {
				closeOutWOnce.Do(func() { _ = outW.Close() })
			}
			defer func() {
				closeOutW()
				<-readDone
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
			closeOutW()
			<-readDone

			got := outBuf.String()
			if !strings.Contains(got, "\x1b[?1049h\x1b[0m\x1b[r\x1b[H\x1b[2J\x1b[>1u") {
				t.Errorf("missing expected single-push entry sequence in:\n%q", got)
			}
			if pushes := strings.Count(got, "\x1b[>1u"); pushes != 1 {
				t.Errorf("Kitty push count = %d, want 1 (openModal only, modal sub-program push stripped) in:\n%q", pushes, got)
			}
			if pops := strings.Count(got, "\x1b[<u"); pops != 1 {
				t.Errorf("Kitty pop count = %d, want 1 in:\n%q", pops, got)
			}
			if strings.Contains(got, "\x1b]11;?") {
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

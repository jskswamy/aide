package tui

import (
	"context"
	"io"
	"os"
	"sync"
)

type bridgedInputKey struct{}

// WithBridgedInput attaches a bridged input *os.File to ctx so an embedded
// sub-program (such as the standalone dashboard launched from the modal) can
// read input without racing the parent's reader goroutine.
func WithBridgedInput(ctx context.Context, f *os.File) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, bridgedInputKey{}, f)
}

// BridgedInputFromContext retrieves a bridged input *os.File from ctx, or nil
// if none was attached.
func BridgedInputFromContext(ctx context.Context) *os.File {
	if ctx == nil {
		return nil
	}
	f, _ := ctx.Value(bridgedInputKey{}).(*os.File)
	return f
}

// PipeInputBridge adapts a non-*os.File io.Reader (such as sessionhost's
// modalInputReader or io.PipeReader) into sequential per-program *os.File read
// pipes so BubbleTea's kqueue/epoll cancelreader cancels cleanly between
// sub-program handoffs without leaving a blocked fallback reader stealing bytes.
type PipeInputBridge struct {
	chunks chan []byte
	eof    chan struct{}
	stop   chan struct{}
	once   sync.Once
}

// NewPipeInputBridge starts a background pump reading from src into buffered
// chunks for sequential NextPipe consumers. Call Close when finished.
func NewPipeInputBridge(src io.Reader) *PipeInputBridge {
	b := &PipeInputBridge{
		chunks: make(chan []byte, 32),
		eof:    make(chan struct{}),
		stop:   make(chan struct{}),
	}
	if src == nil {
		close(b.eof)
		return b
	}
	go func() {
		defer close(b.eof)
		buf := make([]byte, 4096)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				cp := make([]byte, n)
				copy(cp, buf[:n])
				select {
				case b.chunks <- cp:
				case <-b.stop:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return b
}

// NextPipe allocates a fresh *os.File pipe read end and a cleanup function
// that stops forwarding and closes the pipe when the consumer finishes.
func (b *PipeInputBridge) NextPipe(ctx context.Context) (*os.File, func(), error) {
	if b == nil {
		return nil, func() {}, io.ErrClosedPipe
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, func() {}, err
	}
	pCtx, pCancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = pw.Close() }()
		for {
			select {
			case <-pCtx.Done():
				return
			case <-b.stop:
				return
			case chunk := <-b.chunks:
				if _, werr := pw.Write(chunk); werr != nil {
					return
				}
			case <-b.eof:
				// Drain any buffered chunks before closing pw.
				for {
					select {
					case chunk := <-b.chunks:
						if _, werr := pw.Write(chunk); werr != nil {
							return
						}
					default:
						return
					}
				}
			}
		}
	}()
	cleanup := func() {
		pCancel()
		_ = pr.Close()
		<-done
	}
	return pr, cleanup, nil
}

// Close stops the bridge's forwarding loop.
func (b *PipeInputBridge) Close() {
	if b == nil {
		return
	}
	b.once.Do(func() {
		close(b.stop)
	})
}

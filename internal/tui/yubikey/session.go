// Package yubikey provides a shared BubbleTea prompt/touch modal, async
// Session coordinator, and TTY-gated standalone runners for filippo.io/age
// hardware-key and plugin prompts.
package yubikey

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"filippo.io/age/plugin"
)

const (
	// DefaultTouchWaitMsg is shown when waiting on hardware token interaction.
	DefaultTouchWaitMsg = "Touch your YubiKey (or wait for timeout)..."

	// CancellingTouchWaitMsg is shown when the user presses Esc during a
	// blocking hardware touch wait where filippo.io/age/plugin holds the token
	// connection until interaction finishes or times out.
	CancellingTouchWaitMsg = "Cancelling — finish or let hardware touch time out..."

	// DefaultDrainTimeout bounds Ctrl+C shutdown waits for background work.
	DefaultDrainTimeout = 2 * time.Second
)

var (
	// ErrCancelled indicates an operation was cancelled via Esc, Ctrl+C, or ctx.
	ErrCancelled = errors.New("operation cancelled by user")

	// ErrNotTTY indicates an interactive prompt runner was invoked without a TTY.
	ErrNotTTY = errors.New("hardware key prompt requires an interactive terminal (TTY)")
)

// PromptKind identifies which interactive prompt the age plugin requested.
type PromptKind int

const (
	// PromptNone indicates no input/confirm dialog is active (idle or touch wait).
	PromptNone PromptKind = iota
	// PromptRequestValue indicates the plugin requested text or a secret PIN.
	PromptRequestValue
	// PromptConfirm indicates the plugin requested a yes/no confirmation.
	PromptConfirm
)

// Prompt carries a plugin prompt request from a background worker to the UI.
type Prompt struct {
	Kind       PromptKind
	PluginName string
	Prompt     string
	Secret     bool
	Yes        string
	No         string
}

// Reply returns the user's response from the UI back to the waiting plugin call.
type Reply struct {
	Value    string
	ChoseYes bool
	Err      error
}

// Event carries non-blocking informational messages and WaitTimer ticks from an
// age plugin to the UI.
type Event struct {
	PluginName  string
	Message     string
	IsWaitTimer bool
}

// PromptMsg is delivered to BubbleTea Update loops when a plugin asks for input.
type PromptMsg struct {
	Session *Session
	Prompt  Prompt
}

// EventMsg is delivered to BubbleTea Update loops for DisplayMessage/WaitTimer.
type EventMsg struct {
	Session *Session
	Event   Event
}

// DoneMsg is delivered to BubbleTea Update loops once the background session's
// work has finished and its Done channel has been closed.
type DoneMsg struct {
	Session *Session
	Err     error
}

// NewPluginClientUI constructs a *plugin.ClientUI backed by caller-supplied
// prompt/event channels/handlers so all plugin dialogs route cleanly through
// BubbleTea without touching /dev/tty.
func NewPluginClientUI(
	askPrompt func(Prompt) (Reply, error),
	emitEvent func(Event),
	cancelCh <-chan struct{},
	cancelErr error,
) *plugin.ClientUI {
	if cancelErr == nil {
		cancelErr = ErrCancelled
	}
	isCancelled := func() bool {
		if cancelCh == nil {
			return false
		}
		select {
		case <-cancelCh:
			return true
		default:
			return false
		}
	}

	return &plugin.ClientUI{
		DisplayMessage: func(name, message string) error {
			if isCancelled() {
				return cancelErr
			}
			msg := strings.TrimSpace(message)
			if msg == "" {
				msg = DefaultTouchWaitMsg
			}
			if emitEvent != nil {
				emitEvent(Event{PluginName: name, Message: msg})
			}
			return nil
		},
		WaitTimer: func(name string) {
			if emitEvent != nil {
				emitEvent(Event{
					PluginName:  name,
					Message:     DefaultTouchWaitMsg,
					IsWaitTimer: true,
				})
			}
		},
		RequestValue: func(name, prompt string, secret bool) (string, error) {
			if isCancelled() {
				return "", cancelErr
			}
			if askPrompt == nil {
				return "", cancelErr
			}
			r, err := askPrompt(Prompt{
				Kind:       PromptRequestValue,
				PluginName: name,
				Prompt:     prompt,
				Secret:     secret,
			})
			if err != nil {
				return "", err
			}
			if r.Err != nil {
				return "", r.Err
			}
			return r.Value, nil
		},
		Confirm: func(name, prompt, yes, no string) (bool, error) {
			if isCancelled() {
				return false, cancelErr
			}
			if askPrompt == nil {
				return false, cancelErr
			}
			r, err := askPrompt(Prompt{
				Kind:       PromptConfirm,
				PluginName: name,
				Prompt:     prompt,
				Yes:        yes,
				No:         no,
			})
			if err != nil {
				return false, err
			}
			if r.Err != nil {
				return false, r.Err
			}
			return r.ChoseYes, nil
		},
	}
}

// Session coordinates an asynchronous secret / age-plugin operation with a
// BubbleTea UI over typed channels. Its Done channel closes before DoneMsg is
// dispatched, guaranteeing retry blockers release strictly after goroutine exit.
type Session struct {
	promptCh   chan Prompt
	eventCh    chan Event
	replyCh    chan Reply
	cancelCh   chan struct{}
	cancelFn   context.CancelFunc
	cancelOnce sync.Once
	doneCh     chan struct{}
	errCh      chan error

	mu      sync.Mutex
	doneErr error
}

// Start launches fn in a background goroutine wired to a channel-backed
// *plugin.ClientUI. Cancelling ctx (or calling Cancel) cancels the session
// context passed to fn; fn still owns closing Done() once any in-flight
// smartcard connection unwinds.
func Start(ctx context.Context, fn func(context.Context, *plugin.ClientUI) error) *Session {
	if ctx == nil {
		ctx = context.Background()
	}
	sessCtx, sessCancel := context.WithCancel(ctx)
	s := &Session{
		promptCh: make(chan Prompt),
		eventCh:  make(chan Event, 16),
		replyCh:  make(chan Reply),
		cancelCh: make(chan struct{}),
		cancelFn: sessCancel,
		doneCh:   make(chan struct{}),
		errCh:    make(chan error, 1),
	}

	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				s.Cancel()
			case <-s.doneCh:
			}
		}()
	}

	go func() {
		var err error
		if fn != nil {
			err = fn(sessCtx, s.ClientUI())
		}
		sessCancel()
		if s.IsCancelled() && err != nil && !errors.Is(err, ErrCancelled) {
			err = fmt.Errorf("%w: %w", ErrCancelled, err)
		}

		s.mu.Lock()
		s.doneErr = err
		s.mu.Unlock()

		// Close doneCh strictly BEFORE emitting on errCh so receivers of DoneMsg
		// observe a closed Done() channel immediately.
		close(s.doneCh)
		s.errCh <- err
	}()

	return s
}

// ClientUI returns a *plugin.ClientUI bound to this Session's channels.
func (s *Session) ClientUI() *plugin.ClientUI {
	return NewPluginClientUI(
		func(p Prompt) (Reply, error) {
			select {
			case s.promptCh <- p:
			case <-s.cancelCh:
				return Reply{}, ErrCancelled
			}
			select {
			case r := <-s.replyCh:
				return r, nil
			case <-s.cancelCh:
				return Reply{}, ErrCancelled
			}
		},
		func(ev Event) {
			select {
			case s.eventCh <- ev:
			case <-s.doneCh:
			default:
			}
		},
		s.cancelCh,
		ErrCancelled,
	)
}

// Cancel signals cancellation idempotently via sync.Once.
func (s *Session) Cancel() {
	if s == nil {
		return
	}
	s.cancelOnce.Do(func() {
		close(s.cancelCh)
		if s.cancelFn != nil {
			s.cancelFn()
		}
	})
}

// IsCancelled reports whether Cancel (or context cancellation) has been triggered.
func (s *Session) IsCancelled() bool {
	if s == nil {
		return false
	}
	select {
	case <-s.cancelCh:
		return true
	default:
		return false
	}
}

// SendReply delivers an interactive response to the waiting ClientUI callback.
func (s *Session) SendReply(r Reply) {
	if s == nil {
		return
	}
	select {
	case s.replyCh <- r:
	case <-s.cancelCh:
	case <-s.doneCh:
	}
}

// Done returns a channel closed once the session goroutine exits.
func (s *Session) Done() <-chan struct{} {
	if s == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return s.doneCh
}

// WaitDrain waits up to timeout for Done() to close.
func (s *Session) WaitDrain(timeout time.Duration) {
	if s == nil {
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-s.doneCh:
	case <-timer.C:
	}
}

// Err returns the session's final error (only authoritative after Done() closes).
func (s *Session) Err() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.doneErr
}

// WaitCmd returns a BubbleTea command that waits for the next PromptMsg,
// EventMsg, or DoneMsg from this Session.
func (s *Session) WaitCmd() tea.Cmd {
	if s == nil {
		return nil
	}
	return func() tea.Msg {
		select {
		case p := <-s.promptCh:
			return PromptMsg{Session: s, Prompt: p}
		case ev := <-s.eventCh:
			return EventMsg{Session: s, Event: ev}
		case err := <-s.errCh:
			return DoneMsg{Session: s, Err: err}
		}
	}
}

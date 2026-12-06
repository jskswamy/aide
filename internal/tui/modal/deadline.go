package modal

import (
	"context"
	"sync"
	"time"

	"filippo.io/age/plugin"
)

const defaultValidateTimeout = 15 * time.Second

// pausableDeadline manages a countdown context that pauses while interactive
// hardware-key prompts (PIN entry, confirm, or blocking hardware touch waits)
// are in progress, ensuring user reaction time does not count against
// validation deadlines.
type pausableDeadline struct {
	mu         sync.Mutex
	ctx        context.Context
	cancel     context.CancelFunc
	remaining  time.Duration
	startedAt  time.Time
	running    bool
	pauseDepth int
	gen        uint64
	timer      *time.Timer
	stopped    bool
	timedOut   bool
}

func newPausableDeadline(parent context.Context, timeout time.Duration) *pausableDeadline {
	if parent == nil {
		parent = context.Background()
	}
	if timeout <= 0 {
		timeout = defaultValidateTimeout
	}
	ctx, cancel := context.WithCancel(parent)
	d := &pausableDeadline{
		ctx:       ctx,
		cancel:    cancel,
		remaining: timeout,
		running:   true,
		startedAt: time.Now(),
		gen:       1,
	}
	d.timer = time.AfterFunc(timeout, func() {
		d.onExpire(1)
	})
	return d
}

func (d *pausableDeadline) onExpire(gen uint64) {
	d.mu.Lock()
	if d.stopped || !d.running || d.gen != gen {
		d.mu.Unlock()
		return
	}
	d.stopped = true
	d.running = false
	d.timedOut = true
	cancel := d.cancel
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (d *pausableDeadline) Context() context.Context {
	return d.ctx
}

// Pause halts the countdown while interactive input or touch waits are active.
func (d *pausableDeadline) Pause() {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped {
		return
	}
	d.pauseDepth++
	if d.pauseDepth == 1 && d.running {
		if d.timer != nil {
			d.timer.Stop()
			d.timer = nil
		}
		elapsed := time.Since(d.startedAt)
		d.remaining -= elapsed
		if d.remaining < 0 {
			d.remaining = 0
		}
		d.running = false
		d.gen++
	}
}

// Resume restarts the countdown once the matching Pause finishes.
func (d *pausableDeadline) Resume() {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.stopped || d.pauseDepth == 0 {
		d.mu.Unlock()
		return
	}
	d.pauseDepth--
	if d.pauseDepth > 0 || d.running {
		d.mu.Unlock()
		return
	}
	if d.remaining <= 0 {
		d.stopped = true
		d.timedOut = true
		cancel := d.cancel
		d.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return
	}
	d.gen++
	gen := d.gen
	rem := d.remaining
	d.running = true
	d.startedAt = time.Now()
	d.timer = time.AfterFunc(rem, func() {
		d.onExpire(gen)
	})
	d.mu.Unlock()
}

// Stop stops the timer and releases deadline context resources.
func (d *pausableDeadline) Stop() {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return
	}
	d.stopped = true
	d.running = false
	d.gen++
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	cancel := d.cancel
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// TimedOut reports whether the deadline actually expired (not explicitly stopped).
func (d *pausableDeadline) TimedOut() bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.timedOut
}

// wrapDeadlineClientUI returns a *plugin.ClientUI wrapper around ui that pauses
// dl while interactive PIN/confirm dialogs or blocking touch waits run.
func wrapDeadlineClientUI(ui *plugin.ClientUI, dl *pausableDeadline) (*plugin.ClientUI, func()) {
	if ui == nil {
		return nil, func() {}
	}
	var touchMu sync.Mutex
	var touchPaused bool
	pauseTouch := func() {
		touchMu.Lock()
		if !touchPaused {
			touchPaused = true
			dl.Pause()
		}
		touchMu.Unlock()
	}
	resumeTouch := func() {
		touchMu.Lock()
		if touchPaused {
			touchPaused = false
			dl.Resume()
		}
		touchMu.Unlock()
	}

	wrapped := &plugin.ClientUI{
		DisplayMessage: func(name, message string) error {
			pauseTouch()
			if ui.DisplayMessage != nil {
				return ui.DisplayMessage(name, message)
			}
			return nil
		},
		WaitTimer: func(name string) {
			pauseTouch()
			if ui.WaitTimer != nil {
				ui.WaitTimer(name)
			}
		},
		RequestValue: func(name, prompt string, secret bool) (string, error) {
			dl.Pause()
			defer dl.Resume()
			if ui.RequestValue != nil {
				return ui.RequestValue(name, prompt, secret)
			}
			return "", nil
		},
		Confirm: func(name, prompt, yes, no string) (bool, error) {
			dl.Pause()
			defer dl.Resume()
			if ui.Confirm != nil {
				return ui.Confirm(name, prompt, yes, no)
			}
			return false, nil
		},
	}
	return wrapped, resumeTouch
}

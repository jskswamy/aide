package modal

import (
	"context"
	"fmt"
	"io"
	"os"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/jskswamy/aide/internal/tui"
)

type dashboardRouteCtxKey struct{}

// WithDashboardRoute attaches a target dashboard route onto ctx so OpenDashboard
// callbacks can land directly on the owning route (e.g. from Tab 5 Doctor).
func WithDashboardRoute(ctx context.Context, route string) context.Context {
	if route == "" {
		return ctx
	}
	return context.WithValue(ctx, dashboardRouteCtxKey{}, route)
}

// DashboardRouteFromContext returns the target dashboard route attached to ctx, or "".
func DashboardRouteFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(dashboardRouteCtxKey{}).(string)
	return v
}

// Run executes the interactive mid-session modal BubbleTea program inside the
// caller-managed alternate screen and returns the user's decision.
//
// When OutcomeOpenDashboard is triggered and Deps.OpenDashboard is configured,
// Run invokes OpenDashboard(ctx) in-place and re-enters the modal preserving
// DraftState and active tab until the user closes or confirms a restart.
func Run(ctx context.Context, req Request) (Result, error) {
	m := NewModel(req)

	bridge := req.InputBridge
	if bridge == nil && req.Input != nil {
		if _, isFile := req.Input.(*os.File); !isFile {
			bridge = tui.NewPipeInputBridge(req.Input)
			defer bridge.Close()
		}
	}

	for {
		subCtx, subCancel := context.WithCancel(ctx)
		progInput := req.Input
		cleanupInput := func() {}
		if bridge != nil {
			pr, clean, berr := bridge.NextPipe(subCtx)
			if berr != nil {
				subCancel()
				return Result{Outcome: OutcomeClose}, fmt.Errorf("bridge input pipe: %w", berr)
			}
			progInput = pr
			cleanupInput = clean
		}

		prof := tui.EnvColorProfile()
		if m.theme.NoColor {
			prof = colorprofile.Ascii
		}
		opts := []tea.ProgramOption{
			tea.WithContext(subCtx),
			tea.WithInput(progInput),
			tea.WithOutput(req.Output),
			tea.WithColorProfile(prof),
			tea.WithoutSignalHandler(),
		}
		if m.width > 0 && m.height > 0 {
			opts = append(opts, tea.WithWindowSize(m.width, m.height))
		}
		prog := tea.NewProgram(m, opts...)

		var resizeDone chan struct{}
		if req.ResizeCh != nil {
			resizeDone = make(chan struct{})
			go func(done chan struct{}) {
				defer close(done)
				for {
					select {
					case <-subCtx.Done():
						return
					case sz, ok := <-req.ResizeCh:
						if !ok {
							return
						}
						prog.Send(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
					}
				}
			}(resizeDone)
		}

		finalModel, err := prog.Run()
		subCancel()
		cleanupInput()
		if resizeDone != nil {
			<-resizeDone
		}

		if fm, ok := finalModel.(Model); ok {
			m = fm
		}
		m.cancelApplyAndDrain()
		if err != nil && ctx.Err() == nil {
			return Result{Outcome: OutcomeClose}, err
		}

		res := m.Result()
		if res.Outcome == OutcomeOpenDashboard {
			if req.Deps.OpenDashboard != nil {
				dashCtx, dashCancel := context.WithCancel(ctx)
				cleanDashInput := func() {}
				var berr error
				if bridge != nil {
					if dPr, dClean, err := bridge.NextPipe(dashCtx); err != nil {
						berr = err
					} else {
						dashCtx = tui.WithBridgedInput(dashCtx, dPr)
						cleanDashInput = dClean
					}
				}
				if berr != nil {
					dashCancel()
					m.infoMsg = "Dashboard error: " + berr.Error()
				} else {
					if res.TargetRoute != "" {
						dashCtx = WithDashboardRoute(dashCtx, res.TargetRoute)
					}
					if req.Output != nil {
						_, _ = io.WriteString(req.Output, "\x1b[0m\x1b[r\x1b[H\x1b[2J")
					}
					derr := req.Deps.OpenDashboard(dashCtx)
					dashCancel()
					cleanDashInput()
					if req.Output != nil {
						_, _ = io.WriteString(req.Output, "\x1b[0m\x1b[r\x1b[H\x1b[2J")
					}
					if derr != nil {
						m.infoMsg = "Dashboard error: " + derr.Error()
					} else {
						if req.Deps.ReloadState != nil {
							reg, insp := req.Deps.ReloadState(ctx)
							m.ReloadFromDashboard(reg, insp)
						}
						if req.ConfigChanged != nil {
							m.SetConfigUpdated(req.ConfigChanged())
						}
					}
				}
			} else {
				m.infoMsg = "Standalone dashboard unavailable in modal (run: aide config)"
			}
			if req.CurrentSize != nil {
				if w, h := req.CurrentSize(); w > 0 && h > 0 && (w != m.width || h != m.height) {
					updated, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
					if fm, ok := updated.(Model); ok {
						m = fm
					}
				}
			}
			if m.ActiveTabID() == "ask" {
				_ = m.ask.EnsureOpen()
			}
			m.result = Result{Outcome: OutcomeClose}
			continue
		}
		return res, nil
	}
}

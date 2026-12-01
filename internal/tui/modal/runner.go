package modal

import (
	"context"
	"os"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jskswamy/aide/internal/tui"
)

// Run executes the interactive mid-session modal BubbleTea program inside the
// caller-managed alternate screen and returns the user's decision.
//
// When OutcomeOpenDashboard is triggered and Deps.OpenDashboard is configured,
// Run invokes OpenDashboard(ctx) in-place and re-enters the modal preserving
// DraftState and active tab until the user closes or confirms a restart.
func Run(ctx context.Context, req Request) (Result, error) {
	m := NewModel(req)

	var bridge *tui.PipeInputBridge
	if req.Input != nil {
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
			if berr == nil {
				progInput = pr
				cleanupInput = clean
			}
		}

		opts := []tea.ProgramOption{
			tea.WithContext(subCtx),
			tea.WithInput(progInput),
			tea.WithOutput(req.Output),
			tea.WithoutSignalHandler(),
			tea.WithoutBracketedPaste(),
			tea.WithMouseCellMotion(),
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
		if err != nil && ctx.Err() == nil {
			return Result{Outcome: OutcomeClose}, err
		}

		res := m.Result()
		if res.Outcome == OutcomeOpenDashboard {
			if req.Deps.OpenDashboard != nil {
				dashCtx, dashCancel := context.WithCancel(ctx)
				cleanDashInput := func() {}
				if bridge != nil {
					if dPr, dClean, berr := bridge.NextPipe(dashCtx); berr == nil {
						dashCtx = tui.WithBridgedInput(dashCtx, dPr)
						cleanDashInput = dClean
					}
				}
				derr := req.Deps.OpenDashboard(dashCtx)
				dashCancel()
				cleanDashInput()
				if derr != nil {
					m.infoMsg = "Dashboard error: " + derr.Error()
				} else if req.Deps.ReloadState != nil {
					reg, insp := req.Deps.ReloadState(ctx)
					m.ReloadFromDashboard(reg, insp)
				}
			} else {
				m.infoMsg = "Standalone dashboard unavailable in modal (run: aide config)"
			}
			m.result = Result{Outcome: OutcomeClose}
			continue
		}
		return res, nil
	}
}

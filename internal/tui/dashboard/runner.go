package dashboard

import (
	"context"
	"io"
	"math"
	"os"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui"
	"golang.org/x/term"
)

// Run launches the full-screen BubbleTea dashboard program and blocks until
// exit or ctx cancellation.
func Run(ctx context.Context, cfg Config) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg = normalizeConfig(cfg)

	m := NewModel(cfg)

	progCtx, progCancel := context.WithCancel(ctx)
	defer progCancel()

	progInput := cfg.Input
	var bridge *tui.PipeInputBridge
	cleanupPipe := func() {}
	if cfg.Input != nil {
		if _, isFile := cfg.Input.(*os.File); !isFile {
			bridge = tui.NewPipeInputBridge(cfg.Input)
			defer bridge.Close()
			if pr, clean, err := bridge.NextPipe(progCtx); err == nil {
				progInput = pr
				cleanupPipe = clean
			}
		}
	}
	defer cleanupPipe()

	opts := []tea.ProgramOption{
		tea.WithContext(progCtx),
		tea.WithInput(progInput),
		tea.WithOutput(cfg.Output),
	}
	if cfg.UseAltScreen && !cfg.Embedded {
		opts = append(opts, tea.WithAltScreen())
	}
	if cfg.UseAltScreen || cfg.Embedded {
		opts = append(opts, tea.WithMouseCellMotion())
	}
	if cfg.Embedded {
		opts = append(opts, tea.WithoutSignalHandler(), tea.WithoutBracketedPaste())
	}

	prog := tea.NewProgram(m, opts...)

	var resizeDone chan struct{}
	if cfg.ResizeCh != nil {
		resizeDone = make(chan struct{})
		go func(done chan struct{}) {
			defer close(done)
			for {
				select {
				case <-progCtx.Done():
					return
				case sz, ok := <-cfg.ResizeCh:
					if !ok {
						return
					}
					prog.Send(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
				}
			}
		}(resizeDone)
	}

	_, err := prog.Run()
	progCancel()
	cleanupPipe()
	if resizeDone != nil {
		<-resizeDone
	}
	return err
}

func normalizeConfig(cfg Config) Config {
	if cfg.ConfigDir == "" {
		cfg.ConfigDir = config.Dir()
	}
	if cfg.CWD == "" {
		if cwd, err := os.Getwd(); err == nil {
			cfg.CWD = cwd
		}
	}
	if cfg.HomeDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			cfg.HomeDir = home
		}
	}
	if cfg.StateDir == "" && cfg.HomeDir != "" {
		cfg.StateDir = sessionctl.DefaultStateDir(cfg.HomeDir)
	}
	if cfg.Input == nil {
		cfg.Input = os.Stdin
	}
	if cfg.Output == nil {
		cfg.Output = os.Stdout
	}
	if cfg.Cols <= 0 || cfg.Rows <= 0 {
		cols, rows := 80, 24
		if f, ok := cfg.Output.(*os.File); ok {
			fd := f.Fd()
			if fd <= math.MaxInt {
				if w, h, err := term.GetSize(int(fd)); err == nil && w > 0 && h > 0 {
					cols, rows = w, h
				}
			}
		}
		if cfg.Cols <= 0 {
			cfg.Cols = cols
		}
		if cfg.Rows <= 0 {
			cfg.Rows = rows
		}
	}
	return cfg
}

func buildDashboardTheme(out io.Writer) tui.Theme {
	return tui.NewOutputTheme(out)
}

package dashboard

import (
	"context"
	"fmt"
	"math"
	"os"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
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
			pr, clean, err := bridge.NextPipe(progCtx)
			if err != nil {
				return fmt.Errorf("bridge input pipe: %w", err)
			}
			progInput = pr
			cleanupPipe = clean
		}
	}
	defer cleanupPipe()

	prof := tui.EnvColorProfile()
	if m.theme.NoColor {
		prof = colorprofile.Ascii
	} else if cfg.NoColor != nil && prof < colorprofile.ANSI {
		prof = colorprofile.ANSI
	}

	opts := []tea.ProgramOption{
		tea.WithContext(progCtx),
		tea.WithInput(progInput),
		tea.WithOutput(cfg.Output),
		tea.WithColorProfile(prof),
	}
	if cfg.Cols > 0 && cfg.Rows > 0 {
		opts = append(opts, tea.WithWindowSize(cfg.Cols, cfg.Rows))
	}
	if cfg.Embedded {
		opts = append(opts, tea.WithoutSignalHandler())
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

	finalModel, err := prog.Run()
	if fm, ok := finalModel.(Model); ok {
		fm.cancelCommitAndDrain()
		fm.zeroPendingSecrets()
	} else {
		m.cancelCommitAndDrain()
		m.zeroPendingSecrets()
	}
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
		cfg.StateDir = fsutil.StateDir(cfg.HomeDir)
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

func buildDashboardTheme(noColor *bool) tui.Theme {
	return tui.NewTheme(tui.ThemeOptions{NoColor: noColor})
}

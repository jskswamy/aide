// Package darkbg initializes Lipgloss's default renderer background polarity
// from COLORFGBG before bubbletea's package init() runs lipgloss.HasDarkBackground().
//
// Because bubbletea@v1.3.10 calls lipgloss.HasDarkBackground() inside its own
// init() and Go's linker orders github.com/charmbracelet/bubbletea.init() before
// any github.com/jskswamy/aide/... init(), a C constructor temporarily parks
// TTY stdout onto /dev/null during Go package initialization so termenv sees a
// non-TTY and skips its 5s OSC 11 terminal query. darkbg.init() immediately
// restores the original TTY stdout FD, refreshes termenv's default output, and
// sets Lipgloss's explicit dark-background polarity from COLORFGBG.
package darkbg

/*
#include <fcntl.h>
#include <unistd.h>

static int aide_saved_stdout_fd = -1;

__attribute__((constructor))
static void aide_preinit_suppress_osc11(void) {
	if (!isatty(STDOUT_FILENO)) {
		return;
	}
	int saved = fcntl(STDOUT_FILENO, F_DUPFD_CLOEXEC, 3);
	if (saved < 0) {
		return;
	}
	int devnull = open("/dev/null", O_WRONLY | O_CLOEXEC);
	if (devnull < 0) {
		close(saved);
		return;
	}
	if (dup2(devnull, STDOUT_FILENO) < 0) {
		close(devnull);
		close(saved);
		return;
	}
	close(devnull);
	aide_saved_stdout_fd = saved;
}

static void aide_restore_stdout(void) {
	if (aide_saved_stdout_fd >= 0) {
		dup2(aide_saved_stdout_fd, STDOUT_FILENO);
		close(aide_saved_stdout_fd);
		aide_saved_stdout_fd = -1;
	}
}
*/
import "C"

import (
	"os"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

func init() {
	C.aide_restore_stdout()
	out := termenv.NewOutput(os.Stdout)
	termenv.SetDefaultOutput(out)
	lipgloss.SetDefaultRenderer(lipgloss.NewRenderer(os.Stdout))
	lipgloss.SetHasDarkBackground(DetectFromEnv())
}

// DetectFromEnv inspects COLORFGBG safely without sending OSC 11 queries to
// the terminal. Standard ANSI palette: 0-6 and 8 are dark; 7 and 9-15 are light.
// Defaults to true when COLORFGBG is unset or unparseable.
func DetectFromEnv() bool {
	if colorFGBG := os.Getenv("COLORFGBG"); strings.Contains(colorFGBG, ";") {
		parts := strings.Split(colorFGBG, ";")
		if bg, err := strconv.Atoi(strings.TrimSpace(parts[len(parts)-1])); err == nil {
			return bg == 8 || bg < 7
		}
	}
	return true
}

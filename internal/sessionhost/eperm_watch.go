package sessionhost

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jskswamy/aide/internal/homepath"
)

const maxEPERMLineBytes = 4096

var (
	oscSeqRE     = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	csiSeqRE     = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	epermLineRE  = regexp.MustCompile(`(?i)\b(eperm|eacces|erofs)\b|operation not permitted|permission denied|read-only file system|access denied|sandbox:.*deny`)
	quotedPathRE = regexp.MustCompile(`['"](~?/[^'"]+)['"]`)
	verbPathRE   = regexp.MustCompile(`(?i)\b(?:open|write|stat|read|mkdir|unlink|chmod|access)\s+(~?/[^\s:'",;)]+)`)
	colonPathRE  = regexp.MustCompile(`:\s*(~?/[^\s:'",;)]+)`)
	spacePathRE  = regexp.MustCompile(`\s+(~?/[^\s:'",;)]+)`)
)

// epermWatcher incrementally scans PTY output chunks for sandbox permission
// denial lines and deduplicates normalized denied paths within a generation.
type epermWatcher struct {
	mu       sync.Mutex
	lineBuf  []byte
	notified map[string]bool
	active   atomic.Bool
}

func newEPERMWatcher() *epermWatcher {
	return &epermWatcher{
		notified: make(map[string]bool),
	}
}

// ClearActive atomically clears and returns the prior active state.
func (w *epermWatcher) ClearActive() bool {
	return w.active.Swap(false)
}

// Feed processes a raw PTY chunk, splitting on CR/LF and scanning completed lines
// for EPERM/EACCES/EROFS errors. It returns the first newly observed normalized
// denied path and whether the operation appeared to be a write denial.
func (w *epermWatcher) Feed(chunk []byte, homeDir string) (deniedPath string, writeDenied bool, matched bool) {
	if len(chunk) == 0 {
		return "", false, false
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	for _, b := range chunk {
		if b == '\n' || b == '\r' {
			if len(w.lineBuf) > 0 {
				rawLine := string(w.lineBuf)
				w.lineBuf = w.lineBuf[:0]
				if !matched {
					if path, write, ok := w.inspectLineLocked(rawLine, homeDir); ok {
						deniedPath = path
						writeDenied = write
						matched = true
					}
				}
			}
			continue
		}
		if len(w.lineBuf) < maxEPERMLineBytes {
			w.lineBuf = append(w.lineBuf, b)
		}
	}

	return deniedPath, writeDenied, matched
}

func (w *epermWatcher) inspectLineLocked(rawLine, homeDir string) (string, bool, bool) {
	stripped := oscSeqRE.ReplaceAllString(rawLine, "")
	stripped = csiSeqRE.ReplaceAllString(stripped, "")
	line := strings.TrimSpace(stripped)
	if line == "" || !epermLineRE.MatchString(line) {
		return "", false, false
	}

	rawPath := extractEPERMPath(line)
	if rawPath == "" {
		return "", false, false
	}

	expanded := homepath.Expand(rawPath, homeDir)
	if expanded == "" {
		return "", false, false
	}
	cleanPath := filepath.Clean(expanded)
	if cleanPath == "" || cleanPath == "/" {
		return "", false, false
	}

	if w.notified[cleanPath] {
		return "", false, false
	}
	w.notified[cleanPath] = true
	w.active.Store(true)
	return cleanPath, isWriteDeniedLine(line), true
}

func extractEPERMPath(line string) string {
	for _, re := range []*regexp.Regexp{quotedPathRE, verbPathRE, colonPathRE, spacePathRE} {
		if m := re.FindStringSubmatch(line); len(m) > 1 {
			p := strings.TrimRight(m[1], ":,.'\")")
			if isValidEPERMPath(p) {
				return p
			}
		}
	}
	return ""
}

func isValidEPERMPath(p string) bool {
	if len(p) <= 1 || strings.HasPrefix(p, "//") {
		return false
	}
	return strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~/")
}

func isWriteDeniedLine(line string) bool {
	low := strings.ToLower(line)
	for _, kw := range []string{
		"write ",
		"read-only file system",
		"erofs",
		"mkdir",
		"unlink",
		"create",
		"chmod",
		"o_wronly",
		"o_rdwr",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func (h *Host) hotkeyHintLabel() string {
	h.stateMu.Lock()
	defer h.stateMu.Unlock()
	return h.hotkeyHintLabelLocked()
}

func (h *Host) hotkeyHintLabelLocked() string {
	if h.prefixCfg.Enabled && h.prefixCfg.PrefixKey != 0 {
		prefix := formatCtrlByte(h.prefixCfg.PrefixKey)
		for _, target := range []HotkeyAction{HotkeyModal, HotkeyCapabilities} {
			for _, b := range h.prefixCfg.Bindings {
				if !b.IsDirectChord && b.Action == target && b.Key != 0 {
					return fmt.Sprintf("%s %c", prefix, b.Key)
				}
			}
		}
	}
	return formatCtrlByte(h.tuiKey)
}

func formatCtrlByte(b byte) string {
	switch {
	case b >= 1 && b <= 26:
		return fmt.Sprintf("Ctrl+%c", 'A'+b-1)
	case b == 0x1d:
		return "Ctrl+]"
	case b == 0x1c:
		return "Ctrl+\\"
	case b == 0x1e:
		return "Ctrl+^"
	case b == 0x1f:
		return "Ctrl+_"
	default:
		return "Ctrl+]"
	}
}

package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/provision"
)

var claudeEventMap = map[string]string{
	"pre_tool":      "PreToolUse",
	"post_tool":     "PostToolUse",
	"session_start": "SessionStart",
	"session_end":   "SessionEnd",
	"notification":  "Notification",
	"stop":          "Stop",
}

var claudeMatcherMap = map[string]string{
	"shell": "Bash",
}

// toNativeMatcher returns the Claude Code native matcher for an aide matcher.
// Known aide-internal names are translated via claudeMatcherMap; all others
// pass through unchanged. The empty string is the "match all" sentinel and
// is written as no matcher field in settings.json.
func toNativeMatcher(m string) string {
	if n, ok := claudeMatcherMap[m]; ok {
		return n
	}
	return m
}

func settingsPath(ctx provision.Context) string {
	return filepath.Join(provision.EnvOrHomePath(ctx, "CLAUDE_CONFIG_DIR", ".claude"), "settings.json")
}

// ReadHooks returns all hooks currently in settings.json, including
// user-added entries. Ownership tracking is via managed.json, not markers.
func (d *Driver) ReadHooks(ctx provision.Context) ([]provision.Hook, error) {
	raw, err := readSettings(ctx)
	if err != nil {
		return nil, err
	}
	hooksRaw, _ := raw["hooks"].(map[string]interface{})
	var out []provision.Hook
	for nativeEvent, entries := range hooksRaw {
		norm := provision.ReverseLookup(claudeEventMap, nativeEvent, nativeEvent)
		entryList, _ := entries.([]interface{})
		for _, e := range entryList {
			entry, _ := e.(map[string]interface{})
			hookList, _ := entry["hooks"].([]interface{})
			nativeMatcher := strVal(entry, "matcher")
			normMatcher := provision.ReverseLookup(claudeMatcherMap, nativeMatcher, nativeMatcher)
			for _, hi := range hookList {
				item, _ := hi.(map[string]interface{})
				cmd := strVal(item, "command")
				if cmd == "" {
					continue
				}
				cmd = provision.ExpandPath(cmd, ctx.HomeDir)
				out = append(out, provision.Hook{
					Event:   norm,
					Matcher: normMatcher,
					Command: cmd,
				})
			}
		}
	}
	return out, nil
}

// WriteHooks atomically reconciles hooks in settings.json.
// prevManaged entries are removed; desired entries are added.
// Hooks not in prevManaged (user-added) are left untouched.
func (d *Driver) WriteHooks(ctx provision.Context, prevManaged []provision.Hook, desired []provision.Hook) error {
	path := settingsPath(ctx)
	raw, err := readSettings(ctx)
	if err != nil {
		return err
	}

	if raw["hooks"] == nil {
		raw["hooks"] = map[string]interface{}{}
	}
	hooksObj, ok := raw["hooks"].(map[string]interface{})
	if !ok {
		hooksObj = map[string]interface{}{}
		raw["hooks"] = hooksObj
	}

	// Build a removal set keyed by (nativeEvent, nativeMatcher, command).
	type hookID struct{ event, matcher, command string }
	removeSet := map[hookID]bool{}
	for _, h := range prevManaged {
		nativeEvent := claudeEventMap[h.Event]
		if nativeEvent == "" {
			nativeEvent = h.Event
		}
		nm := toNativeMatcher(h.Matcher)
		removeSet[hookID{nativeEvent, nm, h.Command}] = true
		if nm != "" {
			// Backward compat: also remove the empty-matcher form written by
			// older aide versions that dropped unknown matchers.
			removeSet[hookID{nativeEvent, "", h.Command}] = true
		}
	}

	// Remove prevManaged entries from every bucket.
	for event, entries := range hooksObj {
		entryList, _ := entries.([]interface{})
		var keptEntries []interface{}
		for _, e := range entryList {
			entry, _ := e.(map[string]interface{})
			hookList, _ := entry["hooks"].([]interface{})
			matcher := strVal(entry, "matcher")
			var keptItems []interface{}
			for _, hi := range hookList {
				item, _ := hi.(map[string]interface{})
				cmd := strVal(item, "command")
				if !removeSet[hookID{event, matcher, cmd}] {
					keptItems = append(keptItems, hi)
				}
			}
			if len(keptItems) > 0 {
				entry["hooks"] = keptItems
				keptEntries = append(keptEntries, entry)
			}
		}
		if len(keptEntries) == 0 {
			delete(hooksObj, event)
		} else {
			hooksObj[event] = keptEntries
		}
	}

	// Add desired hooks, grouped by (nativeEvent, nativeMatcher).
	// bucketRefs holds a direct reference to each created bucket map so
	// that additional commands for the same (event, matcher) pair are
	// appended to the correct entry rather than always to the last one.
	type bucketKey struct{ event, matcher string }
	bucketRefs := map[bucketKey]map[string]interface{}{}
	for _, h := range desired {
		nativeEvent := claudeEventMap[h.Event]
		if nativeEvent == "" {
			nativeEvent = h.Event
		}
		nativeMatcher := toNativeMatcher(h.Matcher)
		bk := bucketKey{nativeEvent, nativeMatcher}
		if _, exists := bucketRefs[bk]; !exists {
			entry := map[string]interface{}{
				"hooks": []interface{}{},
			}
			if nativeMatcher != "" {
				entry["matcher"] = nativeMatcher
			}
			existing, _ := hooksObj[nativeEvent].([]interface{})
			existing = append(existing, entry)
			hooksObj[nativeEvent] = existing
			bucketRefs[bk] = entry
		}
		bucket := bucketRefs[bk]
		items, _ := bucket["hooks"].([]interface{})
		bucket["hooks"] = append(items, map[string]interface{}{
			"type":    "command",
			"command": h.Command,
		})
	}

	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return fmt.Errorf("claude hooks: marshal: %w", err)
	}
	return fsutil.AtomicWrite(path, data)
}

func readSettings(ctx provision.Context) (map[string]interface{}, error) {
	return readSettingsFile(settingsPath(ctx))
}

// readSettingsFile reads and parses the JSON object at path. A missing
// file returns an empty map rather than an error so callers can treat
// "no settings file yet" the same as "empty settings".
func readSettingsFile(path string) (map[string]interface{}, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]interface{}{}, nil
		}
		return nil, fmt.Errorf("claude settings: read %s: %w", path, err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("claude settings: parse %s: %w", path, err)
	}
	if m == nil {
		m = map[string]interface{}{}
	}
	return m, nil
}

func strVal(m map[string]interface{}, key string) string {
	v, _ := m[key].(string)
	return v
}

// ReadStatusLine returns the current statusLine.command from settings.json,
// or "" if not set or file does not exist.
func ReadStatusLine(ctx provision.Context) (string, error) {
	raw, err := readSettings(ctx)
	if err != nil {
		return "", err
	}
	sl, _ := raw["statusLine"].(map[string]interface{})
	return strVal(sl, "command"), nil
}

// WriteStatusLine sets statusLine.command in settings.json, preserving all
// other keys. Uses AtomicWrite for crash safety.
func WriteStatusLine(ctx provision.Context, command string) error {
	path := settingsPath(ctx)
	raw, err := readSettings(ctx)
	if err != nil {
		return err
	}
	raw["statusLine"] = map[string]interface{}{
		"type":    "command",
		"command": command,
	}
	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return fmt.Errorf("claude statusline: marshal: %w", err)
	}
	return fsutil.AtomicWrite(path, data)
}

// AgentDir returns the resolved Claude configuration directory for ctx.
func AgentDir(ctx provision.Context) string {
	return provision.EnvOrHomePath(ctx, "CLAUDE_CONFIG_DIR", ".claude")
}

// StatusLineBackupPath returns the per-agentDir path where a pre-existing
// non-aide statusLine.command is backed up before wrapping.
func StatusLineBackupPath(ctx provision.Context) string {
	return filepath.Join(AgentDir(ctx), ".aide-statusline-prev")
}

// AgentWrapperScriptPath returns the per-agentDir path to the aide-managed
// statusline wrapper script.
func AgentWrapperScriptPath(ctx provision.Context) string {
	return filepath.Join(AgentDir(ctx), "aide-statusline-wrapper.sh")
}

// RemoveStatusLine deletes the statusLine key from settings.json, or restores
// any prior third-party command recorded in StatusLineBackupPath(ctx) when the
// current statusLine.command is aide-managed. Leaves user-owned or cleared
// statusLine entries untouched and cleans up stale backup/wrapper artifacts.
// Returns the previous aide-managed command (empty string if not set or user-owned).
func RemoveStatusLine(ctx provision.Context) (string, error) {
	existing, err := ReadStatusLine(ctx)
	if err != nil {
		return "", err
	}
	existing = strings.TrimSpace(existing)
	backupPath := StatusLineBackupPath(ctx)
	if existing == "" || !isAideStatuslineCommand(existing) {
		_ = os.Remove(backupPath)
		_ = os.Remove(AgentWrapperScriptPath(ctx))
		return "", nil
	}

	rawBackup, err := os.ReadFile(backupPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("claude statusline: read backup %s: %w", backupPath, err)
	}
	if err == nil {
		if restored := strings.TrimSpace(string(rawBackup)); restored != "" {
			if err := WriteStatusLine(ctx, restored); err != nil {
				return "", err
			}
			_ = os.Remove(backupPath)
			_ = os.Remove(AgentWrapperScriptPath(ctx))
			return existing, nil
		}
	}

	path := settingsPath(ctx)
	raw, err := readSettings(ctx)
	if err != nil {
		return "", err
	}
	rawSL, hasStatusLine := raw["statusLine"]
	if !hasStatusLine {
		_ = os.Remove(backupPath)
		_ = os.Remove(AgentWrapperScriptPath(ctx))
		return "", nil
	}
	sl, _ := rawSL.(map[string]interface{})
	prev := strVal(sl, "command")
	delete(raw, "statusLine")
	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return "", fmt.Errorf("claude statusline: marshal: %w", err)
	}
	if err := fsutil.AtomicWrite(path, data); err != nil {
		return "", err
	}
	_ = os.Remove(backupPath)
	_ = os.Remove(AgentWrapperScriptPath(ctx))
	return prev, nil
}

// WrapperScriptPath returns the path to the aide-generated statusline wrapper.
func WrapperScriptPath(homeDir string) string {
	return filepath.Join(homeDir, ".config", "aide", "statusline-wrapper.sh")
}

// WriteAgentWrapper generates a per-agentDir wrapper script piping stdin to
// both existingCmd and aideCmd.
func WriteAgentWrapper(ctx provision.Context, existingCmd, aideCmd string) (string, error) {
	if aideCmd == "" {
		aideCmd = "aide statusline claude"
	}
	return writeWrapperFile(AgentWrapperScriptPath(ctx), existingCmd, aideCmd)
}

func writeWrapperFile(path, existingCmd, aideCmd string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", fmt.Errorf("claude statusline: mkdir: %w", err)
	}
	content := "#!/bin/bash\n" +
		"# Managed by aide statusline. Do not edit manually.\n" +
		"input=$(cat)\n" +
		"echo \"$input\" | " + existingCmd + "\n" +
		"echo \"$input\" | " + aideCmd + "\n"
	if err := fsutil.AtomicWriteExecutable(path, []byte(content)); err != nil {
		return "", fmt.Errorf("claude statusline: write wrapper: %w", err)
	}
	return path, nil
}

func isAideStatuslineCommand(cmd string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return false
	}
	if trimmed == "aide statusline" || strings.HasPrefix(trimmed, "aide statusline ") {
		return true
	}
	base := filepath.Base(trimmed)
	return base == "statusline-wrapper.sh" || base == "aide-statusline-wrapper.sh"
}

// EnsureStatusLine configures statusLine.command for ctx. If a non-aide
// statusLine.command is already configured, it backs up the prior command to
// StatusLineBackupPath(ctx) and installs a per-agentDir wrapper script.
func EnsureStatusLine(ctx provision.Context, homeDir, targetCmd string) error {
	if targetCmd == "" {
		targetCmd = "aide statusline claude"
	}
	existing, err := ReadStatusLine(ctx)
	if err != nil {
		return err
	}
	existing = strings.TrimSpace(existing)
	switch {
	case existing == "":
		return WriteStatusLine(ctx, targetCmd)
	case existing == targetCmd:
		return nil
	case isAideStatuslineCommand(existing):
		if existing == AgentWrapperScriptPath(ctx) || (homeDir != "" && existing == WrapperScriptPath(homeDir)) {
			return nil
		}
		return WriteStatusLine(ctx, targetCmd)
	default:
		dir := AgentDir(ctx)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("claude statusline: mkdir %s: %w", dir, err)
		}
		if err := fsutil.AtomicWrite(StatusLineBackupPath(ctx), []byte(existing+"\n")); err != nil {
			return fmt.Errorf("claude statusline: write backup: %w", err)
		}
		wrapperPath, err := WriteAgentWrapper(ctx, existing, targetCmd)
		if err != nil {
			return err
		}
		return WriteStatusLine(ctx, wrapperPath)
	}
}

// DisableStatusLine removes aide's statusline for ctx, restoring any backed-up
// prior command from StatusLineBackupPath(ctx). Leaves third-party commands
// untouched when aide did not install them. Returns the restored command if any.
func DisableStatusLine(ctx provision.Context, homeDir string) (string, error) {
	existing, err := ReadStatusLine(ctx)
	if err != nil {
		return "", err
	}
	existing = strings.TrimSpace(existing)
	backupPath := StatusLineBackupPath(ctx)
	if existing == "" || !isAideStatuslineCommand(existing) {
		_ = os.Remove(backupPath)
		_ = os.Remove(AgentWrapperScriptPath(ctx))
		return "", nil
	}

	rawBackup, err := os.ReadFile(backupPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("claude statusline: read backup %s: %w", backupPath, err)
	}
	if err == nil {
		if restored := strings.TrimSpace(string(rawBackup)); restored != "" {
			if err := WriteStatusLine(ctx, restored); err != nil {
				return "", err
			}
			_ = os.Remove(backupPath)
			_ = os.Remove(AgentWrapperScriptPath(ctx))
			return restored, nil
		}
	}

	if _, err := RemoveStatusLine(ctx); err != nil {
		return "", err
	}
	_ = os.Remove(backupPath)
	_ = os.Remove(AgentWrapperScriptPath(ctx))
	if existing == AgentWrapperScriptPath(ctx) {
		_ = os.Remove(existing)
	}
	if homeDir != "" && existing == WrapperScriptPath(homeDir) {
		_ = os.Remove(existing)
	}
	return "", nil
}

// ReconcileClaudeStatusline applies the global cfg.Statusline.Enabled setting
// across all configured Claude profiles (ignoring project overrides). When
// Enabled is true, aide's statusline is installed or wrapped per agentDir;
// when Enabled is false, aide's statusline is removed and any backed-up command
// is restored.
func ReconcileClaudeStatusline(cfg *config.Config, homeDir string) error {
	if cfg == nil || cfg.Statusline == nil || cfg.Statusline.Enabled == nil {
		return nil
	}
	if homeDir == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("claude statusline reconcile: home dir: %w", err)
		}
	}
	enable := *cfg.Statusline.Enabled
	seenDirs := make(map[string]bool)
	var errs []error

	for _, profileName := range slices.Sorted(maps.Keys(cfg.Contexts)) {
		ctxCfg := cfg.Contexts[profileName]
		if cfg.HarnessOf(ctxCfg.Agent) != "claude" {
			continue
		}
		var envMap map[string]string
		if len(ctxCfg.Env) > 0 {
			envMap = make(map[string]string, len(ctxCfg.Env))
			for k, v := range ctxCfg.Env {
				if strings.Contains(v, "{{") {
					continue
				}
				envMap[k] = homepath.Expand(v, homeDir)
			}
		}
		pCtx, err := provision.ResolveContext(profileName, "claude", ctxCfg, homeDir, "", envMap)
		if err != nil {
			errs = append(errs, fmt.Errorf("profile %s: %w", profileName, err))
			continue
		}
		if dir := ctxCfg.LaunchConfigDir("claude", homeDir, nil); dir != "" && (pCtx.Env == nil || pCtx.Env["CLAUDE_CONFIG_DIR"] == "") {
			cloned := maps.Clone(pCtx.Env)
			if cloned == nil {
				cloned = map[string]string{}
			}
			cloned["CLAUDE_CONFIG_DIR"] = dir
			pCtx.Env = cloned
		}
		dirKey := filepath.Clean(AgentDir(pCtx))
		if seenDirs[dirKey] {
			continue
		}
		seenDirs[dirKey] = true

		if enable {
			if err := EnsureStatusLine(pCtx, homeDir, "aide statusline claude"); err != nil {
				errs = append(errs, fmt.Errorf("profile %s: %w", profileName, err))
			}
		} else {
			if _, err := DisableStatusLine(pCtx, homeDir); err != nil {
				errs = append(errs, fmt.Errorf("profile %s: %w", profileName, err))
			}
		}
	}
	return errors.Join(errs...)
}

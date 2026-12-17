// Hooks-related commands: `aide hook list`, `aide hook add`, `aide hook remove`.
// Hooks are declared at the top level in config.yaml and are applied to all contexts
// (unlike plugins/MCP servers which are per-context).
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/session"
	"github.com/spf13/cobra"
)

func hookCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "hook",
		Short: "Manage declared agent hooks",
	}
	cmd.AddCommand(hookListCmd())
	cmd.AddCommand(hookAddCmd())
	cmd.AddCommand(hookRemoveCmd())
	cmd.AddCommand(hookSessionTrackCmd())
	return cmd
}

func hookListCmd() *cobra.Command {
	var contextName string
	cmd := &cobra.Command{
		Use:          "list",
		Short:        "Show declared and managed hooks",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runHookList(cmd, contextName)
		},
	}
	cmd.Flags().StringVar(&contextName, "context", "", "Profile name (default: matched by CWD)")
	addProfileFlag(cmd, &contextName)
	return cmd
}

func hookAddCmd() *cobra.Command {
	var contextName string
	var event string
	var matcher string
	var command string

	cmd := &cobra.Command{
		Use:          "add",
		Short:        "Add a hook declaration to config.yaml",
		SilenceUsage: true,
		Long: `aide hook add adds a hook declaration to config.yaml.

When all flags are provided, the hook is added directly.
When flags are omitted, an interactive prompt guides you through the inputs.

Valid events: pre_tool, post_tool, session_start, session_end, notification, stop
Valid matchers: shell (or omit for all tools)
Command template variables: {agent} (agent name), {agent_dir} (agent config directory)`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runHookAdd(cmd.OutOrStdout(), cmd.InOrStdin(), event, matcher, command, contextName)
		},
	}
	cmd.Flags().StringVar(&event, "event", "", "Hook event (pre_tool, post_tool, session_start, session_end, notification, stop)")
	cmd.Flags().StringVar(&matcher, "matcher", "", "Hook matcher (shell, or empty for all tools)")
	cmd.Flags().StringVar(&command, "command", "", "Command to execute")
	cmd.Flags().StringVar(&contextName, "context", "", "Profile name (top-level by default; per-profile support in a future release)")
	addProfileFlag(cmd, &contextName)
	return cmd
}

func hookRemoveCmd() *cobra.Command {
	var contextName string
	var event string
	var matcher string
	var command string

	cmd := &cobra.Command{
		Use:          "remove",
		Short:        "Remove a hook declaration from config.yaml",
		SilenceUsage: true,
		Long: `aide hook remove removes a hook entry matching the given event, matcher, and command.

The matcher is optional; if omitted, the first entry matching event and command is removed.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runHookRemove(cmd.OutOrStdout(), event, matcher, command, contextName)
		},
	}
	cmd.Flags().StringVar(&event, "event", "", "Hook event")
	cmd.Flags().StringVar(&matcher, "matcher", "", "Tool matcher (optional)")
	cmd.Flags().StringVar(&command, "command", "", "Command string (must match exactly)")
	cmd.Flags().StringVar(&contextName, "context", "", "Profile name (top-level by default; per-profile support in a future release)")
	addProfileFlag(cmd, &contextName)
	_ = cmd.MarkFlagRequired("event")
	_ = cmd.MarkFlagRequired("command")
	return cmd
}

type hookEntry struct {
	Event   string `json:"event"`
	Matcher string `json:"matcher,omitempty"`
	Command string `json:"command"`
	Managed bool   `json:"managed"`
}

type hookListResult struct {
	Context string      `json:"context"`
	Agent   string      `json:"agent"`
	Hooks   []hookEntry `json:"hooks"`
}

// buildHookEntries merges desired and managed hooks into one ordered
// list: every desired hook first (in declared order), then any managed
// hook not present in desired (drift — declared removed but still
// installed).
func buildHookEntries(desired []provision.Hook, managed []provision.ManagedHook) []hookEntry {
	managedSet := buildManagedHookSet(managed)
	entries := make([]hookEntry, 0, len(desired)+len(managed))
	for _, h := range desired {
		key := provision.HookKey(h.Event, h.Matcher, h.Command)
		entries = append(entries, hookEntry{Event: h.Event, Matcher: h.Matcher, Command: h.Command, Managed: managedSet[key]})
	}
	for _, m := range managed {
		key := provision.HookKey(m.Event, m.Matcher, m.Command)
		found := false
		for _, d := range desired {
			if provision.HookKey(d.Event, d.Matcher, d.Command) == key {
				found = true
				break
			}
		}
		if !found {
			entries = append(entries, hookEntry{Event: m.Event, Matcher: m.Matcher, Command: m.Command, Managed: true})
		}
	}
	return entries
}

func runHookList(cmd *cobra.Command, contextName string) error {
	env, err := loadProvisionEnv(contextName, cmd.ErrOrStderr())
	if err != nil {
		return err
	}
	desired, err := provision.ResolveDesired(env.cfg, env.contextName, "", "")
	if err != nil {
		return err
	}

	managedHooks := []provision.ManagedHook{}
	if cs, ok := env.state.Contexts[env.contextName]; ok && cs != nil {
		managedHooks = cs.Hooks
	}

	result := hookListResult{
		Context: env.contextName,
		Agent:   env.ctx.Agent,
		Hooks:   buildHookEntries(desired.Hooks, managedHooks),
	}

	out := cmd.OutOrStdout()
	format, ferr := output.FromCmd(cmd)
	if ferr != nil {
		return ferr
	}
	return output.Emit(out, format, result, func(w io.Writer) error {
		fmt.Fprintf(w, "Profile: %s (agent: %s)\n\n", result.Context, result.Agent)
		renderHookTable(w, result.Hooks)
		return nil
	})
}

func renderHookTable(out io.Writer, entries []hookEntry) {
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  EVENT\tMATCHER\tCOMMAND\tMANAGED")

	if len(entries) == 0 {
		fmt.Fprintln(tw, "  (no hooks declared)")
		_ = tw.Flush()
		return
	}

	for _, e := range entries {
		matcher := e.Matcher
		if matcher == "" {
			matcher = "—"
		}
		mgd := "—"
		if e.Managed {
			mgd = "✓"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", e.Event, matcher, e.Command, mgd)
	}
	_ = tw.Flush()
}

func buildManagedHookSet(managed []provision.ManagedHook) map[string]bool {
	out := make(map[string]bool)
	for _, m := range managed {
		key := provision.HookKey(m.Event, m.Matcher, m.Command)
		out[key] = true
	}
	return out
}

func runHookAdd(out io.Writer, in io.Reader, event, matcher, command, _ string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("getting working directory: %w", err)
	}
	cfg, err := config.Load(config.Dir(), cwd)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	// If flags are not fully provided, prompt interactively
	if event == "" || command == "" {
		reader := bufio.NewReader(in)
		if event == "" {
			event, err = promptHookEvent(out, reader)
			if err != nil {
				return err
			}
		}
		if matcher == "" {
			matcher, err = promptHookMatcher(out, reader)
			if err != nil {
				return err
			}
		}
		if command == "" {
			command, err = promptHookCommand(out, reader)
			if err != nil {
				return err
			}
		}
		// Prompt for context (all contexts only for now)
		fmt.Fprintln(out, "Apply to? [all contexts]")
		fmt.Fprint(out, "> ")
		// Read and accept the input (we always write to top-level)
		_, _ = reader.ReadString('\n')
	}

	// Normalize matcher: empty string is valid, means "all tools"
	if matcher != "shell" && matcher != "" {
		return fmt.Errorf("invalid matcher: %q (expected 'shell' or empty for all tools)", matcher)
	}

	// Validate event
	if !isValidEvent(event) {
		return fmt.Errorf("invalid event: %q (expected one of: pre_tool, post_tool, session_start, session_end, notification, stop)", event)
	}

	// Validate command safety before persisting to config.
	// Use the template-aware variant so {agent} is allowed.
	if err := provision.ValidateHookCommandTemplate(command); err != nil {
		return fmt.Errorf("invalid command: %w", err)
	}

	// Reject duplicate (event, matcher, command) triples.
	for _, existing := range cfg.Hooks[event] {
		if existing.Matcher == matcher && existing.Command == command {
			return fmt.Errorf("hook already declared: event=%s matcher=%q command=%q", event, matcher, command)
		}
	}

	// Add to config
	if cfg.Hooks == nil {
		cfg.Hooks = config.HooksMap{}
	}
	entry := config.HookEntry{
		Matcher: matcher,
		Command: command,
	}
	cfg.Hooks[event] = append(cfg.Hooks[event], entry)

	// Write config
	if err := config.WriteConfigTo(cfg, config.FilePath()); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}

	fmt.Fprintln(out, "Added hook. Run 'aide sync' to apply.")
	return nil
}

func runHookRemove(out io.Writer, event, matcher, command, contextName string) error {
	env, err := loadProvisionEnv(contextName, out)
	if err != nil {
		return err
	}
	cfg := env.cfg
	agentName := env.ctx.Agent

	if cfg.Hooks == nil || len(cfg.Hooks[event]) == 0 {
		fmt.Fprintf(out, "no hook found matching event=%s command=%s\n", event, command)
		return nil
	}

	entries := cfg.Hooks[event]
	found := false
	newEntries := []config.HookEntry{}
	for _, e := range entries {
		matcherMatches := matcher == "" || e.Matcher == matcher
		// Accept both the raw template form and the agent-resolved form.
		resolved := strings.NewReplacer("{agent}", agentName).Replace(e.Command)
		commandMatches := e.Command == command || resolved == command
		if commandMatches && matcherMatches && !found {
			found = true
			continue
		}
		newEntries = append(newEntries, e)
	}

	if !found {
		fmt.Fprintf(out, "no hook found matching event=%s matcher=%q command=%s\n", event, matcher, command)
		return nil
	}

	if len(newEntries) == 0 {
		delete(cfg.Hooks, event)
	} else {
		cfg.Hooks[event] = newEntries
	}

	if err := config.WriteConfigTo(cfg, config.FilePath()); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}

	fmt.Fprintln(out, "Removed hook. Run 'aide sync' to apply.")
	return nil
}

func promptHookEvent(out io.Writer, reader *bufio.Reader) (string, error) {
	fmt.Fprintln(out, "Event? [pre_tool, post_tool, session_start, session_end, notification, stop]")
	fmt.Fprint(out, "> ")
	input, err := reader.ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("reading event: %w", err)
	}
	event := strings.TrimSpace(input)
	if !isValidEvent(event) {
		return "", fmt.Errorf("invalid event: %q", event)
	}
	return event, nil
}

func promptHookMatcher(out io.Writer, reader *bufio.Reader) (string, error) {
	fmt.Fprintln(out, "Matcher? [shell, or press enter for all tools]")
	fmt.Fprint(out, "> ")
	input, err := reader.ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("reading matcher: %w", err)
	}
	matcher := strings.TrimSpace(input)
	if matcher != "" && matcher != "shell" {
		return "", fmt.Errorf("invalid matcher: %q (expected 'shell' or empty)", matcher)
	}
	return matcher, nil
}

func promptHookCommand(out io.Writer, reader *bufio.Reader) (string, error) {
	fmt.Fprintln(out, "Command?")
	fmt.Fprintln(out, "  Template variables (substituted automatically at sync time):")
	fmt.Fprintln(out, "    {agent}      replaced with the agent name for each context")
	fmt.Fprintln(out, "    {agent_dir}  replaced with the agent's config directory for each context")
	fmt.Fprint(out, "> ")
	input, err := reader.ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("reading command: %w", err)
	}
	command := strings.TrimSpace(input)
	if command == "" {
		return "", fmt.Errorf("command cannot be empty")
	}
	return command, nil
}

func isValidEvent(event string) bool {
	return slices.Contains([]string{"pre_tool", "post_tool", "session_start", "session_end", "notification", "stop"}, event)
}

func hookSessionTrackCmd() *cobra.Command {
	return &cobra.Command{
		Use:           "session-track",
		Short:         "Record the active harness session ID from a hook event",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runHookSessionTrack(cmd.InOrStdin())
		},
	}
}

// runHookSessionTrack parses bounded stdin JSON for session_id and updates
// $AIDE_RUNTIME_DIR/session_id (and best-effort the session state file when
// outside a sandbox). Always returns nil so hooks never block SessionStart.
func runHookSessionTrack(in io.Reader) error {
	if in == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(in, 1<<20))
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var payload struct {
		SessionID      string `json:"session_id"`
		ConversationID string `json:"conversationId"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return nil
	}
	sessionID := strings.TrimSpace(payload.SessionID)
	if sessionID == "" {
		sessionID = strings.TrimSpace(payload.ConversationID)
	}
	if !isValidHookSessionID(sessionID) {
		return nil
	}

	if rtDir := os.Getenv("AIDE_RUNTIME_DIR"); rtDir != "" {
		if info, statErr := os.Stat(rtDir); statErr == nil && info.IsDir() {
			_ = fsutil.AtomicWrite(filepath.Join(rtDir, "session_id"), []byte(sessionID+"\n"))
		}
	}

	if aideSID := strings.TrimSpace(os.Getenv("AIDE_SESSION_ID")); aideSID != "" && session.ValidateSessionID(aideSID) == nil {
		if store, serr := session.DefaultStore(); serr == nil {
			if st, lerr := store.Load(aideSID); lerr == nil {
				st.HarnessSessionID = sessionID
				st.UpdatedAt = time.Now().UTC()
				_ = store.Save(st)
			}
		}
	}
	return nil
}

func isValidHookSessionID(id string) bool {
	if id == "" || len(id) > 256 || strings.HasPrefix(id, "-") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c < 0x20 || c == 0x7f || c == '/' || c == '\\' {
			return false
		}
	}
	return true
}

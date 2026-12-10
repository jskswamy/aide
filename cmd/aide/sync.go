// `aide sync` — plan-then-apply reconciliation of declared plugins and
// MCP servers against the agent's installed state. See
// docs/specs/2026-05-15-declarative-agent-provisioning-design.md.
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"filippo.io/age/plugin"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/provision"
	claudeprov "github.com/jskswamy/aide/internal/provision/agents/claude"
	"github.com/spf13/cobra"
)

func syncCmd() *cobra.Command {
	var contextName string
	var planOnly bool
	var yes bool
	var forceSecrets bool
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Reconcile declared plugins and MCP servers for a context",
		Long: `aide sync inspects the agent's installed state, computes the diff
against the context's declared plugins and MCP servers, and applies
the changes through the agent's CLI / config file.

Flags:
  --plan            Print the plan and exit without making changes.
  --yes             Non-interactive mode: apply with the default
                     actions and skip the confirmation prompt.
                     Unmanaged items are left in place. Fails fast if
                     the agent's plugin install path requires a TTY.
  --force-secrets   Force re-resolving secret-templated MCP env values
                     even if neither config.yaml nor the encrypted
                     secrets file changed. Sync normally skips
                     decryption in that case, trusting the agent's
                     already-installed values; use this to repair a
                     manually-edited/corrupted installed value.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSync(cmd, cmd.OutOrStdout(), cmd.InOrStdin(), contextName, planOnly, yes, forceSecrets)
		},
	}
	cmd.Flags().StringVar(&contextName, "context", "", "Profile name (default: matched by CWD)")
	addProfileFlag(cmd, &contextName)
	cmd.Flags().BoolVar(&planOnly, "plan", false, "Show the plan and exit without applying")
	cmd.Flags().BoolVar(&yes, "yes", false, "Apply without prompting")
	cmd.Flags().BoolVar(&forceSecrets, "force-secrets", false, "Force re-resolving secret-templated MCP env values, bypassing the skip-if-unchanged gate")
	return cmd
}

func runSync(cmd *cobra.Command, out io.Writer, in io.Reader, contextName string, planOnly, yes, forceSecrets bool) error {
	env, err := loadProvisionEnv(contextName, out)
	if err != nil {
		return err
	}
	agentDir := provision.ResolveAgentDir(env.prov, env.provCtx)
	desired, err := provision.ResolveDesired(env.cfg, env.contextName, agentDir, env.provCtx.HomeDir)
	if err != nil {
		return err
	}

	var managedCtxState provision.ContextState
	if cs, ok := env.state.Contexts[env.contextName]; ok && cs != nil {
		managedCtxState = *cs
	}

	// Installed state is fetched before secret resolution so the gate in
	// resolveMCPSecretsForSync can substitute already-installed values
	// for secret-templated env keys instead of decrypting, when nothing
	// that could affect them has changed. See resolveMCPSecretsForSync.
	installed, err := provision.ReadInstalled(env.prov, env.provCtx, desired, managedCtxState, true)
	if err != nil {
		return err
	}

	// Template-resolve MCP env values against context secrets so the
	// plan diff compares already-resolved values against the agent's
	// installed state. Without this, a desired `{{ .secrets.X }}` would
	// never equal the agent's "real-value" installed state and aide
	// sync would propose an unnecessary update every run. Plan output
	// itself only prints op kind + name (not env values), so resolving
	// here does not leak secrets to stdout / journal files.
	if err := resolveMCPSecretsForSync(cmd, env, &desired, installed, managedCtxState, forceSecrets); err != nil {
		return err
	}

	// Warn and filter Desired fields for capabilities the agent doesn't support.
	// Sync continues for supported capabilities.
	warnAndFilterDesired(out, env.prov, &desired)

	// ComputePlan trusts a managed MCP server the agent doesn't report,
	// since a project-scope entry may shadow it. That trust only holds
	// for the config dir it was provisioned into: after the dir changes
	// (a profile switch, or the Linux sandbox's CLAUDE_CONFIG_DIR
	// redirect) the new dir has never been provisioned, so plan as if
	// nothing were managed there.
	plan := provision.ComputeSyncPlan(env.provCtx, agentDir, desired, installed, managedCtxState)
	renderPlan(out, plan)

	if planOnly {
		return nil
	}

	if plan.HasMutations() {
		// TTY short-circuit: avoid hanging on stdin for drivers whose
		// plugin install path requires a real terminal.
		if env.prov.RequiresTTY() && yes && hasPluginMutations(plan) {
			return fmt.Errorf("agent %q plugin install requires TTY; cannot run with --yes", env.prov.Name())
		}

		if !yes {
			// Unmanaged items used to hard-bail here ("run aide adopt
			// first"), which forced an unrelated workflow whenever a
			// context had plugins/MCPs aide didn't know about. The
			// OpIgnore path is genuinely a no-op (engine.go skips it),
			// so the gate added friction without preventing harm. Now
			// we just inform and let the prompt cover consent; users
			// who want the items managed can still run `aide adopt`
			// separately.
			if n := unmanagedCount(plan); n > 0 {
				fmt.Fprintf(out, "\nNote: %d unmanaged item(s) will be left alone. Run `aide adopt` to bring them under aide.\n", n)
			}
			fmt.Fprint(out, "\nApply this plan? [y/N]: ")
			reader := bufio.NewReader(in)
			ans, _ := reader.ReadString('\n')
			ans = strings.TrimSpace(strings.ToLower(ans))
			if ans != "y" && ans != "yes" {
				fmt.Fprintln(out, "Aborted.")
				return nil
			}
		}

		if _, err := provision.Apply(env.prov, plan, provision.ApplyOptions{}); err != nil {
			return err
		}
	}

	// Persist state on success — including the no-mutations case so
	// declared-and-already-installed items get claimed as managed on
	// first sync.
	if err := updateStateAfterSync(env, desired, plan); err != nil {
		return fmt.Errorf("saving state: %w", err)
	}

	if env.cfg != nil && env.cfg.Statusline != nil && env.cfg.Statusline.Enabled != nil {
		if err := claudeprov.ReconcileClaudeStatusline(env.cfg, env.provCtx.HomeDir); err != nil {
			return fmt.Errorf("reconciling statusline: %w", err)
		}
	}

	if plan.HasMutations() {
		installs, updates, uninstalls := countOps(plan)
		fmt.Fprintf(out, "\nSync complete: %d installed, %d updated, %d uninstalled.\n", installs, updates, uninstalls)
	} else {
		fmt.Fprintln(out, "\nNothing to apply. Declared items are already installed; state updated.")
	}
	return nil
}

func renderPlan(out io.Writer, plan provision.Plan) {
	if len(plan.Ops) == 0 {
		fmt.Fprintf(out, "Plan for profile %s: no changes\n", plan.Context.Name)
		return
	}
	fmt.Fprintf(out, "Plan for profile %s (agent: %s):\n\n", plan.Context.Name, plan.Context.Agent)
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, op := range plan.Ops {
		sym := opSymbol(op.OpKind)
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", sym, op.Kind.String(), op.Name)
	}
	_ = tw.Flush()
}

func opSymbol(k provision.OpKind) string {
	switch k {
	case provision.OpInstall:
		return "+ install"
	case provision.OpUpdate:
		return "~ update"
	case provision.OpUninstall:
		return "- uninstall"
	case provision.OpAdopt:
		return "↑ adopt"
	case provision.OpIgnore:
		return "  unmanaged"
	}
	return "?"
}

func hasPluginMutations(plan provision.Plan) bool {
	for _, op := range plan.Ops {
		if op.Kind == provision.KindPlugin && op.OpKind != provision.OpIgnore {
			return true
		}
	}
	return false
}

// unmanagedCount counts OpIgnore ops — items installed in the agent
// that aide neither declares nor manages. The engine treats them as
// no-ops; the sync prompt surfaces the count so users know aide saw
// them and chose to leave them alone.
func unmanagedCount(plan provision.Plan) int {
	n := 0
	for _, op := range plan.Ops {
		if op.OpKind == provision.OpIgnore {
			n++
		}
	}
	return n
}

func countOps(plan provision.Plan) (installs, updates, uninstalls int) {
	for _, op := range plan.Ops {
		switch op.OpKind {
		case provision.OpInstall:
			installs++
		case provision.OpUpdate:
			updates++
		case provision.OpUninstall:
			uninstalls++
		case provision.OpAdopt, provision.OpIgnore:
			// counted elsewhere; not a sync-plan op
		}
	}
	return
}

// updateStateAfterSync writes the post-sync state: the desired set
// becomes the managed set, the config-hash is refreshed, and SyncedAt
// is bumped.
func updateStateAfterSync(env *provisionEnv, desired provision.Desired, plan provision.Plan) error {
	return provision.UpdateStateAfterSync(
		env.statePath,
		config.FilePath(),
		env.contextName,
		provision.ResolveAgentDir(env.prov, env.provCtx),
		env.ctx,
		env.state,
		desired,
		plan,
	)
}

func resolveMCPSecretsForSync(cmd *cobra.Command, env *provisionEnv, desired *provision.Desired, installed provision.Installed, cs provision.ContextState, force bool) error {
	cwd, _ := os.Getwd()
	return runSecretActionWithCmd(cmd, "Unlocking Secrets", func(ui *plugin.ClientUI) error {
		return provision.ResolveMCPSecretsForSyncWithUI(config.FilePath(), cwd, env.contextName, env.ctx, desired, installed, cs, force, ui)
	})
}

// warnAndFilterDesired emits a warning and zeros out Desired fields
// for capabilities the agent does not support. Sync continues for all
// capabilities the agent does support.
func warnAndFilterDesired(out io.Writer, prov provision.Provisioner, d *provision.Desired) {
	if !prov.SupportsPlugins() && len(d.Plugins) > 0 {
		fmt.Fprintf(out, "warning: agent %q does not support plugins (%d declared) — skipping\n",
			prov.Name(), len(d.Plugins))
		d.Plugins = nil
		d.Marketplaces = nil
	}
	if !prov.SupportsMCP() && len(d.MCPServers) > 0 {
		fmt.Fprintf(out, "warning: agent %q does not support MCP servers (%d declared) — skipping\n",
			prov.Name(), len(d.MCPServers))
		d.MCPServers = nil
	}
	if !prov.SupportsHooks() && len(d.Hooks) > 0 {
		fmt.Fprintf(out, "warning: agent %q does not support hooks (%d declared) — skipping\n",
			prov.Name(), len(d.Hooks))
		d.Hooks = nil
	}
}

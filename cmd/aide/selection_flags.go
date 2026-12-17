package main

import (
	"maps"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/launcher"
)

const (
	profileFlagUsage = "Use this profile instead of the one matched for this directory"
	gatewayFlagUsage = "Use this gateway (or none for the harness's own login) for this run; replaces the saved and default choice"
)

// selectionFlags are the one-time launch selections: --profile,
// --agent and --gateway. They never change saved preferences.
type selectionFlags struct {
	profile string
	agent   string
	gateway string
	// credentialsSet reports --gateway was given; filled by inputs.
	credentialsSet bool
}

// register adds the flags with shell completions. agentUsage
// describes --agent for cmd.
func (f *selectionFlags) register(cmd *cobra.Command, agentUsage string) {
	cmd.Flags().StringVar(&f.profile, "profile", "", profileFlagUsage)
	cmd.Flags().StringVar(&f.agent, "agent", "", agentUsage)
	cmd.Flags().StringVar(&f.gateway, "gateway", "", gatewayFlagUsage)
	registerSelectionCompletions(cmd)
}

// inputs validates the flags and returns them as launcher inputs.
func (f *selectionFlags) inputs(cmd *cobra.Command) (launcher.SelectionInputs, error) {
	f.credentialsSet = cmd.Flags().Changed("gateway")
	return launcher.SelectionInputs{
		Agent:          f.agent,
		Credentials:    nonEmpty([]string{f.gateway}),
		CredentialsSet: f.credentialsSet,
	}, nil
}

// nonEmpty drops empty names, so --gateway= is an explicitly empty
// selection.
func nonEmpty(names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(s string) bool { return s == "" })
}

// registerSelectionCompletions completes profile, harness and
// gateway/credential names for whichever of those flags cmd has.
func registerSelectionCompletions(cmd *cobra.Command) {
	complete := func(names func(*cobra.Command) []string) cobra.CompletionFunc {
		return func(c *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
			return names(c), cobra.ShellCompDirectiveNoFileComp
		}
	}
	for flag, names := range map[string]func(*cobra.Command) []string{
		"profile":     func(*cobra.Command) []string { return profileNamesForCompletion() },
		"agent":       func(*cobra.Command) []string { return harnessNamesForCompletion() },
		"agents":      func(*cobra.Command) []string { return harnessNamesForCompletion() },
		"default-for": func(*cobra.Command) []string { return harnessNamesForCompletion() },
		"gateway":     credentialNamesForCompletion,
	} {
		if cmd.Flags().Lookup(flag) != nil {
			_ = cmd.RegisterFlagCompletionFunc(flag, complete(names))
		}
	}
}

// completionConfig loads the config for completions, or nil.
func completionConfig() (*config.Config, string) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, ""
	}
	cfg, err := config.Load(config.Dir(), cwd)
	if err != nil {
		return nil, ""
	}
	return cfg, cwd
}

func profileNamesForCompletion() []string {
	cfg, _ := completionConfig()
	if cfg == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(cfg.Contexts))
}

func harnessNamesForCompletion() []string {
	names := slices.Clone(launcher.KnownAgents)
	if cfg, _ := completionConfig(); cfg != nil {
		for name := range cfg.Agents {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return names
}

// credentialNamesForCompletion lists the gateways and credential bindings
// of the profile --profile names, else the one matched for this directory.
func credentialNamesForCompletion(cmd *cobra.Command) []string {
	cfg, cwd := completionConfig()
	if cfg == nil {
		return nil
	}
	profile, _ := cmd.Flags().GetString("profile")
	rc, err := aidectx.ResolveSelected(cfg, cwd, aidectx.GitRemotes(cwd), profile)
	if err != nil {
		return nil
	}
	names := slices.Collect(maps.Keys(rc.Context.Credentials))
	names = append(names, slices.Collect(maps.Keys(rc.Context.Gateways))...)
	slices.Sort(names)
	return slices.Compact(names)
}

// previewSelection resolves what a launch from cwd would select with
// f (launcher.ResolveSelection; it mutates cfg). Its Notices hold
// everything a launch would print before starting, including the
// gate's warnings and why the launch would be refused. Credentials are
// left to launcher.PlanProfileCredentials.
func previewSelection(cmd *cobra.Command, cfg *config.Config, cwd, homeDir string, f *selectionFlags) (launcher.Resolution, error) {
	in, err := f.inputs(cmd)
	if err != nil {
		return launcher.Resolution{}, err
	}
	res, err := (&launcher.Launcher{Profile: f.profile}).ResolveSelection(cfg, cwd, homeDir, in)
	res.Notices = append(slices.Clone(res.Gate.Warnings), res.Notices...)
	if res.Refused != nil {
		res.Notices = append(res.Notices, "launch would fail: "+res.Refused.Error())
	}
	return res, err
}

// registerProfileFlag adds --profile with shell completions to cmd.
func registerProfileFlag(cmd *cobra.Command, target *string, usage string) {
	cmd.Flags().StringVar(target, "profile", "", usage)
	registerSelectionCompletions(cmd)
}

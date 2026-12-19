package config

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

// CustomGuardDefs resolves each custom guard's type through guard_types and
// validates guard_types and custom_guards without mutating the process-global
// seatbelt guard registry. Safe for config.LoadQuiet and concurrent callers.
func CustomGuardDefs(c *Config) (map[string]guards.CustomGuardConfig, error) {
	if c == nil {
		return nil, nil
	}
	for _, name := range slices.Sorted(maps.Keys(c.GuardTypes)) {
		if slices.Contains([]string{"always", "default", "opt-in"}, name) {
			return nil, fmt.Errorf("guard_types.%s: cannot redefine a built-in guard type", name)
		}
		if b := c.GuardTypes[name].Behavior; b != "default" && b != "opt-in" {
			return nil, fmt.Errorf("guard_types.%s: behavior must be default or opt-in, got %q", name, b)
		}
	}
	defs := make(map[string]guards.CustomGuardConfig, len(c.CustomGuards))
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(c.CustomGuards)) {
		g := c.CustomGuards[name]
		typ := g.Type
		if gt, ok := c.GuardTypes[typ]; ok {
			typ = gt.Behavior
		}
		def := guards.CustomGuardConfig{Type: typ, Description: g.Description, Paths: g.Paths, EnvOverride: g.EnvOverride, Allowed: g.Allowed}
		if err := guards.ValidateCustomGuard(name, def).Err(); err != nil {
			errs = append(errs, err)
		}
		defs[name] = def
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("custom_guards: %w", err)
	}
	return defs, nil
}

// registerCustomGuards resolves each custom guard's type through
// guard_types and registers the set with the seatbelt guard registry, so
// every sandbox lookup (guards, guards_extra, unguard, defaults) sees it.
func registerCustomGuards(c *Config) error {
	defs, err := CustomGuardDefs(c)
	if err != nil {
		return err
	}
	if err := guards.SetCustomGuards(defs); err != nil {
		return fmt.Errorf("custom_guards: %w", err)
	}
	return nil
}

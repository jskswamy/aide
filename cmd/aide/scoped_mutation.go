package main

import (
	"fmt"
	"io"
	"path/filepath"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/trust"
)

// scopedMutation describes a config edit that targets either the user-level
// (global) Context inside ~/.config/aide/config.yaml or the project-level
// override file. Each command supplies the per-scope mutate closure plus the
// success-message formatters.
type scopedMutation struct {
	contextMutate    func(ctx *config.Context) error
	projectMutate    func(po *config.ProjectOverride) error
	preSave          func() error
	postGlobalWrite  func() error
	postProjectWrite func(poPath string, existedBefore, wasTrusted bool) error
	successGlobal    func(ctxName string) string
	successProject   func(poPath string) string
}

// validateContextScope rejects the "--profile (or --context) without
// --global" combination that 14 cobra commands all guarded against by
// hand.
func validateContextScope(global bool, contextName string) error {
	if !global && contextName != "" {
		return fmt.Errorf("--profile (or the deprecated --context) requires --global")
	}
	return nil
}

// runScopedMutation dispatches m to the global or project edit path, persists
// the result, and prints the matching success message. Callers should still
// validate any command-specific flags (e.g. network-mode value) before
// invoking this helper.
func runScopedMutation(out io.Writer, global bool, contextName string, m scopedMutation) error {
	if err := validateContextScope(global, contextName); err != nil {
		return err
	}
	if global {
		cfg, ctxName, ctx, err := resolveContextForMutation(contextName)
		if err != nil {
			return err
		}
		if err := m.contextMutate(&ctx); err != nil {
			return err
		}
		if m.preSave != nil {
			if err := m.preSave(); err != nil {
				return err
			}
		}
		var snaps []fileSnapshot
		if m.postGlobalWrite != nil {
			snaps = captureFileSnapshots(
				config.FilePath(),
				filepath.Join(config.Dir(), "profiles", ctxName+".yaml"),
			)
		}
		cfg.Contexts[ctxName] = ctx
		if err := config.WriteConfigTo(cfg, config.FilePath()); err != nil {
			return fmt.Errorf("writing config: %w", err)
		}
		if m.postGlobalWrite != nil {
			if err := m.postGlobalWrite(); err != nil {
				restoreFileSnapshots(snaps)
				return err
			}
		}
		fmt.Fprintln(out, m.successGlobal(ctxName))
		return nil
	}
	_, po, poPath, err := resolveProjectOverrideForMutation(false)
	if err != nil {
		return err
	}
	if err := m.projectMutate(po); err != nil {
		return err
	}
	if m.preSave != nil {
		if err := m.preSave(); err != nil {
			return err
		}
	}
	rb := captureProjectRollback(poPath, trust.DefaultStore())
	if err := config.WriteProjectOverrideWithTrust(poPath, po, trust.DefaultStore()); err != nil {
		return fmt.Errorf("writing project config: %w", err)
	}
	if m.postProjectWrite != nil {
		if err := m.postProjectWrite(poPath, rb.snap.existed, rb.wasTrusted); err != nil {
			rb.rollback()
			return err
		}
	}
	fmt.Fprintln(out, m.successProject(poPath))
	return nil
}

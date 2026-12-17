// Package main provides the aide CLI commands.
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"

	"filippo.io/age/plugin"
	"github.com/spf13/cobra"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/launcher"
	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui/yubikey"
)

func resolveCmdOutputFormat(cmd *cobra.Command) (output.Format, error) {
	if cmd == nil || cmd.Flag("format") == nil {
		return output.Human, nil
	}
	return output.FromCmd(cmd)
}

func canPromptYubiKey(cmd *cobra.Command) (bool, error) {
	if cmd == nil {
		return false, nil
	}
	format, ferr := resolveCmdOutputFormat(cmd)
	if ferr != nil {
		return false, ferr
	}
	if format == output.JSON {
		return false, nil
	}
	in := cmd.InOrStdin()
	out := cmd.OutOrStdout()
	if !yubikey.IsInteractiveTerminal(in, out) {
		return false, nil
	}
	if in == os.Stdin && !isInputTTY(cmd) {
		return false, nil
	}
	return true, nil
}

func runSecretActionWithCmd(cmd *cobra.Command, title string, fn func(ui *plugin.ClientUI) error) error {
	ok, err := canPromptYubiKey(cmd)
	if err != nil {
		return err
	}
	if ok {
		return yubikey.RunActionWithIO(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), title, fn)
	}
	return fn(secrets.NonTTYClientUI())
}

func storeLoaderForCmd(cmd *cobra.Command, title string) launcher.StoreLoader {
	return func(storePath string) (map[string]string, error) {
		var loaded map[string]string
		err := runSecretActionWithCmd(cmd, title, func(ui *plugin.ClientUI) error {
			var lerr error
			loaded, lerr = secrets.LoadSecretsMapWithUI(storePath, ui)
			return lerr
		})
		if err != nil {
			return nil, err
		}
		return loaded, nil
	}
}

var secretsSignalExit = defaultSecretsSignalExit

func defaultSecretsSignalExit(sig os.Signal) {
	if s, ok := sig.(syscall.Signal); ok {
		signal.Reset(s)
		_ = syscall.Kill(os.Getpid(), s)
	}
	os.Exit(1)
}

func secretsStagingBaseDir() string {
	base := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR"))
	if base == "" || !filepath.IsAbs(base) {
		return os.TempDir()
	}
	if info, err := os.Lstat(base); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if resolved, rerr := filepath.EvalSymlinks(base); rerr == nil && resolved != "" {
			base = resolved
		}
	}
	return base
}

func ensurePrivateDir(dirPath string) error {
	info, err := os.Lstat(dirPath)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("secrets staging dir %s is not a real directory", dirPath)
		}
	case os.IsNotExist(err):
		if mkErr := os.MkdirAll(dirPath, 0o700); mkErr != nil {
			return fmt.Errorf("create secrets staging dir %s: %w", dirPath, mkErr)
		}
	default:
		return fmt.Errorf("stat secrets staging dir %s: %w", dirPath, err)
	}
	// #nosec G302 -- 0700 required for owner-only secrets staging dir
	if err := os.Chmod(dirPath, 0o700); err != nil {
		return fmt.Errorf("chmod secrets staging dir %s: %w", dirPath, err)
	}
	return nil
}

func startStagingSignalWatcher(sigCh <-chan os.Signal, stop func(), wipe func(), onExit func(os.Signal)) func() {
	done := make(chan struct{})
	finished := make(chan struct{})
	var closeOnce sync.Once
	go func() {
		defer close(finished)
		select {
		case sig, ok := <-sigCh:
			if !ok {
				return
			}
			stop()
			wipe()
			onExit(sig)
		case <-done:
			stop()
		}
	}()
	return func() {
		closeOnce.Do(func() {
			close(done)
			<-finished
		})
	}
}

// prepareSecretsStagingDir creates an owner-only (0700) staging directory
// under $XDG_RUNTIME_DIR/aide-<pid>/ (falling back to os.TempDir() when
// XDG_RUNTIME_DIR is unset) and registers signal cleanup for SIGINT, SIGTERM,
// SIGQUIT, and SIGHUP so plaintext YAML never lingers after an interrupt.
func prepareSecretsStagingDir() (stagingDir string, cleanup func(), err error) {
	pidDir := filepath.Join(secretsStagingBaseDir(), fmt.Sprintf("aide-%d", os.Getpid()))
	if err := ensurePrivateDir(pidDir); err != nil {
		return "", func() {}, err
	}
	stagingDir, err = os.MkdirTemp(pidDir, "secrets-")
	if err != nil {
		return "", func() {}, fmt.Errorf("create secrets staging dir: %w", err)
	}
	// #nosec G302 -- 0700 required for owner-only secrets staging dir
	if err := os.Chmod(stagingDir, 0o700); err != nil {
		_ = os.RemoveAll(stagingDir)
		_ = os.Remove(pidDir)
		return "", func() {}, fmt.Errorf("chmod secrets staging dir: %w", err)
	}

	var once sync.Once
	wipe := func() {
		once.Do(func() {
			_ = os.RemoveAll(stagingDir)
			_ = os.Remove(pidDir)
		})
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGHUP)
	stopSignals := startStagingSignalWatcher(sigCh, func() { signal.Stop(sigCh) }, wipe, secretsSignalExit)

	cleanup = func() {
		stopSignals()
		wipe()
	}
	return stagingDir, cleanup, nil
}

func createSecretStoreInteractive(cmd *cobra.Command, name, secretsDir, recipient string) error {
	stagingDir, stageCleanup, err := prepareSecretsStagingDir()
	if err != nil {
		return err
	}
	defer stageCleanup()

	mgr := secrets.NewManager(secretsDir, stagingDir)
	tmpFile, cleanup, err := mgr.PrepareCreateTemp(name, secretsDir)
	if err != nil {
		return err
	}
	defer cleanup()

	editorBin := resolveCLIEditor()
	if err := mgr.Editor().Run(editorBin, []string{tmpFile}, cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()); err != nil {
		return fmt.Errorf("editor exited with error: %w", err)
	}

	content, err := os.ReadFile(tmpFile) // #nosec G304 -- temp file owned by current user
	if err != nil {
		return fmt.Errorf("failed to read edited file: %w", err)
	}
	defer clear(content)

	if err := secrets.ValidateCreateContent(content); err != nil {
		return err
	}

	return runSecretActionWithCmd(cmd, "Encrypting Secrets", func(ui *plugin.ClientUI) error {
		return mgr.CreateFromContentWithUI(name, secretsDir, recipient, content, ui)
	})
}

func resolveCLIEditor() string {
	if ed := os.Getenv("EDITOR"); ed != "" {
		return ed
	}
	if ed := os.Getenv("VISUAL"); ed != "" {
		return ed
	}
	return "vi"
}

type secretsKeysResult struct {
	File string   `json:"file"`
	Keys []string `json:"keys"`
}

type secretsFileEntry struct {
	File       string   `json:"file"`
	Recipients []string `json:"recipients,omitempty"`
	UsedBy     []string `json:"used_by,omitempty"`
	Error      string   `json:"error,omitempty"`
}

func secretsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "secrets",
		Short: "Manage encrypted secrets",
	}
	cmd.AddCommand(secretsCreateCmd())
	cmd.AddCommand(secretsEditCmd())
	cmd.AddCommand(secretsKeysCmd())
	cmd.AddCommand(secretsListCmd())
	cmd.AddCommand(secretsRotateCmd())
	return cmd
}

func secretsCreateCmd() *cobra.Command {
	var ageKey string

	cmd := &cobra.Command{
		Use:          "create <name>",
		Short:        "Create a new encrypted secrets file",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			secretsDir := config.SecretsDir()
			if secretsDir == "" {
				return fmt.Errorf("cannot resolve aide config/secrets directory: set HOME or XDG_CONFIG_HOME")
			}
			recipient, err := secrets.ResolveRecipient(ageKey, bufio.NewReader(cmd.InOrStdin()), cmd.OutOrStdout(), isInputTTY(cmd), false)
			if err != nil {
				return err
			}
			if err := createSecretStoreInteractive(cmd, name, secretsDir, recipient); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created secrets/%s.enc.yaml\n", name)
			return nil
		},
	}

	cmd.Flags().StringVar(&ageKey, "age-key", "", "Age public key for encryption (discovered automatically if omitted)")
	return cmd
}

func secretsEditCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "edit <name>",
		Short:        "Edit an encrypted secrets file",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			secretsDir := config.SecretsDir()
			if secretsDir == "" {
				return fmt.Errorf("cannot resolve aide config/secrets directory: set HOME or XDG_CONFIG_HOME")
			}
			out := cmd.OutOrStdout()

			stagingDir, stageCleanup, err := prepareSecretsStagingDir()
			if err != nil {
				return err
			}
			defer stageCleanup()

			mgr := secrets.NewManager(secretsDir, stagingDir)

			// Single decrypt pass before opening $EDITOR; BubbleTea exits AltScreen
			// cleanly prior to handing stdin/stdout to the external editor.
			var editSess *secrets.EditSession
			if err := runSecretActionWithCmd(cmd, "Unlocking Secrets", func(ui *plugin.ClientUI) error {
				var perr error
				editSess, perr = mgr.PrepareEditWithUI(name, secretsDir, ui)
				return perr
			}); err != nil {
				return err
			}
			defer editSess.Close()

			if err := editSess.RunEditor(cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()); err != nil {
				return err
			}

			var editRes secrets.EditResult
			if err := runSecretActionWithCmd(cmd, "Saving Secrets", func(ui *plugin.ClientUI) error {
				var cerr error
				editRes, cerr = editSess.CommitWithUI(ui)
				return cerr
			}); err != nil {
				return err
			}

			fmt.Fprintf(out, "Updated secrets/%s.enc.yaml\n", name)

			if len(editRes.Added) > 0 || len(editRes.Removed) > 0 {
				fmt.Fprintln(out)
			}
			for _, k := range editRes.Added {
				fmt.Fprintf(out, "  + %s (new)\n", k)
			}
			for _, k := range editRes.Removed {
				fmt.Fprintf(out, "  - %s (removed)\n", k)
			}
			if len(editRes.Added) > 0 {
				fmt.Fprintf(out, "\nTip: Wire new keys to env vars:\n")
				for _, k := range editRes.Added {
					fmt.Fprintf(out, "  aide env set MY_VAR --secret-key %s --global\n", k)
				}
			}

			return nil
		},
	}
}

func secretsKeysCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "keys <name>",
		Short:        "List key names in an encrypted secrets file",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			format, ferr := resolveCmdOutputFormat(cmd)
			if ferr != nil {
				return ferr
			}

			name := args[0]
			filePath := config.ResolveSecretPath(name + ".enc.yaml")
			if filePath == "" {
				return fmt.Errorf("cannot resolve aide config/secrets directory: set HOME or XDG_CONFIG_HOME")
			}

			if _, err := os.Stat(filePath); os.IsNotExist(err) {
				return fmt.Errorf("secrets/%s.enc.yaml not found", name)
			}

			var data map[string][]byte
			if err := runSecretActionWithCmd(cmd, "Unlocking Secrets", func(ui *plugin.ClientUI) error {
				var decErr error
				data, decErr = secrets.DecryptSecretsWithUI(filePath, ui)
				return decErr
			}); err != nil {
				return fmt.Errorf("decrypting secrets file: %w", err)
			}
			defer secrets.ClearMapValues(data)

			keys := make([]string, 0, len(data))
			for k := range data {
				keys = append(keys, k)
			}
			sort.Strings(keys)

			result := secretsKeysResult{File: fmt.Sprintf("secrets/%s.enc.yaml", name), Keys: keys}
			out := cmd.OutOrStdout()
			return output.Emit(out, format, result, func(w io.Writer) error {
				for _, k := range result.Keys {
					fmt.Fprintln(w, k)
				}
				fmt.Fprintf(w, "\n%d keys in %s\n", len(result.Keys), result.File)
				return nil
			})
		},
	}
}

func secretsListCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "list",
		Short:        "List encrypted secrets files",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			secretsDir := config.SecretsDir()
			if secretsDir == "" {
				return fmt.Errorf("cannot resolve aide config/secrets directory: set HOME or XDG_CONFIG_HOME")
			}
			paths, err := filepath.Glob(filepath.Join(secretsDir, "*.enc.yaml"))
			if err != nil {
				return fmt.Errorf("scanning secrets directory: %w", err)
			}
			sort.Strings(paths)

			env, _ := cmdEnv(cmd)
			cfg := env.Config()
			secretsToContexts := make(map[string][]string)
			if cfg != nil {
				for ctxName, ctx := range cfg.Contexts {
					if ctx.Secret != "" {
						key := ctx.Secret
						if !strings.HasSuffix(key, ".enc.yaml") {
							key += ".enc.yaml"
						}
						secretsToContexts[key] = append(secretsToContexts[key], ctxName)
					}
				}
			}

			entries := make([]secretsFileEntry, 0, len(paths))
			for _, p := range paths {
				baseName := filepath.Base(p)
				e := secretsFileEntry{File: fmt.Sprintf("secrets/%s", baseName)}
				recipients, err := secrets.ListRecipients(p)
				if err != nil {
					e.Error = err.Error()
				} else {
					e.Recipients = recipients
				}
				if ctxNames, ok := secretsToContexts[baseName]; ok {
					sort.Strings(ctxNames)
					e.UsedBy = ctxNames
				}
				entries = append(entries, e)
			}

			out := cmd.OutOrStdout()
			format, ferr := output.FromCmd(cmd)
			if ferr != nil {
				return ferr
			}
			return output.Emit(out, format, entries, func(w io.Writer) error {
				if len(entries) == 0 {
					fmt.Fprintln(w, "No secrets files found.")
					return nil
				}
				for i, e := range entries {
					fmt.Fprintln(w, e.File)
					if e.Error != "" {
						fmt.Fprintf(w, "  Recipients: (error: %s)\n", e.Error)
					} else if len(e.Recipients) > 0 {
						fmt.Fprintf(w, "  Recipients: %s\n", strings.Join(e.Recipients, ", "))
					}
					if len(e.UsedBy) > 0 {
						fmt.Fprintf(w, "  Used by: %s\n", strings.Join(e.UsedBy, ", "))
					}
					if i < len(entries)-1 {
						fmt.Fprintln(w)
					}
				}
				return nil
			})
		},
	}
}

func secretsRotateCmd() *cobra.Command {
	var addKeys []string
	var removeKeys []string

	cmd := &cobra.Command{
		Use:          "rotate <name>",
		Short:        "Rotate age recipients for a secrets file",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		PreRunE: func(_ *cobra.Command, _ []string) error {
			if len(addKeys) == 0 && len(removeKeys) == 0 {
				return fmt.Errorf("at least one of --add-key or --remove-key is required")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			filePath := config.ResolveSecretPath(name + ".enc.yaml")
			if filePath == "" {
				return fmt.Errorf("cannot resolve aide config/secrets directory: set HOME or XDG_CONFIG_HOME")
			}
			if err := runSecretActionWithCmd(cmd, "Rotating Recipients", func(ui *plugin.ClientUI) error {
				return secrets.RotateKeysWithUI(filePath, addKeys, removeKeys, ui)
			}); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Rotated secrets/%s.enc.yaml\n", name)
			return nil
		},
	}

	cmd.Flags().StringSliceVar(&addKeys, "add-key", nil, "Age public key to add as recipient")
	cmd.Flags().StringSliceVar(&removeKeys, "remove-key", nil, "Age public key to remove as recipient")
	return cmd
}

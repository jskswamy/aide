package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/mux"
)

func TestMuxCLI(t *testing.T) {
	home, _, _ := setupIsolatedSessionCtlEnv(t)
	cfgHome := os.Getenv("XDG_CONFIG_HOME")
	t.Setenv("WEZTERM_CONFIG_DIR", filepath.Join(cfgHome, "wezterm"))
	t.Setenv("ZELLIJ_CONFIG_DIR", filepath.Join(cfgHome, "zellij"))
	t.Setenv("KITTY_CONFIG_DIRECTORY", filepath.Join(cfgHome, "kitty"))
	_ = home

	// Unknown mux rejected.
	root := buildRootCmd(nil)
	root.SetArgs([]string{"mux", "unknownmux", "install"})
	if err := root.Execute(); err == nil {
		t.Fatal("expected unknown mux error")
	}

	// Unknown action rejected.
	root = buildRootCmd(nil)
	root.SetArgs([]string{"mux", "tmux", "bogus"})
	if err := root.Execute(); err == nil {
		t.Fatal("expected unknown action error")
	}

	// aide mux rex install / status / remove (--format json).
	for _, sub := range [][]string{
		{"mux", "rex", "install", "--format", "json"},
		{"mux", "rex", "status", "--format", "json"},
		{"mux", "rex", "remove", "--format", "json"},
	} {
		root = buildRootCmd(nil)
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(sub)
		if err := root.Execute(); err != nil {
			t.Fatalf("aide %v: %v", sub, err)
		}
		var res mux.ActionResult
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatalf("unmarshal %v: %v (%s)", sub, err, out.String())
		}
		if res.Mux != "rex" {
			t.Errorf("res.Mux = %q, want rex", res.Mux)
		}
	}

	// aide mux <name> install / status / remove across all 6 muxes (human output).
	for _, name := range mux.ValidMuxNames() {
		for _, action := range []string{"install", "status", "remove"} {
			root = buildRootCmd(nil)
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetArgs([]string{"mux", name, action})
			if err := root.Execute(); err != nil {
				t.Fatalf("aide mux %s %s: %v", name, action, err)
			}
			if !strings.Contains(strings.ToLower(out.String()), name) {
				t.Errorf("aide mux %s %s output missing mux name: %q", name, action, out.String())
			}
		}
	}
}

package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
)

// A second gateway added with the default harnesses serves Codex on itself.
func TestGatewayAddSecondGatewayServesCodexDirectly(t *testing.T) {
	e := newGatewayEnv(t)
	for _, n := range []string{"g1", "g2"} {
		if out, err := runGateway(t, gwCmdToken+"\n", "add", n, "--url", e.srv.URL, "--profile", "work", "--token-stdin"); err != nil {
			t.Fatalf("add %s: %v\n%s", n, err, out)
		}
	}
	ctx := mustLoadProfile(t, filepath.Join(e.xdg, "aide"), "work")
	if g2, ok := ctx.Gateways["g2"]; !ok || strings.Join(g2.Harnesses, ",") != "claude,pi,omp,opencode,codex" {
		t.Errorf("g2 = %+v, %v", g2, ok)
	}
	if _, ok := ctx.Gateways["g2-codex"]; ok {
		t.Errorf("unexpected g2-codex sibling: %+v", ctx.Gateways["g2-codex"])
	}
}

func mustLoadProfile(t *testing.T, cfgDir, name string) config.Context {
	t.Helper()
	cfg, err := config.Load(cfgDir, "")
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Contexts[name]
}

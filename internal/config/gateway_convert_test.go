package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestConvertLegacyGateways(t *testing.T) {
	tests := []struct {
		name        string
		ctx         Context
		wantNames   []string
		wantRenames map[string]map[string]string
		check       func(t *testing.T, got map[string]GatewayConfig)
	}{
		{
			name: "collapses already-split <gw>-codex sibling back into <gw>",
			ctx: Context{Gateways: map[string]GatewayConfig{
				"a":       {URL: "https://gw.example.com", API: "anthropic-messages", Store: "s", Key: "k", Harnesses: []string{"claude", "pi", "omp", "opencode"}},
				"a-codex": {URL: "https://gw.example.com/v1", API: "openai-responses", Store: "s", Key: "k", Harnesses: []string{"codex"}},
			}},
			wantNames:   []string{"a"},
			wantRenames: map[string]map[string]string{"codex": {"a-codex": "a"}},
			check: func(t *testing.T, got map[string]GatewayConfig) {
				if !reflect.DeepEqual(got["a"].Harnesses, []string{"claude", "pi", "omp", "opencode", "codex"}) {
					t.Errorf("a.Harnesses = %v, want codex merged in", got["a"].Harnesses)
				}
			},
		},
		{
			name:      "new schema entries pass through",
			ctx:       Context{Gateways: map[string]GatewayConfig{"n": {URL: "https://x.example.com", API: "openai-responses", Harnesses: []string{"codex"}}}},
			wantNames: []string{"n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, renames := ConvertLegacyGateways(tt.ctx)
			var names []string
			for n := range got {
				names = append(names, n)
			}
			if len(names) != len(tt.wantNames) {
				t.Fatalf("names = %v, want %v", names, tt.wantNames)
			}
			for _, n := range tt.wantNames {
				if _, ok := got[n]; !ok {
					t.Fatalf("missing %q in %v", n, names)
				}
			}
			if !reflect.DeepEqual(renames, tt.wantRenames) {
				t.Errorf("renames = %v, want %v", renames, tt.wantRenames)
			}
			if tt.check != nil {
				tt.check(t, got)
			}
		})
	}
}

const choiceProfile = `profiles:
  work:
    agent: claude
    config_dir_name: work
    gateway_choice:
      claude: none
      codex: ghost
    gateways:
      a:
        base_url: https://gw.example.com
        store: s
        key: k
default_profile: work
`

func TestLoadAcceptsNewFormGatewayWithoutMigration(t *testing.T) {
	body := strings.Replace(choiceProfile, "base_url:", "url:", 1)
	cfg, err := loadYAML(t, body)
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}
	if cfg.NeedsGatewayMigration {
		t.Error("a gateway in the new form needs no migration")
	}
}

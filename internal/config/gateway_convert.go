package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Wire protocol names as the api: field spells them.
const (
	apiAnthropicMessages = string(GatewayAPIAnthropicMessages)
	apiOpenAIResponses   = string(GatewayAPIOpenAIResponses)
)

// LegacyConversion is what a profile's legacy shapes become in the new
// gateway form: legacy gateways (one base_url serving Anthropic
// Messages and, for Codex, the OpenAI API), provider credentials:
// entries, provider switches and endpoints in env:, and the choice
// default_credentials: made. It reads only the profile, so the result
// never depends on the directory a command runs in.
type LegacyConversion struct {
	// Gateways holds every gateway of the profile in the new form:
	// entries already in it pass through.
	Gateways map[string]GatewayConfig
	// Renames maps harness, then old name, to the gateway that now
	// serves that harness.
	Renames map[string]map[string]string
	// Choice is, per gateway harness, the gateway today's default rule
	// injects ("none" when it injects none); absent when no converted
	// gateway is marked for the harness. A provider switch in env: wins.
	Choice map[string]string
	// Inherited marks the harnesses whose Choice came from the sorted
	// gateway order, not from default_credentials:.
	Inherited map[string]bool
	// Legacy is true when a legacy gateways: entry was converted.
	Legacy bool
	// Credentials and Env are the credentials: and env: entries that
	// became gateways and leave the profile.
	Credentials, Env []string
	// Moved are the env: provider keys that stay keys: they move into
	// credentials: and keep being injected.
	Moved []LegacyCredential
	// Converted has one line per credential or env: entry converted.
	Converted []string
	// CodexLost are credentials that served Codex and no longer do.
	CodexLost []CodexLoss
}

// CodexLoss is a converted credential whose preset does not serve
// Codex: Name, the endpoint it used and its key.
type CodexLoss struct{ Name, URL, Store, Key string }

// NeedsMigration reports whether the profile has anything to convert.
func (c LegacyConversion) NeedsMigration() bool {
	return c.Legacy || len(c.Credentials) > 0 || len(c.Env) > 0 || len(c.Moved) > 0
}

// Apply returns ctx with the derived fields the loader and launch read:
// the converted gateways, the choice they derive and the entries that
// left credentials: and env:. Nothing it sets is serialized.
func (c LegacyConversion) Apply(ctx Context) Context {
	ctx.Gateways, ctx.DerivedChoice = c.Gateways, c.Choice
	ctx.ConvertedCredentials, ctx.ConvertedEnv, ctx.MovedCredentials = c.Credentials, c.Env, c.Moved
	if len(c.Renames) > 0 && len(ctx.GatewayChoice) > 0 {
		cloned := false
		for h, ch := range ctx.GatewayChoice {
			if to := c.Renames[h][ch]; to != "" {
				if !cloned {
					ctx.GatewayChoice = maps.Clone(ctx.GatewayChoice)
					cloned = true
				}
				ctx.GatewayChoice[h] = to
			}
		}
	}
	return ctx
}

// Residual returns ctx without what became a gateway: the converted
// credentials, their default_credentials: names and the converted env:
// keys, which launch must not inject a second time. The env: keys that
// stay keys move into credentials:, selected by default.
func (c Context) Residual() Context {
	if len(c.ConvertedCredentials) == 0 && len(c.ConvertedEnv) == 0 && len(c.MovedCredentials) == 0 {
		return c
	}
	gone := func(n string) bool { return slices.Contains(c.ConvertedCredentials, n) }
	c.Credentials = maps.Clone(c.Credentials)
	maps.DeleteFunc(c.Credentials, func(n string, _ CredentialBinding) bool { return gone(n) })
	c.DefaultCredentials = slices.DeleteFunc(slices.Clone(c.DefaultCredentials), gone)
	c.Env = maps.Clone(c.Env)
	for _, k := range c.ConvertedEnv {
		delete(c.Env, k)
	}
	for _, l := range c.MovedCredentials {
		delete(c.Env, l.EnvVar)
		if c.Credentials == nil {
			c.Credentials = map[string]CredentialBinding{}
		}
		c.Credentials[l.Name] = l.Binding
		if !slices.Contains(c.DefaultCredentials, l.Name) {
			c.DefaultCredentials = append(c.DefaultCredentials, l.Name)
		}
	}
	return c
}

// ConvertLegacyGateways is ConvertLegacy's gateways and renames.
func ConvertLegacyGateways(ctx Context) (gateways map[string]GatewayConfig, renames map[string]map[string]string) {
	conv := ConvertLegacy(ctx)
	return conv.Gateways, conv.Renames
}

// ConvertLegacy translates ctx into the new gateway form. Entries
// already in it pass through. Codex *used* a legacy gateway when
// codex is listed in its harnesses: or default_credentials: selects it
// for Codex. Credentials are converted by convertCredential.
func ConvertLegacy(ctx Context) LegacyConversion {
	if len(ctx.ConvertedCredentials) > 0 || len(ctx.ConvertedEnv) > 0 {
		orig := maps.Clone(ctx.Gateways)
		for k, gw := range orig {
			if slices.Contains(ctx.ConvertedCredentials, k) {
				delete(orig, k)
				continue
			}
			if sw := gw.SwitchSpec(); sw != nil {
				allInEnv := len(sw.Env) > 0
				for ek := range sw.Env {
					if !slices.Contains(ctx.ConvertedEnv, ek) {
						allInEnv = false
						break
					}
				}
				if allInEnv {
					delete(orig, k)
					continue
				}
			}
			if slices.Contains(ctx.ConvertedEnv, "ANTHROPIC_BASE_URL") &&
				(k == LegacyBindingName("ANTHROPIC_AUTH_TOKEN") || k == LegacyBindingName("ANTHROPIC_API_KEY")) {
				delete(orig, k)
			}
		}
		ctx.Gateways = orig
	}
	cv := &converter{ctx: ctx, LegacyConversion: LegacyConversion{Gateways: map[string]GatewayConfig{}}}
	cv.ctx2 = ctx
	if t, l, err := implicitCredentials(ctx, ctx.Secret); err == nil {
		cv.ctx2, cv.implicit = t, l
	}
	cv.synth = cv.ctx2
	cv.taken = slices.Sorted(maps.Keys(ctx.Gateways))
	cv.gateways()
	cv.envSwitch()
	cv.envEndpoint()
	cv.credentials()
	cv.moveKeys()
	cv.choices()
	return cv.LegacyConversion
}

type converter struct {
	LegacyConversion
	ctx, ctx2, synth Context
	err              error
	taken            []string
	// names are the legacy gateway and credential names that became
	// gateways, and so derive a choice.
	names map[string]bool
	// made are the gateways the conversion created; forced are choices
	// an env: provider switch makes; implicit are the credentials from
	// env: secret references.
	made     []string
	forced   map[string]string
	implicit []LegacyCredential
}

func (cv *converter) rename(h, from, to string) {
	if cv.Renames == nil {
		cv.Renames = map[string]map[string]string{}
	}
	if cv.Renames[h] == nil {
		cv.Renames[h] = map[string]string{}
	}
	cv.Renames[h][from] = to
}

// free reports whether candidate collides with no gateway, no reserved
// name and no gateway's AIDE_GW_<NAME>_KEY.
func (cv *converter) free(candidate string) bool {
	return !reservedGatewayName(candidate) && !slices.ContainsFunc(cv.taken, func(o string) bool {
		return GatewayKeyVar(o) == GatewayKeyVar(candidate)
	})
}

func (cv *converter) unique(base string) string {
	name := base
	for n := 2; !cv.free(name); n++ {
		name = fmt.Sprintf("%s-%d", base, n)
	}
	cv.taken = append(cv.taken, name)
	return name
}

func (cv *converter) markConverted(name string) {
	if cv.names == nil {
		cv.names = map[string]bool{}
	}
	cv.names[name] = true
}

func (cv *converter) gateways() {
	for _, old := range slices.Sorted(maps.Keys(cv.ctx.Gateways)) {
		cv.Gateways[old] = cv.ctx.Gateways[old]
	}
	cv.collapseCodexSiblings()
}

// collapseCodexSiblings folds an already-split <gw>-codex sibling back
// into <gw> when both are custom gateways on the same normalized base
// URL with the same secret binding.
func (cv *converter) collapseCodexSiblings() {
	for _, sibName := range slices.Sorted(maps.Keys(cv.Gateways)) {
		baseName, ok := strings.CutSuffix(sibName, "-codex")
		if !ok || baseName == "" {
			continue
		}
		base, hasBase := cv.Gateways[baseName]
		sib := cv.Gateways[sibName]
		if !hasBase || base.Preset != "" || sib.Preset != "" ||
			base.API != apiAnthropicMessages || sib.API != apiOpenAIResponses ||
			!slices.Equal(sib.Harnesses, []string{"codex"}) ||
			NormalizeGatewayBaseURL(sib.EndpointURL()) != NormalizeGatewayBaseURL(base.EndpointURL()) ||
			sib.Store != base.Store || sib.Key != base.Key || sib.NoAuth != base.NoAuth {
			continue
		}
		if !slices.Contains(base.Harnesses, "codex") {
			base.Harnesses = append(slices.Clone(base.Harnesses), "codex")
		}
		cv.Gateways[baseName] = base
		delete(cv.Gateways, sibName)
		cv.Legacy = true
		cv.rename("codex", sibName, baseName)
	}
}

// reservedBase is the name a reserved gateway name starts from when renamed.
func reservedBase(old string) string {
	if strings.HasPrefix(strings.ToLower(old), "aide-") {
		return "gw-" + old // old+"-gw" would still be reserved
	}
	return old + "-gw"
}

// reservedGatewayName reports names a gateway may not use: "none" is a
// choice value and "aide-<gw>" names the entries aide writes into harness files.
func reservedGatewayName(name string) bool {
	n := strings.ToLower(name)
	return n == "none" || strings.HasPrefix(n, "aide-")
}

// translateLegacyGateways fills each context's derived fields (see
// LegacyConversion.Apply) and the config's LegacyRenames. Nothing it
// sets is serialized.
func (c *Config) translateLegacyGateways() {
	for name, ctx := range c.Contexts {
		conv := ConvertLegacy(ctx)
		c.NeedsGatewayMigration = c.NeedsGatewayMigration || conv.NeedsMigration()
		c.Contexts[name] = conv.Apply(ctx)
		if conv.Renames != nil {
			if c.LegacyRenames == nil {
				c.LegacyRenames = map[string]map[string]map[string]string{}
			}
			c.LegacyRenames[name] = conv.Renames
		}
	}
}

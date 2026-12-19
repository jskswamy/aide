package launcher

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/prefs"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/transcript"
)

// RankerPoolOptions configures a thread-safe RankerPool managing at most one
// active conversation-ranker agentquery.Session at a time.
type RankerPoolOptions struct {
	// ResolveHarness maps a caller targetHarness (possibly empty or an agent alias)
	// to its canonical harness identifier so repeat calls reuse the active session.
	ResolveHarness func(targetHarness string) string
	// Build constructs a fresh conversation-ranker Session for targetHarness.
	Build func(targetHarness string) (*agentquery.Session, error)
	// OnClose runs optional cleanup (such as zeroing a standalone secret cache)
	// whenever Close is called.
	OnClose func()
}

// RankerPool serializes creation, reuse, background warming, live progress,
// and deterministic teardown of a RoleConversationRanker session across
// standalone Launchpad (`aide`, `aide resume`) and in-session `Ctrl+]` Switch.
type RankerPool struct {
	opts         RankerPoolOptions
	mu           sync.Mutex
	gen          uint64
	genCtx       context.Context
	genCancel    context.CancelFunc
	sess         *agentquery.Session
	harness      string
	exactSecrets []string
}

// NewRankerPool creates a new RankerPool backed by opts.
func NewRankerPool(opts RankerPoolOptions) *RankerPool {
	return &RankerPool{opts: opts}
}

func (p *RankerPool) canonicalHarness(targetHarness string) string {
	if p.opts.ResolveHarness != nil {
		if h := strings.TrimSpace(p.opts.ResolveHarness(targetHarness)); h != "" {
			return h
		}
	}
	return strings.TrimSpace(targetHarness)
}

func (p *RankerPool) acquire(targetHarness string) (*agentquery.Session, context.Context, error) {
	if p == nil || p.opts.Build == nil {
		return nil, nil, fmt.Errorf("assistant search unavailable for %s", cmp.Or(strings.TrimSpace(targetHarness), "assistant"))
	}
	h := p.canonicalHarness(targetHarness)

	p.mu.Lock()
	if p.genCtx == nil {
		p.genCtx, p.genCancel = context.WithCancel(context.Background())
	}
	gen := p.gen
	genCtx := p.genCtx
	var toClose *agentquery.Session
	if p.sess != nil && (p.harness == h || (h != "" && p.sess.Harness() == h)) {
		sess := p.sess
		p.mu.Unlock()
		return sess, genCtx, nil
	}
	if p.sess != nil {
		toClose = p.sess
		p.sess = nil
		p.harness = ""
	}
	p.mu.Unlock()

	if toClose != nil {
		toClose.Close()
	}

	buildArg := cmp.Or(h, targetHarness)
	created, err := p.opts.Build(buildArg)
	if err != nil {
		return nil, nil, err
	}
	if created == nil {
		return nil, nil, fmt.Errorf("assistant search unavailable for %s", cmp.Or(h, strings.TrimSpace(targetHarness), "assistant"))
	}
	actualH := cmp.Or(created.Harness(), h)

	var (
		sess *agentquery.Session
		dup  *agentquery.Session
	)
	p.mu.Lock()
	if p.gen != gen {
		p.mu.Unlock()
		created.Close()
		return nil, nil, context.Canceled
	}
	switch {
	case p.sess == nil:
		p.sess = created
		p.harness = actualH
		sess = created
	case p.harness == actualH || p.sess.Harness() == actualH:
		sess = p.sess
		dup = created
	default:
		dup = p.sess
		p.sess = created
		p.harness = actualH
		sess = created
	}
	outCtx := p.genCtx
	p.mu.Unlock()

	if dup != nil {
		dup.Close()
	}
	return sess, outCtx, nil
}

// Ask acquires or reuses the ranker session for targetHarness, updates its
// candidate session index and air-gap consent state, and runs one query turn.
func (p *RankerPool) Ask(
	ctx context.Context,
	targetHarness, query string,
	entries []transcript.SessionEntry,
	airGapConsented bool,
) (agentquery.AskResult, error) {
	sess, _, err := p.acquire(targetHarness)
	if err != nil {
		return agentquery.AskResult{}, err
	}
	sess.SetSessions(entries)
	sess.SetAirGapConsented(airGapConsented)
	return sess.Ask(ctx, query)
}

// Warm returns a background tea.Cmd that acquires the ranker session for
// targetHarness and pre-warms its persistent helper worker (e.g. `agy acp`)
// silently while the user types their `?` query.
func (p *RankerPool) Warm(targetHarness string) tea.Cmd {
	if p == nil {
		return nil
	}
	return func() tea.Msg {
		sess, wctx, err := p.acquire(targetHarness)
		if err != nil || sess == nil || wctx == nil || wctx.Err() != nil {
			return nil
		}
		_, _ = sess.Warm(wctx)
		return nil
	}
}

// Live returns the real-time streaming progress snapshot of the active ranker session.
func (p *RankerPool) Live() agentquery.LiveSnapshot {
	if p == nil {
		return agentquery.LiveSnapshot{}
	}
	p.mu.Lock()
	sess := p.sess
	p.mu.Unlock()
	if sess == nil {
		return agentquery.LiveSnapshot{}
	}
	return sess.Live()
}

// RecordExactSecrets merges non-empty secret values into the pool's in-memory
// redaction list so transcript loaders can scrub known values without blocking.
func (p *RankerPool) RecordExactSecrets(values []string) {
	if p == nil || len(values) == 0 {
		return
	}
	p.mu.Lock()
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			p.exactSecrets = appendUniquePath(p.exactSecrets, v)
		}
	}
	p.mu.Unlock()
}

// ExactSecrets returns a snapshot of currently known secret values for redaction.
func (p *RankerPool) ExactSecrets() []string {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.exactSecrets)
}

// Close cancels any in-flight background Warm, closes the active ranker session,
// and invokes OnClose cleanup. Safe to call multiple times.
func (p *RankerPool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.gen++
	cancel := p.genCancel
	p.genCtx = nil
	p.genCancel = nil
	old := p.sess
	p.sess = nil
	p.harness = ""
	p.exactSecrets = nil
	onClose := p.opts.OnClose
	p.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if old != nil {
		old.Close()
	}
	if onClose != nil {
		onClose()
	}
}

// StandaloneRankerOptions configures NewStandaloneRankerPool for standalone CLI
// surfaces (`aide`, `aide resume`, `aide session history`) where no live
// sessionhost cache exists yet.
type StandaloneRankerOptions struct {
	Config      *config.Config
	ConfigDir   string
	ProfileName string
	ProfileCtx  config.Context
	HomeDir     string
	CWD         string
	Launcher    *Launcher
	LookPath    func(string) (string, error)
}

// NewStandaloneRankerPool returns a RankerPool for standalone Launchpad/resume
// that resolves CLI/repo gateway choices, non-interactively unlocks software-age
// gateway & profile secrets (failing with an actionable message if a hardware
// YubiKey touch/PIN is required while Bubble Tea owns the TTY), and forwards
// LookPath, ExactSecrets, and ResolvedProfileEnv into ReadOnlySpawner.
func NewStandaloneRankerPool(opts StandaloneRankerOptions) *RankerPool {
	secretCache := newSessionSecretCache()
	var pool *RankerPool
	pool = NewRankerPool(RankerPoolOptions{
		ResolveHarness: func(targetHarness string) string {
			return ResolveProfileHarness(opts.Config, opts.ProfileName, targetHarness)
		},
		Build: func(targetHarness string) (*agentquery.Session, error) {
			sess, secretsFound, err := buildStandaloneRankerSession(opts, secretCache, targetHarness)
			if len(secretsFound) > 0 {
				pool.RecordExactSecrets(secretsFound)
			}
			return sess, err
		},
		OnClose: secretCache.Close,
	})
	return pool
}

func buildStandaloneRankerSession(
	opts StandaloneRankerOptions,
	secretCache *sessionSecretCache,
	targetHarness string,
) (*agentquery.Session, []string, error) {
	if opts.Config == nil {
		return nil, nil, errors.New("config not loaded")
	}
	h := ResolveProfileHarness(opts.Config, opts.ProfileName, targetHarness)
	d, ok := harness.Lookup(h)
	if !ok || !d.EligibleForProfile(opts.ProfileName) {
		return nil, nil, fmt.Errorf("assistant search unavailable for %s", cmp.Or(h, strings.TrimSpace(targetHarness), "assistant"))
	}
	if _, hasProf := opts.Config.Contexts[opts.ProfileName]; !hasProf {
		return nil, nil, fmt.Errorf("unknown profile %q", opts.ProfileName)
	}

	lookPath := opts.LookPath
	var selIn SelectionInputs
	prefsPath := ""
	if opts.Launcher != nil {
		if lookPath == nil {
			lookPath = opts.Launcher.LookPath
		}
		selIn.Credentials = slices.Clone(opts.Launcher.Credentials)
		selIn.CredentialsSet = opts.Launcher.CredentialsSet
		if opts.HomeDir != "" {
			prefsPath = opts.Launcher.prefsPath(opts.HomeDir)
		}
	} else if opts.HomeDir != "" {
		prefsPath = prefs.DefaultPath(opts.HomeDir)
	}
	if prefsPath != "" && opts.CWD != "" {
		if saved, serr := SavedPreference(prefsPath, opts.ProfileName, aidectx.GitRemotes(opts.CWD)); serr == nil {
			selIn.Saved = saved
		}
	}

	rankerCfg := opts.Config
	profileCtx := rankerCfg.Contexts[opts.ProfileName]
	choice, _, choiceErr := ResolveChoice(opts.ProfileName, profileCtx, h, selIn, nil)
	if choiceErr != nil {
		return nil, nil, choiceErr
	}
	if choice.Value != "" {
		rankerCfg = overlayConfigGateway(rankerCfg, opts.ProfileName, h, choice.Value)
		profileCtx = rankerCfg.Contexts[opts.ProfileName]
	}

	secretsDir := ""
	if opts.ConfigDir != "" {
		secretsDir = filepath.Join(opts.ConfigDir, "secrets")
	}
	ambientEnv := ambientProfileScopedEnv(opts.ProfileName)
	resolvedEnv := map[string]string{}
	var exactSecrets []string

	// 1. Pre-resolve selected gateway credentials (reusing profile-scoped ambient
	// tokens when running inside an already-unlocked aide session, or decrypting
	// non-interactively via NonTTYClientUI so YubiKey prompts fail fast with a
	// clear message instead of touching /dev/tty under Bubble Tea).
	gwEnv, gwSecrets, gwErr := resolveHelperGatewayEnvWithCache(profileCtx, h, ambientEnv, secretsDir, secretCache)
	if gwErr != nil {
		return nil, nil, gwErr
	}
	maps.Copy(resolvedEnv, gwEnv)
	for _, s := range gwSecrets {
		exactSecrets = appendUniquePath(exactSecrets, s)
	}

	// 2. Best-effort resolve declared {{ .secrets.* }} templates in Context.Env
	// when Context.Secret is already in profile-scoped ambient env or unlockable
	// non-interactively (software age key). A YubiKey-locked Context.Secret does
	// not block native-login assistants unless a gateway above required it.
	var pendingTpls map[string]string
	for k, rawV := range profileCtx.Env {
		if !isSecretTemplate(rawV) {
			continue
		}
		if v, ok := ambientEnv[k]; ok && strings.TrimSpace(v) != "" {
			resolvedEnv[k] = v
			exactSecrets = appendUniquePath(exactSecrets, v)
			continue
		}
		if profileCtx.Secret != "" {
			if pendingTpls == nil {
				pendingTpls = make(map[string]string)
			}
			pendingTpls[k] = rawV
		}
	}
	if len(pendingTpls) > 0 && profileCtx.Secret != "" {
		loadStore := CachingStoreLoader(loadStoreFromWith(
			secretsDir,
			secretCache.Loader(context.Background(), false, nil, nil),
		))
		if secretsMap, serr := loadStore(profileCtx.Secret); serr == nil {
			for _, sv := range secretsMap {
				if strings.TrimSpace(sv) != "" {
					exactSecrets = appendUniquePath(exactSecrets, sv)
				}
			}
			if tplResolved, terr := config.ResolveTemplates(pendingTpls, &config.TemplateData{
				Secrets:     secretsMap,
				ProjectRoot: opts.CWD,
			}); terr == nil {
				for k, v := range tplResolved {
					resolvedEnv[k] = v
					if strings.TrimSpace(v) != "" {
						exactSecrets = appendUniquePath(exactSecrets, v)
					}
				}
			}
		}
	}

	if len(resolvedEnv) > 0 {
		resolvedEnv["AIDE_PROFILE"] = opts.ProfileName
	} else {
		resolvedEnv = nil
	}

	sess := NewConversationRankerSessionWithEnv(
		rankerCfg,
		opts.ConfigDir,
		opts.ProfileName,
		opts.HomeDir,
		opts.CWD,
		lookPath,
		exactSecrets,
		resolvedEnv,
		h,
	)
	if sess == nil {
		return nil, exactSecrets, fmt.Errorf("assistant search unavailable for %s", h)
	}
	return sess, exactSecrets, nil
}

func ambientProfileScopedEnv(profileName string) map[string]string {
	if strings.TrimSpace(profileName) == "" {
		return nil
	}
	boundProf := cmp.Or(strings.TrimSpace(os.Getenv("AIDE_PROFILE")), strings.TrimSpace(os.Getenv("AIDE_CONTEXT")))
	if boundProf == "" || boundProf != profileName {
		return nil
	}
	environ := os.Environ()
	out := make(map[string]string, len(environ))
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out
}

func resolveHelperGatewayEnvWithCache(
	ctx config.Context,
	harnessName string,
	preResolved map[string]string,
	secretsDir string,
	secretCache *sessionSecretCache,
) (map[string]string, []string, error) {
	if secretCache == nil {
		return resolveHelperGatewayEnv(ctx, harnessName, preResolved, secretsDir)
	}
	gwName, gw, ok := selectedHelperGateway(ctx, harnessName)
	if !ok {
		return nil, nil, nil
	}
	if gw.NoAuth || gw.Store == "" || hasPreResolvedGatewayCheck(ctx, harnessName, preResolved) {
		return resolveHelperGatewayEnv(ctx, harnessName, preResolved, secretsDir)
	}
	if gw.Key == "" {
		return resolveHelperGatewayEnv(ctx, harnessName, preResolved, secretsDir)
	}
	if err := config.ValidateGatewayTarget(gwName, gw); err != nil {
		return nil, nil, err
	}
	binding := config.GatewayBinding(gwName, gw)
	route, hasRoute := binding.Route(gwName, harnessName)
	if !hasRoute {
		return nil, nil, fmt.Errorf("gateway %q does not support harness %q", gwName, harnessName)
	}
	// If Switch endpoint (e.g. Vertex/Bedrock keyless switch), delegate directly.
	if len(route.Env) == 0 {
		return resolveHelperGatewayEnv(ctx, harnessName, preResolved, secretsDir)
	}
	load := loadStoreFromWith(secretsDir, secretCache.Loader(context.Background(), false, nil, nil))
	val, err := ResolveStoreKey(load, fmt.Sprintf("gateway %q", gwName), gw.Store, gw.Key)
	if err != nil {
		if errors.Is(err, secrets.ErrNoTTYPrompt) {
			return nil, nil, fmt.Errorf("gateway %q requires secret store %q (hardware key touch/PIN cannot prompt while TUI is active — use / to filter locally, or open from an active aide session): %w", gwName, gw.Store, err)
		}
		return nil, nil, fmt.Errorf("gateway %q requires secret store %q (open chat from an active aide session or unlock store first): %w", gwName, gw.Store, err)
	}
	seeded := make(map[string]string, len(route.Set)+len(route.Env)+1)
	maps.Copy(seeded, route.Set)
	for _, envKey := range route.Env {
		seeded[envKey] = val
	}
	return resolveHelperGatewayEnv(ctx, harnessName, seeded, secretsDir)
}

func hasPreResolvedGatewayCheck(ctx config.Context, harnessName string, preResolved map[string]string) bool {
	if len(preResolved) == 0 {
		return false
	}
	gwName, gw, ok := selectedHelperGateway(ctx, harnessName)
	if !ok {
		return false
	}
	binding := config.GatewayBinding(gwName, gw)
	route, hasRoute := binding.Route(gwName, harnessName)
	if !hasRoute {
		return false
	}
	return hasPreResolvedGatewayTokens(route.Env, route.Set, preResolved)
}

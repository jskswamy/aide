package launcher

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/prefs"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/pkg/conversation"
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
	entries []conversation.Session,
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
		// Keep background Warm strictly NonTTYClientUI so it fails silently on
		// StoreLockedError without ever prompting while the user is typing.
		_, _ = sess.Warm(secrets.WithClientUI(wctx, secrets.NonTTYClientUI()))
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
	// SecretCache optionally injects an externally owned profile-scoped cache.
	// When non-nil, RankerPool reuses it without closing it in Close.
	SecretCache *SecretCache
}

// NewStandaloneRankerPool returns a RankerPool for standalone Launchpad/resume
// that resolves CLI/repo gateway choices and forwards LookPath, SecretCache,
// OnExactSecrets, and ambient profile-scoped ResolvedProfileEnv into
// ReadOnlySpawner (the single secret-resolution seam).
func NewStandaloneRankerPool(opts StandaloneRankerOptions) *RankerPool {
	secretCache := opts.SecretCache
	var onClose func()
	if secretCache == nil {
		secretCache = NewSecretCache(opts.ProfileName)
		onClose = secretCache.Close
	}
	var pool *RankerPool
	pool = NewRankerPool(RankerPoolOptions{
		ResolveHarness: func(targetHarness string) string {
			return ResolveProfileHarness(opts.Config, opts.ProfileName, targetHarness)
		},
		Build: func(targetHarness string) (*agentquery.Session, error) {
			return buildStandaloneRankerSession(opts, secretCache, pool.RecordExactSecrets, targetHarness)
		},
		OnClose: onClose,
	})
	return pool
}

func buildStandaloneRankerSession(
	opts StandaloneRankerOptions,
	secretCache *SecretCache,
	onExactSecrets func([]string),
	targetHarness string,
) (*agentquery.Session, error) {
	if opts.Config == nil {
		return nil, errors.New("config not loaded")
	}
	h := ResolveProfileHarness(opts.Config, opts.ProfileName, targetHarness)
	d, ok := harness.Lookup(h)
	if !ok || !d.EligibleForProfile(opts.ProfileName) {
		return nil, fmt.Errorf("assistant search unavailable for %s", cmp.Or(h, strings.TrimSpace(targetHarness), "assistant"))
	}
	if _, hasProf := opts.Config.Contexts[opts.ProfileName]; !hasProf {
		return nil, fmt.Errorf("unknown profile %q", opts.ProfileName)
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
		return nil, choiceErr
	}
	if choice.Value != "" {
		rankerCfg = overlayConfigGateway(rankerCfg, opts.ProfileName, h, choice.Value)
		profileCtx = rankerCfg.Contexts[opts.ProfileName]
	}

	ambientEnv := ambientProfileScopedEnv(opts.ProfileName)
	sbCfg := resolveProfileSandboxPolicy(rankerCfg, opts.ProfileName)
	gwHost, gwPort := resolveGatewayEndpoint(profileCtx, h)
	spawner := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		Config:             rankerCfg,
		ConfigDir:          opts.ConfigDir,
		ProfileName:        opts.ProfileName,
		Context:            profileCtx,
		HomeDir:            opts.HomeDir,
		ProjectRoot:        opts.CWD,
		SandboxConfig:      sbCfg,
		Sandbox:            sandbox.NewSandbox(),
		LookPath:           lookPath,
		GatewayHost:        gwHost,
		GatewayPort:        gwPort,
		ResolvedProfileEnv: scopedPreResolvedEnv(opts.ProfileName, ambientEnv),
		SecretCache:        secretCache,
		OnExactSecrets:     onExactSecrets,
	})
	stores, _ := ProfileConversationStores(rankerCfg, opts.ProfileName, profileCtx, opts.HomeDir)
	sess := agentquery.NewSession(agentquery.SessionConfig{
		Role:           agentquery.RoleConversationRanker,
		Harness:        h,
		ProfileName:    opts.ProfileName,
		Config:         rankerCfg,
		Stores:         stores,
		ScratchBaseDir: HeadlessQueryBaseDir(opts.HomeDir),
		Spawner:        spawner,
	})
	if sess == nil {
		return nil, fmt.Errorf("assistant search unavailable for %s", h)
	}
	return sess, nil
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

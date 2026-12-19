package conversation

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

const defaultMaxMetaFilesScanned = 2000

// Catalog holds an immutable set of registered Provider adapters.
type Catalog struct {
	providers map[string]Provider
	order     []string
}

// NewCatalog returns an immutable Catalog containing the supplied providers.
// Later providers with the same Name replace earlier ones. Nil providers or
// providers with an empty Name are ignored.
func NewCatalog(providers ...Provider) *Catalog {
	c := &Catalog{
		providers: make(map[string]Provider, len(providers)),
		order:     make([]string, 0, len(providers)),
	}
	for _, p := range providers {
		if p == nil {
			continue
		}
		name := strings.TrimSpace(p.Name())
		if name == "" {
			continue
		}
		if _, exists := c.providers[name]; !exists {
			c.order = append(c.order, name)
		}
		c.providers[name] = p
	}
	slices.Sort(c.order)
	return c
}

// DefaultCatalog returns the built-in Catalog with all compiled-in harness
// providers.
func DefaultCatalog() *Catalog {
	return NewCatalog(
		claudeProvider{},
		agyProvider{},
		opencodeProvider{},
		piProvider{},
		ompProvider{},
		codexProvider{},
		geminiProvider{},
		aiderProvider{},
	)
}

// List fans out concurrently across registered ListProvider adapters present in
// req.Stores, deduplicates and sorts results deterministically, and returns
// merged diagnostics.
func (c *Catalog) List(ctx context.Context, req ListRequest) ListResult {
	res := ListResult{
		Sessions: []Session{},
	}
	if len(req.Skipped) > 0 {
		res.SkippedProviders = maps.Clone(req.Skipped)
	}
	if c == nil || (ctx != nil && ctx.Err() != nil) {
		return res
	}
	if ctx == nil {
		ctx = context.Background()
	}

	maxSessions := req.MaxSessions
	if maxSessions <= 0 {
		maxSessions = DefaultMaxSessions
	}
	maxRaw := req.MaxRawCandidates
	if maxRaw <= 0 {
		maxRaw = DefaultMaxRawCandidates
	}

	wsFilter := req.WorkspaceFilter
	if wsFilter == nil {
		wsFilter = defaultWorkspaceFilter
	}

	type job struct {
		name  string
		lp    ListProvider
		store Store
	}
	var jobs []job
	for _, name := range c.order {
		store, ok := req.Stores[name]
		if !ok {
			continue
		}
		lp, ok := c.providers[name].(ListProvider)
		if !ok {
			continue
		}
		jobs = append(jobs, job{name: name, lp: lp, store: store})
	}
	if len(jobs) == 0 {
		return res
	}

	type outcome struct {
		name   string
		result ProviderListResult
		err    error
	}
	outcomes := make([]outcome, len(jobs))
	opts := ProviderListOptions{
		MaxSessions:      maxSessions,
		MaxRawCandidates: maxRaw,
		ExactSecrets:     req.ExactSecrets,
		WorkspaceFilter:  wsFilter,
	}

	var wg sync.WaitGroup
	wg.Add(len(jobs))
	for i, j := range jobs {
		go func(idx int, j job) {
			defer wg.Done()
			r, err := j.lp.List(ctx, j.store, opts)
			outcomes[idx] = outcome{name: j.name, result: r, err: err}
		}(i, j)
	}
	wg.Wait()

	res.ScannedProviders = len(jobs)
	dedup := make(map[string]Session)
	var warnings map[string]string
	addWarning := func(name, msg string) {
		msg = strings.TrimSpace(SanitizeControlChars(msg))
		if msg == "" {
			return
		}
		if warnings == nil {
			warnings = make(map[string]string)
		}
		if prev := warnings[name]; prev != "" {
			warnings[name] = prev + "; " + msg
		} else {
			warnings[name] = msg
		}
	}

	for _, out := range outcomes {
		res.ScannedRecords += out.result.ScannedRecords
		if out.result.Truncated {
			res.Truncated = true
		}
		for _, w := range out.result.Warnings {
			addWarning(out.name, w)
		}
		if out.err != nil {
			addWarning(out.name, out.err.Error())
		}
		for _, s := range out.result.Sessions {
			if s.Harness == "" {
				s.Harness = out.name
			}
			if !IsValidSessionID(s.SessionID) {
				continue
			}
			key := s.Harness + "\x00" + s.SessionID
			if prev, exists := dedup[key]; exists && !preferSession(s, prev) {
				continue
			}
			dedup[key] = s
		}
	}

	merged := make([]Session, 0, len(dedup))
	for _, s := range dedup {
		merged = append(merged, s)
	}
	slices.SortFunc(merged, func(a, b Session) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Harness, b.Harness); c != 0 {
			return c
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})
	if len(merged) > maxSessions {
		merged = merged[:maxSessions]
		res.Truncated = true
	}
	res.Sessions = merged
	if len(warnings) > 0 {
		res.Warnings = warnings
	}
	return res
}

// ReadTurns delegates turn extraction for id to the named provider.
func (c *Catalog) ReadTurns(ctx context.Context, harness string, store Store, id string, opts ReadOptions) ([]Turn, error) {
	if c == nil {
		return nil, fmt.Errorf("conversation: nil catalog")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !IsValidSessionID(id) {
		return nil, fmt.Errorf("conversation: invalid session id")
	}
	p, ok := c.providers[strings.TrimSpace(harness)]
	if !ok {
		return nil, fmt.Errorf("conversation: unknown provider %q", harness)
	}
	if opts.MaxInputBytes <= 0 {
		opts.MaxInputBytes = DefaultMaxInputBytes
	}
	return p.ReadTurns(ctx, store, id, opts)
}

// LookupMeta delegates ID-targeted metadata enrichment to the named MetaProvider
// without applying ghost or trivial-ping filtering.
func (c *Catalog) LookupMeta(ctx context.Context, harness string, store Store, ids map[string]struct{}, opts MetaOptions) (map[string]SessionMeta, int, error) {
	if c == nil {
		return nil, 0, fmt.Errorf("conversation: nil catalog")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	if len(ids) == 0 {
		return map[string]SessionMeta{}, 0, nil
	}
	p, ok := c.providers[strings.TrimSpace(harness)]
	if !ok {
		return nil, 0, fmt.Errorf("conversation: unknown provider %q", harness)
	}
	mp, ok := p.(MetaProvider)
	if !ok {
		return nil, 0, fmt.Errorf("conversation: provider %q does not implement MetaProvider", harness)
	}
	validIDs := make(map[string]struct{}, len(ids))
	for id := range ids {
		if IsValidSessionID(id) {
			validIDs[id] = struct{}{}
		}
	}
	if len(validIDs) == 0 {
		return map[string]SessionMeta{}, 0, nil
	}
	if opts.MaxFilesScanned <= 0 {
		opts.MaxFilesScanned = defaultMaxMetaFilesScanned
	}
	return mp.LookupMeta(ctx, store, validIDs, opts)
}

func defaultWorkspaceFilter(workspace string) bool {
	return workspace != "" && filepath.IsAbs(workspace) && filepath.Clean(workspace) == workspace
}

// preferSession reports whether candidate should replace existing on a
// (Harness, SessionID) deduplication collision.
func preferSession(candidate, existing Session) bool {
	if c := candidate.UpdatedAt.Compare(existing.UpdatedAt); c != 0 {
		return c > 0
	}
	if candidate.ExplicitTitle != existing.ExplicitTitle {
		return candidate.ExplicitTitle
	}
	return sessionRichness(candidate) > sessionRichness(existing)
}

func sessionRichness(s Session) int {
	score := 0
	if s.Title != "" {
		score++
	}
	if s.FirstUserSnippet != "" {
		score++
	}
	if s.LastTurnSnippet != "" {
		score++
	}
	if s.Workspace != "" {
		score++
	}
	if s.SearchBody != "" {
		score++
	}
	return score
}

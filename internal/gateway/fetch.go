package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/gatewaypreset"
)

// Discovery limits.
const (
	// DefaultFetchTimeout bounds an explicit sync and a launch with no
	// cached catalogue to fall back on.
	DefaultFetchTimeout = 10 * time.Second
	// RefreshFetchTimeout bounds a launch-time refresh that can fall
	// back on an existing cache.
	RefreshFetchTimeout = 5 * time.Second
	// MaxModelsResponseBytes caps how much of a /v1/models response is
	// read.
	MaxModelsResponseBytes = 4 << 20
	// MaxNormalizedModels caps the catalogue size.
	MaxNormalizedModels = 1000

	maxIDBytes       = 256
	maxDisplayBytes  = 256
	maxProviderBytes = 128
)

// Fetch auth classification. Other non-200 statuses are not these sentinels.
var (
	ErrUnauthorized = errors.New("gateway: unauthorized")
	ErrForbidden    = errors.New("gateway: forbidden")
)

// NormalizeBaseURL trims trailing slashes and one trailing /v1 so
// endpoints are built the same way whatever the user typed.
func NormalizeBaseURL(raw string) string {
	return config.NormalizeGatewayBaseURL(raw)
}

// FetchModels lists the gateway's LLM models: GET ep.ModelsURL()
// ?limit=1000, sending token as ep.Header says (no auth header when
// token is empty).
// Redirects to another host or from https to http are refused, so the
// token only ever goes where base_url says, even with a caller-supplied
// client. The result is deduplicated, sanitized and sorted by ID.
func FetchModels(ctx context.Context, client *http.Client, ep EndpointSpec, token string) ([]Model, error) {
	if ep.Switch != nil {
		return nil, errors.New("a provider-switch gateway has no model endpoint")
	}
	c := http.Client{}
	if client != nil {
		c = *client
	}
	c.CheckRedirect = checkRedirect

	endpoint := ep.ModelsURL() + "?limit=1000"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("building request for %s: %w", endpoint, err)
	}
	switch {
	case token == "" || ep.Keyless:
	case ep.Header == gatewaypreset.HeaderXAPIKey:
		req.Header.Set("x-api-key", token)
	default:
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if ep.API == gatewaypreset.APIAnthropicMessages {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("%s returned HTTP %d", endpoint, resp.StatusCode)
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			return nil, fmt.Errorf("%w: %w", err, ErrUnauthorized)
		case http.StatusForbidden:
			return nil, fmt.Errorf("%w: %w", err, ErrForbidden)
		default:
			return nil, err
		}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxModelsResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", endpoint, err)
	}
	if len(body) > MaxModelsResponseBytes {
		return nil, fmt.Errorf("%s response exceeds %d MiB", endpoint, MaxModelsResponseBytes>>20)
	}
	return parseModels(body)
}

// checkRedirect keeps a redirect on the original host and scheme
// family: no other host, no https -> http downgrade.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("gateway: stopped after 10 redirects")
	}
	first := via[0].URL
	if req.URL.Host != first.Host {
		return fmt.Errorf("gateway: refusing redirect from %s to another host (%s)", first.Host, req.URL.Host)
	}
	if first.Scheme == "https" && req.URL.Scheme != "https" {
		return fmt.Errorf("gateway: refusing redirect from https to %s", req.URL.Scheme)
	}
	return nil
}

// parseModels accepts {"data": [...]} or a bare array, keeps enabled LLM
// entries, and projects each onto Model. Every other field (including
// any upstream credential a gateway returns) is dropped.
func parseModels(body []byte) ([]Model, error) {
	var entries []map[string]any
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &entries); err != nil {
			return nil, fmt.Errorf("parsing model list: %w", err)
		}
	} else {
		var wrapped struct {
			Data []map[string]any `json:"data"`
		}
		if err := json.Unmarshal(trimmed, &wrapped); err != nil {
			return nil, fmt.Errorf("parsing model list: %w", err)
		}
		entries = wrapped.Data
	}

	seen := map[string]bool{}
	var models []Model
	for _, e := range entries {
		if t, ok := e["model_type"].(string); ok && t != "llm" {
			continue
		}
		if enabled, ok := e["is_enabled"].(bool); ok && !enabled {
			continue
		}
		id := Sanitize(firstString(e, "slug", "id", "remote_model"))
		if id == "" || len(id) > maxIDBytes || seen[id] {
			continue
		}
		seen[id] = true
		normID := normalizeModelID(id)
		reasoning, reasoningKnown := parseReasoning(e)
		if !reasoningKnown {
			reasoning = inferReasoning(normID)
		}
		supportsImages, imagesKnown := parseSupportsImages(e)
		if !imagesKnown {
			supportsImages = inferSupportsImages(normID)
		}
		adaptiveThinking, adaptiveKnown := parseAdaptiveThinking(e)
		if !adaptiveKnown && reasoning {
			adaptiveThinking = inferAdaptiveThinking(normID)
		}
		if !reasoning {
			adaptiveThinking = false
		}
		rejectsTemp, tempKnown := parseRejectsTemperature(e)
		if !tempKnown {
			rejectsTemp = inferRejectsTemperature(normID)
		}
		models = append(models, Model{
			ID:                 id,
			DisplayName:        truncate(Sanitize(cmp.Or(firstString(e, "name", "display_name"), id)), maxDisplayBytes),
			Provider:           truncate(Sanitize(firstString(e, "provider", "owned_by")), maxProviderBytes),
			ContextWindow:      firstInt(e, "max_context_tokens", "context_window", "context_length", "max_input_tokens"),
			MaxOutputTokens:    firstInt(e, "max_output_tokens", "max_tokens"),
			Cost:               parseCost(e),
			Reasoning:          reasoning,
			SupportsImages:     supportsImages,
			AdaptiveThinking:   adaptiveThinking,
			RejectsTemperature: rejectsTemp,
		})
	}
	slices.SortFunc(models, func(a, b Model) int { return strings.Compare(a.ID, b.ID) })
	if len(models) > MaxNormalizedModels {
		models = models[:MaxNormalizedModels]
	}
	return models, nil
}

func firstString(e map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := e[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// firstInt returns the first positive, finite, in-range number under keys.
// Non-positive, non-finite, or overflowing values are skipped so a zero
// placeholder does not mask a later populated key.
func firstInt(e map[string]any, keys ...string) int {
	for _, k := range keys {
		if f, ok := e[k].(float64); ok && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 1 && f <= math.MaxInt32 {
			return int(f)
		}
	}
	return 0
}

// parseCost extracts optional input/output (and optional cache read/write)
// per-million-token USD pricing from common gateway /v1/models shapes:
//   - OpenRouter: pricing.{prompt,completion,input_cache_read,input_cache_write}, USD/token
//   - LiteLLM: input_cost_per_token + output_cost_per_token (top-level or
//     under model_info) + optional cache_read/creation_input_token_cost, USD/token
//   - models.dev / Pi / OpenCode: cost.{input,output,cache_read,cache_write}, USD/Mtok
//
// Missing, non-finite, or negative input/output values (such as OpenRouter's
// "-1" dynamic-pricing sentinel) return nil. Optional cache rates that are
// missing, negative, or overflow after scaling are clamped to 0.
func parseCost(e map[string]any) *ModelCost {
	if p, ok := e["pricing"].(map[string]any); ok {
		in, okIn := firstNonNegFloat(p, "prompt", "input")
		out, okOut := firstNonNegFloat(p, "completion", "output")
		if okIn && okOut {
			cacheRead, _ := firstNonNegFloat(p, "input_cache_read", "cache_read")
			cacheWrite, _ := firstNonNegFloat(p, "input_cache_write", "cache_write")
			return newModelCost(in*1e6, out*1e6, cacheRead*1e6, cacheWrite*1e6)
		}
	}
	info, _ := e["model_info"].(map[string]any)
	if in, okIn := firstNonNegFloat(e, "input_cost_per_token"); okIn {
		if out, okOut := firstNonNegFloat(e, "output_cost_per_token"); okOut {
			cacheRead, cacheWrite := litellmCacheCosts(e, info)
			return newModelCost(in*1e6, out*1e6, cacheRead*1e6, cacheWrite*1e6)
		}
	}
	if info != nil {
		if in, okIn := firstNonNegFloat(info, "input_cost_per_token"); okIn {
			if out, okOut := firstNonNegFloat(info, "output_cost_per_token"); okOut {
				cacheRead, cacheWrite := litellmCacheCosts(e, info)
				return newModelCost(in*1e6, out*1e6, cacheRead*1e6, cacheWrite*1e6)
			}
		}
	}
	if c, ok := e["cost"].(map[string]any); ok {
		in, okIn := firstNonNegFloat(c, "input")
		out, okOut := firstNonNegFloat(c, "output")
		if okIn && okOut {
			cacheRead, _ := firstNonNegFloat(c, "cache_read", "cacheRead")
			cacheWrite, _ := firstNonNegFloat(c, "cache_write", "cacheWrite")
			return newModelCost(in, out, cacheRead, cacheWrite)
		}
	}
	return nil
}

func litellmCacheCosts(e, info map[string]any) (readCost, writeCost float64) {
	readCost, okR := firstNonNegFloat(e, "cache_read_input_token_cost")
	if !okR && info != nil {
		readCost, _ = firstNonNegFloat(info, "cache_read_input_token_cost")
	}
	writeCost, okW := firstNonNegFloat(e, "cache_creation_input_token_cost")
	if !okW && info != nil {
		writeCost, _ = firstNonNegFloat(info, "cache_creation_input_token_cost")
	}
	return readCost, writeCost
}

func newModelCost(inPerMtok, outPerMtok, cacheReadPerMtok, cacheWritePerMtok float64) *ModelCost {
	in := roundPrice(inPerMtok)
	out := roundPrice(outPerMtok)
	if math.IsNaN(in) || math.IsInf(in, 0) || math.IsNaN(out) || math.IsInf(out, 0) {
		return nil
	}
	return &ModelCost{
		InputPerMtok:      in,
		OutputPerMtok:     out,
		CacheReadPerMtok:  sanitizeOptionalPrice(cacheReadPerMtok),
		CacheWritePerMtok: sanitizeOptionalPrice(cacheWritePerMtok),
	}
}

func sanitizeOptionalPrice(v float64) float64 {
	r := roundPrice(v)
	if math.IsNaN(r) || math.IsInf(r, 0) || r < 0 {
		return 0
	}
	return r
}

func roundPrice(v float64) float64 {
	r := math.Round(v*1e4) / 1e4
	if r == 0 {
		return 0
	}
	return r
}

func firstBool(m map[string]any, keys ...string) (bool, bool) {
	for _, k := range keys {
		if b, ok := m[k].(bool); ok {
			return b, true
		}
	}
	return false, false
}

func boolOrSupported(v any) (bool, bool) {
	if b, ok := v.(bool); ok {
		return b, true
	}
	if obj, ok := v.(map[string]any); ok {
		if b, ok := obj["supported"].(bool); ok {
			return b, true
		}
	}
	return false, false
}

// stringSliceContainsAny checks whether raw is a []any containing at least one
// string element, and whether any element (lowercased) is in targets.
func stringSliceContainsAny(raw any, targets ...string) (matched bool, known bool) {
	items, ok := raw.([]any)
	if !ok {
		return false, false
	}
	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			continue
		}
		known = true
		lower := strings.ToLower(s)
		if slices.Contains(targets, lower) {
			matched = true
		}
	}
	return matched, known
}

// parseReasoning extracts explicit reasoning/thinking support from /v1/models
// metadata in strict top-to-bottom precedence order.
func parseReasoning(e map[string]any) (bool, bool) {
	if b, ok := firstBool(e, "reasoning", "supports_reasoning", "supports_thinking", "thinking", "extended_thinking"); ok {
		return b, true
	}
	if info, ok := e["model_info"].(map[string]any); ok {
		if b, ok := info["supports_reasoning"].(bool); ok {
			return b, true
		}
	}
	if caps, ok := e["capabilities"].(map[string]any); ok {
		if raw, exists := caps["reasoning"]; exists {
			if b, ok := boolOrSupported(raw); ok {
				return b, true
			}
		}
		if raw, exists := caps["thinking"]; exists {
			if b, ok := parseAnthropicThinkingCapability(raw); ok {
				return b, true
			}
		}
	}
	if matched, known := stringSliceContainsAny(e["supported_parameters"], "reasoning", "include_reasoning", "reasoning_effort"); known {
		return matched, true
	}
	return false, false
}

func parseAnthropicThinkingCapability(raw any) (bool, bool) {
	if b, ok := boolOrSupported(raw); ok {
		return b, true
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return false, false
	}
	types, ok := obj["types"].(map[string]any)
	if !ok {
		return false, false
	}
	sawSupported := false
	for k, v := range types {
		entry, ok := v.(map[string]any)
		if !ok {
			continue
		}
		b, ok := entry["supported"].(bool)
		if !ok {
			continue
		}
		sawSupported = true
		if k != "disabled" && b {
			return true, true
		}
	}
	if sawSupported {
		return false, true
	}
	return false, false
}

// parseSupportsImages extracts explicit vision/image-input support from
// /v1/models metadata in strict top-to-bottom precedence order.
func parseSupportsImages(e map[string]any) (bool, bool) {
	if b, ok := firstBool(e, "supports_vision", "vision", "image_input"); ok {
		return b, true
	}
	if info, ok := e["model_info"].(map[string]any); ok {
		if b, ok := info["supports_vision"].(bool); ok {
			return b, true
		}
	}
	if caps, ok := e["capabilities"].(map[string]any); ok {
		if raw, exists := caps["image_input"]; exists {
			if b, ok := boolOrSupported(raw); ok {
				return b, true
			}
		}
	}
	if arch, ok := e["architecture"].(map[string]any); ok {
		if matched, known := stringSliceContainsAny(arch["input_modalities"], "image"); known {
			return matched, true
		}
	}
	if mods, ok := e["modalities"].(map[string]any); ok {
		if matched, known := stringSliceContainsAny(mods["input"], "image"); known {
			return matched, true
		}
	}
	if matched, known := stringSliceContainsAny(e["input"], "image"); known {
		return matched, true
	}
	return false, false
}

// parseAdaptiveThinking extracts Anthropic's capabilities.thinking.types.adaptive.supported.
func parseAdaptiveThinking(e map[string]any) (bool, bool) {
	caps, ok := e["capabilities"].(map[string]any)
	if !ok {
		return false, false
	}
	thinking, ok := caps["thinking"].(map[string]any)
	if !ok {
		return false, false
	}
	types, ok := thinking["types"].(map[string]any)
	if !ok {
		return false, false
	}
	adaptive, ok := types["adaptive"].(map[string]any)
	if !ok {
		return false, false
	}
	b, ok := adaptive["supported"].(bool)
	return b, ok
}

// parseRejectsTemperature extracts explicit temperature non-support from
// capabilities.temperature.supported.
func parseRejectsTemperature(e map[string]any) (bool, bool) {
	caps, ok := e["capabilities"].(map[string]any)
	if !ok {
		return false, false
	}
	temp, ok := caps["temperature"].(map[string]any)
	if !ok {
		return false, false
	}
	b, ok := temp["supported"].(bool)
	if !ok {
		return false, false
	}
	return !b, true
}

var knownDotPrefixes = []string{
	"us.", "eu.", "ap.", "global.",
	"anthropic.", "openai.", "google.", "deepseek.", "qwen.",
	"moonshot.", "moonshotai.", "zai.", "z-ai.", "meta.",
	"bedrock.", "vertex_ai.",
}

// normalizeModelID lowercases id, strips any provider/path prefix before the
// last '/', and iteratively strips known leading region/vendor dot-prefixes
// from the left so dotted version numbers (e.g. "4.7", "2.5") are preserved.
func normalizeModelID(id string) string {
	s := strings.ToLower(id)
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		s = s[idx+1:]
	}
	for {
		stripped := false
		for _, p := range knownDotPrefixes {
			if rest, ok := strings.CutPrefix(s, p); ok && rest != "" {
				s = rest
				stripped = true
				break
			}
		}
		if !stripped {
			break
		}
	}
	return s
}

// hasTokenPrefix reports whether normID equals prefix or starts with prefix
// followed immediately by a model-ID delimiter ('-', '.', '_', ':', '@').
func hasTokenPrefix(normID, prefix string) bool {
	if normID == prefix {
		return true
	}
	if !strings.HasPrefix(normID, prefix) {
		return false
	}
	switch normID[len(prefix)] {
	case '-', '.', '_', ':', '@':
		return true
	default:
		return false
	}
}

func hasAnyTokenPrefix(normID string, prefixes []string) bool {
	for _, p := range prefixes {
		if hasTokenPrefix(normID, p) {
			return true
		}
	}
	return false
}

var (
	reasoningPrefixes = []string{
		"claude-3-7", "claude-3.7",
		"claude-sonnet-4", "claude-opus-4", "claude-haiku-4-5", "claude-haiku-4.5",
		"claude-haiku-5", "claude-sonnet-5", "claude-opus-5", "claude-fable-5", "claude-mythos",
		"o1", "o3", "o4", "gpt-5", "gpt-6",
		"gemini-2.5", "gemini-2-5", "gemini-3", "gemini-4",
		"deepseek-r1", "deepseek-reasoner", "deepseek-v3.1", "deepseek-v3-1", "deepseek-v3.2", "deepseek-v3-2", "deepseek-v4",
		"qwq", "qwen3", "qwen-3",
		"glm-4.5", "glm-4-5", "glm-4.6", "glm-4-6", "glm-4.7", "glm-4-7", "glm-5",
		"kimi-k2-thinking", "kimi-k2.5", "kimi-k2-5", "kimi-k3",
	}
	imagePrefixes = []string{
		"claude-3", "claude-sonnet-4", "claude-opus-4", "claude-haiku-4",
		"claude-sonnet-5", "claude-opus-5", "claude-haiku-5", "claude-fable-5", "claude-mythos",
		"gpt-4o", "gpt-4.1", "gpt-4.5", "gpt-5", "gpt-6", "o1", "o3", "o4",
		"gemini-1.5", "gemini-1-5", "gemini-2", "gemini-3", "gemini-4",
	}
	imageExcludePrefixes = []string{
		"o1-mini", "o1-preview", "o3-mini",
	}
	adaptiveThinkingPrefixes = []string{
		"claude-opus-4-6", "claude-opus-4.6",
		"claude-opus-4-7", "claude-opus-4.7",
		"claude-opus-4-8", "claude-opus-4.8",
		"claude-sonnet-4-6", "claude-sonnet-4.6",
		"claude-opus-5", "claude-sonnet-5", "claude-haiku-5", "claude-fable-5", "claude-mythos",
	}
	rejectsTemperaturePrefixes = []string{
		"claude-opus-4-7", "claude-opus-4.7",
		"claude-opus-4-8", "claude-opus-4.8",
		"claude-opus-5", "claude-sonnet-5", "claude-haiku-5-5", "claude-haiku-5.5",
	}
)

func inferReasoning(normID string) bool {
	if strings.Contains(normID, "embedding") || strings.Contains(normID, "rerank") {
		return false
	}
	if strings.Contains(normID, "-thinking") {
		return true
	}
	return hasAnyTokenPrefix(normID, reasoningPrefixes)
}

func inferSupportsImages(normID string) bool {
	if hasAnyTokenPrefix(normID, imageExcludePrefixes) {
		return false
	}
	return hasAnyTokenPrefix(normID, imagePrefixes)
}

func inferAdaptiveThinking(normID string) bool {
	return hasAnyTokenPrefix(normID, adaptiveThinkingPrefixes)
}

func inferRejectsTemperature(normID string) bool {
	return hasAnyTokenPrefix(normID, rejectsTemperaturePrefixes)
}

// firstNonNegFloat parses the first finite, non-negative float (JSON
// number or numeric string) under keys.
func firstNonNegFloat(m map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		raw, ok := m[k]
		if !ok {
			continue
		}
		var v float64
		switch t := raw.(type) {
		case float64:
			v = t
		case string:
			parsed, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
			if err != nil {
				continue
			}
			v = parsed
		default:
			continue
		}
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			continue
		}
		return v, true
	}
	return 0, false
}

// Sanitize drops invalid UTF-8 and C0/C1 control characters, which
// would otherwise let a gateway drive the user's terminal.
func Sanitize(s string) string {
	s = strings.ToValidUTF8(s, "")
	return strings.Map(func(r rune) rune {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return -1
		}
		return r
	}, s)
}

// truncate cuts s to at most n bytes on a rune boundary.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

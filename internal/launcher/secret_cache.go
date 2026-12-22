package launcher

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui/yubikey"
)

type secretCacheKey struct {
	modTimeUnixNano int64
	size            int64
	sha256          [32]byte
}

type secretCacheEntry struct {
	key    secretCacheKey
	values map[string][]byte
}

// SecretCache holds decrypted secret stores bound to one active profile for the
// lifetime of an interactive TUI or launch/sessionhost supervision run so
// repeated queries, restarts (ValidateRestart -> requestRestart), and hot
// reloads never double-decrypt unchanged stores.
//
// ResetForProfile zeroes and clears all cached byte buffers, increments the
// monotonic generation counter so stale in-flight decrypts are discarded, and
// rebinds the cache to profile without closing it. Close is terminal: it zeroes
// all cached bytes, increments generation, and disables further cache hits.
type SecretCache struct {
	mu                  sync.Mutex
	profile             string
	generation          uint64
	closed              bool
	interactivePrompted bool
	entries             map[string]secretCacheEntry
	decrypt             func(ctx context.Context, path string) (map[string]string, error)
}

type sessionSecretCache = SecretCache

// NewSecretCache returns an open profile-scoped SecretCache bound to profile.
func NewSecretCache(profile string) *SecretCache {
	return &SecretCache{
		profile: strings.TrimSpace(profile),
		entries: make(map[string]secretCacheEntry),
	}
}

// Profile returns the profile name this cache is currently bound to.
func (c *SecretCache) Profile() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.profile
}

// InteractivePrompted reports whether an interactive hardware prompt overlay
// was displayed for the active profile generation. Returns false on a nil cache.
func (c *SecretCache) InteractivePrompted() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.interactivePrompted
}

// MarkInteractivePrompted records that an interactive hardware prompt overlay
// was displayed for the active profile generation. It is a no-op on a nil or
// already-closed cache.
func (c *SecretCache) MarkInteractivePrompted() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.interactivePrompted = true
}

func (c *SecretCache) clearEntriesLocked() {
	for _, entry := range c.entries {
		secrets.ClearMapValues(entry.values)
	}
	clear(c.entries)
}

// ResetForProfile zeroes and clears all cached secret byte slices, increments
// generation so in-flight decrypts from the prior generation are discarded, and
// rebinds the cache to profile while keeping it open. ResetForProfile is a
// no-op on a nil or already-closed cache.
func (c *SecretCache) ResetForProfile(profile string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.clearEntriesLocked()
	c.interactivePrompted = false
	c.generation++
	c.profile = strings.TrimSpace(profile)
}

// Close zeroes all cached secret byte slices, increments generation, and
// disables cache hits permanently. Subsequent Loader calls bypass the cache.
func (c *SecretCache) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	c.interactivePrompted = false
	c.generation++
	c.clearEntriesLocked()
}

// Loader returns a StoreLoader bound to ctx and (if interactive is true) in/out
// for initial TTY YubiKey prompting. Headless callers pass interactive=false.
func (c *SecretCache) Loader(ctx context.Context, interactive bool, in io.Reader, out io.Writer) StoreLoader {
	return func(path string) (map[string]string, error) {
		if loadSecretStore != nil {
			return loadSecretStore(path)
		}
		cleanPath := filepath.Clean(path)
		key, statErr := statAndHashRegularFile(cleanPath)
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return nil, statErr
		}

		var gen uint64
		if c != nil {
			c.mu.Lock()
			gen = c.generation
			if !c.closed && statErr == nil {
				if entry, ok := c.entries[cleanPath]; ok && entry.key == key {
					hit := make(map[string]string, len(entry.values))
					for k, v := range entry.values {
						hit[k] = string(v)
					}
					c.mu.Unlock()
					return hit, nil
				}
			}
			c.mu.Unlock()
		}

		loaded, prompted, decErr := c.decryptPath(ctx, cleanPath, interactive, in, out)
		if decErr != nil {
			return nil, decErr
		}

		if c != nil {
			var byteVals map[string][]byte
			if statErr == nil {
				byteVals = make(map[string][]byte, len(loaded))
				for k, v := range loaded {
					byteVals[k] = []byte(v)
				}
			}
			c.mu.Lock()
			if !c.closed && c.generation == gen {
				if prompted {
					c.interactivePrompted = true
				}
				if statErr == nil {
					if prev, existed := c.entries[cleanPath]; existed {
						secrets.ClearMapValues(prev.values)
					}
					c.entries[cleanPath] = secretCacheEntry{key: key, values: byteVals}
				}
			} else if byteVals != nil {
				secrets.ClearMapValues(byteVals)
			}
			c.mu.Unlock()
		}

		return maps.Clone(loaded), nil
	}
}

func (c *SecretCache) decryptPath(ctx context.Context, path string, interactive bool, in io.Reader, out io.Writer) (map[string]string, bool, error) {
	if c != nil && c.decrypt != nil {
		loaded, err := c.decrypt(ctx, path)
		return loaded, false, err
	}
	if ui, ok := secrets.ClientUIFromContext(ctx); ok {
		loaded, err := secrets.LoadSecretsMapWithUI(path, ui)
		return loaded, false, err
	}
	if interactive && yubikey.IsInteractiveTerminal(in, out) {
		return yubikey.RunDecryptWithIOResult(ctx, in, out, path)
	}
	loaded, err := secrets.LoadSecretsMapWithUI(path, secrets.NonTTYClientUI())
	return loaded, false, err
}

func statAndHashRegularFile(path string) (secretCacheKey, error) {
	_, info, sum, err := secrets.ReadRegularStoreFile(path)
	if err != nil {
		return secretCacheKey{}, err
	}
	return secretCacheKey{
		modTimeUnixNano: info.ModTime().UnixNano(),
		size:            info.Size(),
		sha256:          sum,
	}, nil
}

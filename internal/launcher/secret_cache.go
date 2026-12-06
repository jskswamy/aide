package launcher

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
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

// sessionSecretCache holds decrypted secret stores for the lifetime of an
// interactive launch/sessionhost supervision run so restarts (ValidateRestart ->
// requestRestart) and hot reloads never double-decrypt unchanged stores. Calling
// Close zeroes all cached byte buffers and disables further cache hits.
type sessionSecretCache struct {
	mu      sync.Mutex
	closed  bool
	entries map[string]secretCacheEntry
	decrypt func(ctx context.Context, path string) (map[string]string, error)
}

func newSessionSecretCache() *sessionSecretCache {
	return &sessionSecretCache{
		entries: make(map[string]secretCacheEntry),
	}
}

// Close zeroes all cached secret byte slices and disables cache hits. Subsequent
// Loader calls bypass the cache directly.
func (c *sessionSecretCache) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	for _, entry := range c.entries {
		secrets.ClearMapValues(entry.values)
	}
	clear(c.entries)
}

// Loader returns a StoreLoader bound to ctx and (if interactive is true) in/out
// for initial TTY YubiKey prompting. Headless callers pass interactive=false.
func (c *sessionSecretCache) Loader(ctx context.Context, interactive bool, in io.Reader, out io.Writer) StoreLoader {
	return func(path string) (map[string]string, error) {
		if loadSecretStore != nil {
			return loadSecretStore(path)
		}
		cleanPath := filepath.Clean(path)
		key, statErr := statAndHashRegularFile(cleanPath)
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return nil, statErr
		}

		if c != nil && statErr == nil {
			c.mu.Lock()
			if !c.closed {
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

		loaded, decErr := c.decryptPath(ctx, cleanPath, interactive, in, out)
		if decErr != nil {
			return nil, decErr
		}

		if c != nil && statErr == nil {
			byteVals := make(map[string][]byte, len(loaded))
			for k, v := range loaded {
				byteVals[k] = []byte(v)
			}
			c.mu.Lock()
			if !c.closed {
				if prev, existed := c.entries[cleanPath]; existed {
					secrets.ClearMapValues(prev.values)
				}
				c.entries[cleanPath] = secretCacheEntry{key: key, values: byteVals}
			} else {
				secrets.ClearMapValues(byteVals)
			}
			c.mu.Unlock()
		}

		return maps.Clone(loaded), nil
	}
}

func (c *sessionSecretCache) decryptPath(ctx context.Context, path string, interactive bool, in io.Reader, out io.Writer) (map[string]string, error) {
	if c != nil && c.decrypt != nil {
		return c.decrypt(ctx, path)
	}
	if ui, ok := secrets.ClientUIFromContext(ctx); ok {
		return secrets.LoadSecretsMapWithUI(path, ui)
	}
	if interactive && yubikey.IsInteractiveTerminal(in, out) {
		return yubikey.RunDecryptWithIO(ctx, in, out, path)
	}
	return secrets.LoadSecretsMapWithUI(path, secrets.NonTTYClientUI())
}

func statAndHashRegularFile(path string) (secretCacheKey, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return secretCacheKey{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return secretCacheKey{}, fmt.Errorf("secret store %q must not be a symlink", path)
	}
	if !info.Mode().IsRegular() {
		return secretCacheKey{}, fmt.Errorf("secret store %q must be a regular file", path)
	}
	data, err := os.ReadFile(path) // #nosec G304 -- verified regular non-symlink secret store
	if err != nil {
		return secretCacheKey{}, err
	}
	return secretCacheKey{
		modTimeUnixNano: info.ModTime().UnixNano(),
		size:            info.Size(),
		sha256:          sha256.Sum256(data),
	}, nil
}

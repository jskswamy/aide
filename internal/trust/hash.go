package trust

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
)

// HashBuilder accumulates length-prefixed fields into a SHA-256 digest.
// Length prefixing makes the encoding injective: values that differ only in
// where their internal separators fall cannot collide. Callers in the
// User-Approval bounded context (trust, consent, evidence digests) and session
// change sets build their keys through HashBuilder so version tags and field
// framing are owned in one place.
type HashBuilder struct {
	h hash.Hash
}

// NewHashBuilder starts a HashBuilder and writes the version tag as the first
// framed segment. Distinct version tags guarantee distinct namespaces: a
// "trust-v1" digest cannot match a "consent-v1" digest of the same fields.
func NewHashBuilder(version string) *HashBuilder {
	b := &HashBuilder{h: sha256.New()}
	b.h.Write([]byte(version))
	b.h.Write([]byte("\n"))
	return b
}

// Field writes a length-prefixed UTF-8 field and returns b for chaining.
func (b *HashBuilder) Field(s string) *HashBuilder {
	fmt.Fprintf(b.h, "%d:", len(s))
	b.h.Write([]byte(s))
	return b
}

// Bytes writes a length-prefixed byte slice. Bytes and Field share an
// encoding so callers can mix them freely.
func (b *HashBuilder) Bytes(p []byte) *HashBuilder {
	fmt.Fprintf(b.h, "%d:", len(p))
	b.h.Write(p)
	return b
}

// HexSum returns the lowercase hex SHA-256 of the accumulated input.
func (b *HashBuilder) HexSum() string {
	return hex.EncodeToString(b.h.Sum(nil))
}

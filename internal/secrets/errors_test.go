package secrets

import (
	"errors"
	"testing"
)

func TestIsUnpluggedTokenError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"unrelated", errors.New("network timeout"), false},
		{"yubikey-not-found", errors.New("YubiKey not found: please insert token"), true},
		{"no-reader", errors.New("PC/SC: no reader available"), true},
		{"sharing-violation", errors.New("SCardConnect: sharing violation"), true},
		{"cryptotokenkit", errors.New("CryptoTokenKit session failed"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsUnpluggedTokenError(tc.err); got != tc.want {
				t.Errorf("IsUnpluggedTokenError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestIsPermanentStoreError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"unrelated", errors.New("yubikey not found"), false},
		{"symlink", errors.New("store path must not be a symlink"), true},
		{"mac-mismatch", errors.New("MAC mismatch while verifying file"), true},
		{"decrypt-tree", errors.New("failed to decrypt secrets tree: bad key"), true},
		{"wrong-recipient", errors.New("age: wrong recipient"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsPermanentStoreError(tc.err); got != tc.want {
				t.Errorf("IsPermanentStoreError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

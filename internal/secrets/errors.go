package secrets

import "strings"

var unpluggedTokenPhrases = []string{
	"yubikey not found",
	"no yubikey",
	"insert yubikey",
	"please insert",
	"no matching yubikey",
	"token not found",
	"token is not present",
	"no smart card",
	"no smartcard",
	"smartcard not found",
	"card was removed",
	"card removed",
	"no readers",
	"no reader",
	"pcsc",
	"pc/sc",
	"scard",
	"sharing violation",
	"cryptotokenkit",
}

var permanentStoreErrorPhrases = []string{
	"must not be a symlink",
	"must be a regular file",
	"failed to load encrypted secrets file",
	"mac mismatch",
	"failed to decrypt original mac",
	"failed to decrypt secrets tree",
	"secrets file:",
	"no age identities available",
	"no identity matched",
	"wrong recipient",
}

// IsUnpluggedTokenError reports whether err indicates a missing, removed,
// or transiently unreachable hardware token / smart-card reader.
func IsUnpluggedTokenError(err error) bool {
	if err == nil {
		return false
	}
	return containsAnyLower(err.Error(), unpluggedTokenPhrases)
}

// IsPermanentStoreError reports whether err indicates a permanent secret-store
// failure (such as file validation, MAC mismatch, or wrong recipient) that
// cannot be resolved by interactive hardware-key unlock.
func IsPermanentStoreError(err error) bool {
	if err == nil {
		return false
	}
	return containsAnyLower(err.Error(), permanentStoreErrorPhrases)
}

func containsAnyLower(msg string, phrases []string) bool {
	s := strings.ToLower(msg)
	for _, needle := range phrases {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

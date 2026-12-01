//go:build !unix

package handoff

import "os"

const openReadNonBlockFlags = os.O_RDONLY

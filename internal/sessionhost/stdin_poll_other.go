//go:build !unix

package sessionhost

import (
	"context"
	"os"
)

func pollStdinReady(ctx context.Context, _ *os.File) bool {
	return ctx.Err() == nil
}

//go:build !js

package debugsock

import (
	"context"
	"time"
)

// Options configures a debugsock Runtime adapter.
type Options struct {
	// Timeout bounds individual DOM/readiness waits (defaults to 30s).
	Timeout time.Duration
	// ReloadReconnect optionally reconnects the EvalClient after ReloadPage.
	ReloadReconnect func(ctx context.Context) (EvalClient, error)
}

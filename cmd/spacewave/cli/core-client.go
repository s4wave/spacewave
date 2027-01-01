//go:build !js

package spacewave_cli

import (
	"context"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/sirupsen/logrus"
)

// coreClientRetry is the longest wait before a background task reconnects to
// core.
const coreClientRetry = 30 * time.Second

// runWithCoreClient calls run with an SDK client of core until ctx ends. A
// Dist core plugin that restarts ends the client's connection for good, and so
// ends run. It runs again on a client of the new core, after a backoff that
// starts over once a run outlasted the longest wait. The name names run in the
// log.
func runWithCoreClient(
	ctx context.Context,
	le *logrus.Entry,
	name string,
	invoker srpc.Invoker,
	run func(ctx context.Context, client *sdkClient) error,
) {
	delay := time.Second
	for {
		// Run on a client of the current core until it ends.
		started := time.Now()
		err := func() error {
			client, err := buildSDKClientFromInvoker(ctx, invoker)
			if err != nil {
				return err
			}
			defer client.close()
			return run(ctx, client)
		}()
		if ctx.Err() != nil {
			return
		}

		// Reconnect after a backoff.
		if time.Since(started) > coreClientRetry {
			delay = time.Second
		}
		le.WithError(err).Warn(name + " ended, reconnecting to core")
		select {
		case <-ctx.Done():
			return
		//gostyle:timer backoff
		case <-time.After(delay):
		}
		delay = min(delay*2, coreClientRetry)
	}
}

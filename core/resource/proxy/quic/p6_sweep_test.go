//go:build !js && !wasip1

package proxy_quic

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestListenerCloseConcurrentWithPendingDialsNoPanic(t *testing.T) {
	for range 10 {
		lis, err := Listen("127.0.0.1:0", nil)
		if err != nil {
			t.Fatal(err)
		}
		addr := lis.Addr().String()
		pid := lis.PeerID().String()

		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				dialCtx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
				defer cancel()
				conn, derr := Dial(dialCtx, addr, pid)
				if derr == nil && conn != nil {
					_ = conn.Close()
				}
			}()
		}
		// Close while dials are completing TLS handshake and opening streams.
		time.Sleep(5 * time.Millisecond)
		_ = lis.Close()
		wg.Wait()
	}
}

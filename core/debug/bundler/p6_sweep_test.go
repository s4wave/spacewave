package bundler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
)

func TestStartViteLockedHonorsContextCancellation(t *testing.T) {
	b := NewBundler(logrus.NewEntry(logrus.New()), t.TempDir(), t.TempDir(), t.TempDir())
	defer b.Close()

	// Cancel immediately before starting; startViteLocked must return
	// context.Canceled instead of waiting for runVite to fail or block.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	done := make(chan error, 1)
	go func() {
		_, err := b.ensureVite(ctx)
		done <- err
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ensureVite returned %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ensureVite/startViteLocked ignored canceled context and blocked")
	}
}

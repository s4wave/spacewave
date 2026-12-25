package resource_root

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	resource_cdn "github.com/s4wave/spacewave/core/resource/cdn"
	"github.com/s4wave/spacewave/core/session"
	"github.com/sirupsen/logrus"
)

func TestRootServerCloseBeforeStateAtomUse(t *testing.T) {
	// Configure a server and close it before any state-atom access.
	var builds atomic.Int32
	server := newCloseTestServer(t)
	server.stateAtomStoreIndexBuilder = func(context.Context) (*session.StateAtomStoreIndex, func(), error) {
		builds.Add(1)
		return session.NewStateAtomStoreIndex(nil), func() {}, nil
	}

	// Verify closed servers reject lazy state-atom use.
	server.Close()
	if builds.Load() != 0 {
		t.Fatalf("state atom store built after close: %d builds", builds.Load())
	}
	if _, err := server.getStateAtomStoreIndex(context.Background()); err == nil {
		t.Fatal("state atom store use succeeded after close")
	}
}

func TestRootServerCloseReleasesStateAtomAndCDN(t *testing.T) {
	// Configure state-atom and CDN resources for release tracking.
	var releases atomic.Int32
	server := newCloseTestServer(t)
	server.stateAtomStoreIndexBuilder = func(context.Context) (*session.StateAtomStoreIndex, func(), error) {
		return session.NewStateAtomStoreIndex(nil), func() {
			releases.Add(1)
		}, nil
	}

	// Materialize both resources before closing.
	if _, err := server.getStateAtomStoreIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := server.cdnRegistry.Lookup(""); err != nil {
		t.Fatalf("create CDN instance: %v", err)
	}

	// Close twice and verify each lifecycle release occurs once.
	server.Close()
	server.Close()

	// Verify root shutdown releases each retained resource exactly once.
	if releases.Load() != 1 {
		t.Fatalf("state atom reference releases = %d, want 1", releases.Load())
	}
	if server.stateAtomStoreIndex != nil || server.releaseStateAtomStoreIndex != nil {
		t.Fatal("state atom handle remained cached after close")
	}
	if _, err := server.cdnRegistry.Lookup(""); !errors.Is(err, resource_cdn.ErrRegistryClosed) {
		t.Fatalf("CDN lookup after close error = %v, want %v", err, resource_cdn.ErrRegistryClosed)
	}
}

func TestRootServerCloseWaitsForConcurrentStateAtomUse(t *testing.T) {
	// Block state-atom acquisition while close waits for the lock.
	started := make(chan struct{})
	allow := make(chan struct{})
	var releases atomic.Int32
	server := newCloseTestServer(t)
	server.stateAtomStoreIndexBuilder = func(context.Context) (*session.StateAtomStoreIndex, func(), error) {
		close(started)
		<-allow
		return session.NewStateAtomStoreIndex(nil), func() {
			releases.Add(1)
		}, nil
	}

	// Start acquisition and concurrent close operations.
	useDone := make(chan error, 1)
	go func() {
		_, err := server.getStateAtomStoreIndex(context.Background())
		useDone <- err
	}()
	<-started

	// Verify root shutdown waits for the blocked state-atom acquisition.
	closeDone := make(chan struct{})
	go func() {
		server.Close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
		t.Fatal("root close returned while state atom acquisition was blocked")
	case <-time.After(25 * time.Millisecond):
	}

	// Release acquisition and await close completion.
	close(allow)
	if err := <-useDone; err != nil {
		t.Fatalf("state atom use: %v", err)
	}
	select {
	case <-closeDone:
	case <-time.After(time.Second):
		t.Fatal("root close did not complete after state atom acquisition")
	}
	if releases.Load() != 1 {
		t.Fatalf("state atom reference releases = %d, want 1", releases.Load())
	}
}

// TestRootServerStateAtomWaitsEnd checks that a caller that waits for the state
// atom store leaves with its own context, and that Close cancels the caller
// that is opening the store.
func TestRootServerStateAtomWaitsEnd(t *testing.T) {
	// Open a store that never resolves.
	server := newCloseTestServer(t)
	started := make(chan struct{}, 2)
	abandon := make(chan struct{})
	defer close(abandon)
	server.stateAtomStoreIndexBuilder = func(ctx context.Context) (*session.StateAtomStoreIndex, func(), error) {
		started <- struct{}{}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-abandon:
			return nil, nil, errors.New("abandoned by the test")
		}
	}
	opening := make(chan error, 1)
	go func() {
		_, err := server.getStateAtomStoreIndex(context.Background())
		opening <- err
	}()
	<-started

	// A second caller leaves when its call ends.
	callCtx, callCancel := context.WithCancel(context.Background())
	waiting := make(chan error, 1)
	go func() {
		_, err := server.getStateAtomStoreIndex(callCtx)
		waiting <- err
	}()
	callCancel()
	select {
	case err := <-waiting:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled caller returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a canceled caller still waits for the store")
	}

	// Close cancels the caller that is opening the store.
	closed := make(chan struct{})
	go func() {
		server.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("close still waits for the store")
	}
	if err := <-opening; !errors.Is(err, errServerClosed) {
		t.Fatalf("caller during close returned %v", err)
	}
}

func newCloseTestServer(t *testing.T) *CoreRootServer {
	t.Helper()
	le := logrus.New().WithField("test", t.Name())
	return &CoreRootServer{
		le:          le,
		cdnRegistry: resource_cdn.NewRegistry(le, nil),
	}
}

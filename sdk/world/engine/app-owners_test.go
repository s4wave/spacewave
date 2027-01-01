//go:build !js

package sdk_world_engine_test

import (
	"context"
	"errors"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	resource "github.com/s4wave/spacewave/resource"
	resource_client "github.com/s4wave/spacewave/resource/client"
	resource_server "github.com/s4wave/spacewave/resource/server"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	sdk_world_engine "github.com/s4wave/spacewave/sdk/world/engine"
)

// heldEngine counts what the clients of a World hold open on its engine.
type heldEngine struct {
	world.Engine
	// feeds is the number of open change feeds.
	feeds atomic.Int64
	// snapshots is the number of open read transactions.
	snapshots atomic.Int64
}

// WatchIndexedChanges counts the feed while it is open.
func (e *heldEngine) WatchIndexedChanges(ctx context.Context, after uint64, interest *world.ChangeInterest, cb func(uint64, *world.ChangeSet) error) error {
	e.feeds.Add(1)
	defer e.feeds.Add(-1)
	return world.WatchInterestedChanges(ctx, e.Engine, after, interest, cb)
}

// NewTransaction counts a read transaction until it is discarded.
func (e *heldEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil || write {
		return tx, err
	}
	e.snapshots.Add(1)
	return &heldTx{Tx: tx, engine: e}, nil
}

// heldTx is a read transaction of a heldEngine.
type heldTx struct {
	world.Tx
	engine    *heldEngine
	discarded atomic.Bool
}

// Discard ends the count.
func (t *heldTx) Discard() {
	if !t.discarded.Swap(true) {
		t.engine.snapshots.Add(-1)
	}
	t.Tx.Discard()
}

// app is one client application of a World, on a transport of its own.
type app struct {
	*sdk_world_engine.SDKEngine
	// conn is the client end of the transport.
	conn net.Conn
}

// dialApp connects an application to the World that mux serves.
func dialApp(ctx context.Context, t *testing.T, mux srpc.Mux) *app {
	// Serve one end of a pipe.
	t.Helper()
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() { _ = clientConn.Close() })
	serverMux, err := srpc.NewMuxedConn(serverConn, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srpc.NewServer(mux).AcceptMuxedConn(ctx, serverMux) }()

	// Open the World engine at the root of the other end.
	clientMux, err := srpc.NewMuxedConn(clientConn, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	client, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClient(srpc.NewClientWithMuxedConn(clientMux)))
	if err != nil {
		t.Fatal(err)
	}
	engine, err := sdk_world_engine.NewSDKEngine(client, client.AccessRootResource())
	if err != nil {
		t.Fatal(err)
	}
	return &app{SDKEngine: engine, conn: clientConn}
}

// subscription follows one object of an app's World: its change feed, and the
// object's value.
type subscription struct {
	// seqnos receives the World revision of each change, and values each value.
	seqnos chan uint64
	values chan string
	// withdraw ends the subscription, and ended receives both watches' errors.
	withdraw context.CancelFunc
	ended    chan error
}

// subscribe follows key from after, the last World revision the app has seen.
func (a *app) subscribe(ctx context.Context, t *testing.T, key string, after uint64) *subscription {
	// Follow the change feed.
	t.Helper()
	interest, err := world.NewNamedInterest([]string{key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	sub := &subscription{seqnos: make(chan uint64, 64), values: make(chan string, 64), withdraw: cancel, ended: make(chan error, 2)}
	go func() {
		sub.ended <- a.WatchIndexedChanges(ctx, after, interest, func(seqno uint64, _ *world.ChangeSet) error {
			sub.seqnos <- seqno
			return nil
		})
	}()

	// Follow the value.
	go func() {
		sub.ended <- s4wave_world.WatchWorldObject(ctx, world.NewEngineWorldState(a, false), key,
			func(ctx context.Context, obj world.ObjectState) (*block_mock.Example, error) {
				return s4wave_world.ReadWorldBlock[block_mock.Example](ctx, obj)
			},
			func(state *block_mock.Example, _ bool) error {
				sub.values <- state.GetMsg()
				return nil
			})
	}()
	return sub
}

// waitEnded waits for both watches to end with an error.
func (s *subscription) waitEnded(t *testing.T) {
	t.Helper()
	for range 2 {
		select {
		case err := <-s.ended:
			if err == nil {
				t.Fatal("a watch ended without an error")
			}
		case <-time.After(20 * time.Second):
			t.Fatal("a watch did not end")
		}
	}
}

// receive returns the next value of ch.
func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(20 * time.Second):
		t.Fatal("no value")
		panic("unreachable")
	}
}

// TestAppsWithdrawIndependently runs two applications on one World. The first
// ends its subscription, its snapshot and its transport at different times,
// and returns after changes, while the second keeps reading. Both must read
// every value, and the World must hold only what is still open.
func TestAppsWithdrawIndependently(t *testing.T) {
	// Serve a World whose open feeds and read transactions are counted.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	defer tb.Release()
	held := &heldEngine{Engine: tb.Engine}
	root := resource_world.NewMount(tb.Logger, tb.Bus, nil).NewEngineResource(held, nil)
	defer root.Close()
	mux := srpc.NewMux()
	if err := resource_server.NewResourceServer(root.GetMux(), "").Register(mux); err != nil {
		t.Fatal(err)
	}
	expectHeld := func(when string, feeds, snapshots int64) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for held.feeds.Load() != feeds || held.snapshots.Load() != snapshots {
			if time.Now().After(deadline) {
				t.Fatalf("%s: %d feeds and %d snapshots open, want %d and %d", when, held.feeds.Load(), held.snapshots.Load(), feeds, snapshots)
			}
			time.Sleep(time.Millisecond)
		}
	}
	read := func(ws world.WorldState) string {
		t.Helper()
		obj, err := world.MustGetObject(ctx, ws, "doc")
		defer world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
		state, err := s4wave_world.ReadWorldBlock[block_mock.Example](ctx, obj)
		if err != nil {
			t.Fatal(err)
		}
		return state.GetMsg()
	}

	// Subscribe both applications, and take a snapshot in the first. Each
	// subscription holds the app's own feed and the value's wait.
	putWatched(ctx, t, tb.Engine, "doc", "v1")
	start, err := tb.Engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first, second := dialApp(ctx, t, mux), dialApp(ctx, t, mux)
	firstSub, secondSub := first.subscribe(ctx, t, "doc", start), second.subscribe(ctx, t, "doc", start)
	snapshot, err := first.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	expectValue := func(sub *subscription, want string) {
		t.Helper()
		if got := receive(t, sub.values); got != want {
			t.Fatalf("read %q, want %q", got, want)
		}
	}
	expectValue(firstSub, "v1")
	expectValue(secondSub, "v1")
	expectHeld("both subscribed", 4, 1)

	// Both see a change, and neither is woken by another object.
	putWatched(ctx, t, tb.Engine, "doc", "v2")
	expectValue(firstSub, "v2")
	expectValue(secondSub, "v2")
	seen := receive(t, firstSub.seqnos)
	putWatched(ctx, t, tb.Engine, "other", "x")

	// End the first application's subscription. Its snapshot still reads the
	// World it was opened on, and the second application still follows.
	firstSub.withdraw()
	firstSub.waitEnded(t)
	expectHeld("first subscription ended", 2, 1)
	putWatched(ctx, t, tb.Engine, "doc", "v3")
	expectValue(secondSub, "v3")
	if got := read(snapshot); got != "v1" {
		t.Fatalf("the snapshot read %q, want v1", got)
	}

	// Subscribe again on the same transport, then lose the transport. The
	// watches report it although the application did not stop them.
	firstSub = first.subscribe(ctx, t, "doc", seen)
	expectValue(firstSub, "v3")
	seen = receive(t, firstSub.seqnos)
	expectHeld("first subscribed again", 4, 1)
	_ = first.conn.Close()
	firstSub.waitEnded(t)
	expectHeld("first transport lost", 2, 0)

	// Change the World twice while the first application is away.
	putWatched(ctx, t, tb.Engine, "doc", "v4")
	expectValue(secondSub, "v4")
	putWatched(ctx, t, tb.Engine, "doc", "v5")
	expectValue(secondSub, "v5")

	// Reconnect it from the last change it saw.
	first = dialApp(ctx, t, mux)
	firstSub = first.subscribe(ctx, t, "doc", seen)
	expectValue(firstSub, "v5")
	expectHeld("first reconnected", 4, 0)
	latest, err := tb.Engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := receive(t, firstSub.seqnos); got != latest {
		t.Fatalf("the feed resumed at %d, want %d", got, latest)
	}

	// Withdraw everything. No watch saw a value or a change twice.
	firstSub.withdraw()
	firstSub.waitEnded(t)
	expectHeld("only the second left", 2, 0)
	secondSub.withdraw()
	secondSub.waitEnded(t)
	expectHeld("all withdrawn", 0, 0)
	var seqnos []uint64
	for len(secondSub.seqnos) != 0 {
		seqnos = append(seqnos, <-secondSub.seqnos)
	}
	if !slices.IsSorted(seqnos) || len(slices.Compact(slices.Clone(seqnos))) != 4 || len(seqnos) != 4 {
		t.Fatalf("the second feed saw changes at %v, want 4 in order", seqnos)
	}
	if n := len(firstSub.values) + len(firstSub.seqnos) + len(secondSub.values); n != 0 {
		t.Fatalf("%d values or changes were delivered twice", n)
	}
	obj, _, err := snapshot.GetObject(ctx, "doc")
	world.ReleaseObjectState(obj)
	if err == nil || errors.Is(err, world.ErrObjectNotFound) {
		t.Fatalf("a snapshot of the lost transport read the World: %v", err)
	}
}

package block_store_ftps

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net/textproto"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/s4wave/spacewave/db/block/store/s3/s3test"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// TestClient walks the object contract over explicit TLS: parallel writes
// into new directories, whole and range reads, listing, deletes, a PackStore
// round trip, and the netrc credentials.
func TestClient(t *testing.T) {
	ctx := t.Context()
	addr, tlsConf := startTestServer(t)

	// Read the credentials from a netrc file.
	netrc := filepath.Join(t.TempDir(), "netrc")
	conf := "machine other login x password y\nmachine 127.0.0.1 login user password pass\n"
	if err := os.WriteFile(netrc, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	logins, err := ReadNetrc(netrc, "127.0.0.1")
	if err != nil || len(logins) != 1 || logins[0] != (Login{User: "user", Password: "pass"}) {
		t.Fatalf("netrc = %v, %v; want the 127.0.0.1 entry", len(logins), err)
	}
	client := NewClient(Config{Addr: addr, Logins: logins, TLSConfig: tlsConf, MaxSessions: 4})
	t.Cleanup(client.Close)

	// Write eight objects in parallel into directories that do not exist.
	eg, egCtx := errgroup.WithContext(ctx)
	for i := range 8 {
		eg.Go(func() error {
			data := bytes.Repeat([]byte{byte('a' + i)}, 1000+i)
			return client.PutObject(egCtx, "b", "d/"+strconv.Itoa(i%2)+"/o"+strconv.Itoa(i), data, "")
		})
	}
	if err := eg.Wait(); err != nil {
		t.Fatal(err)
	}

	// Replace one object and read it whole.
	if err := client.PutObject(ctx, "b", "d/0/o0", []byte("0123456789"), ""); err != nil {
		t.Fatal(err)
	}
	body, err := client.GetObject(ctx, "b", "d/0/o0")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(body)
	_ = body.Close()
	if string(data) != "0123456789" {
		t.Fatalf("object = %q; want the replacement", data)
	}

	// Read ranges inside, across and past the end, on one connection after
	// another.
	for _, tc := range []struct {
		off  int64
		n    int
		want string
	}{{2, 3, "234"}, {7, 10, "789"}, {12, 4, ""}, {0, 1, "0"}} {
		got, err := client.GetObjectRange(ctx, "b", "d/0/o0", tc.off, tc.n)
		if err != nil || string(got) != tc.want {
			t.Fatalf("range %d+%d = %q, %v; want %q", tc.off, tc.n, got, err, tc.want)
		}
	}

	// Report a missing object as not found.
	if _, err := client.GetObjectRange(ctx, "b", "d/0/missing", 0, 4); !errors.Is(err, block_store_s3.ErrNotFound) {
		t.Fatalf("missing range = %v; want ErrNotFound", err)
	}

	// List a key prefix and a directory, then delete and list again.
	var keys []string
	list := func(prefix string) []string {
		keys = keys[:0]
		err := client.ListObjects(ctx, "b", prefix, func(key string, _ int64) error {
			keys = append(keys, key)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return keys
	}
	if got := list("d/1/"); !slices.Equal(got, []string{"d/1/o1", "d/1/o3", "d/1/o5", "d/1/o7"}) {
		t.Fatalf("list d/1/ = %v", got)
	}
	if got := list("d/0/o"); len(got) != 4 || got[0] != "d/0/o0" {
		t.Fatalf("list d/0/o = %v", got)
	}
	if err := client.DeleteObject(ctx, "b", "d/1/o1"); err != nil {
		t.Fatal(err)
	}
	if err := client.DeleteObject(ctx, "b", "d/1/o1"); err != nil {
		t.Fatalf("delete missing = %v; want nil", err)
	}
	if got := list("d/"); len(got) != 7 || got[0] != "d/0/o0" || got[4] != "d/1/o3" {
		t.Fatalf("list d/ = %v", got)
	}
	if got := list("none/"); len(got) != 0 {
		t.Fatalf("list none/ = %v; want nothing", got)
	}

	// Write a block through a PackStore and read it from a fresh one.
	le := logrus.NewEntry(logrus.New())
	opts := &block_store_s3.PackStoreOptions{KeepPacks: true}
	writer := block_store_s3.NewPackStore(le, client, "b", "packs/", opts)
	t.Cleanup(writer.Close)
	ref, _, err := writer.PutBlock(ctx, []byte("block"), nil)
	if err != nil {
		t.Fatal(err)
	}
	reader := block_store_s3.NewPackStore(le, client, "b", "packs/", opts)
	t.Cleanup(reader.Close)
	stored, err := reader.GetStoredBlock(ctx, ref)
	if err != nil || stored == nil || string(stored.Data) != "block" {
		t.Fatalf("stored = %v, %v; want the block", stored, err)
	}
}

// TestClientPool spreads sessions over two logins capped at three sessions
// each, spares included, against a server that ends the session of every
// download closed before its end. It checks that range reads that spend
// sessions return the right bytes, that no login exceeds its cap, that a
// spare keeps the next read from waiting on a dial, and that a range reaching
// the end of the object keeps its session and dials nothing.
func TestClientPool(t *testing.T) {
	ctx := t.Context()
	addr, tlsConf, srv := startCountingServer(t)

	// Read two logins of the host from the netrc file.
	netrc := filepath.Join(t.TempDir(), "netrc")
	conf := "machine 127.0.0.1 login user1 password pass\nmachine other login x password y\nmachine 127.0.0.1 login user2 password pass\n"
	if err := os.WriteFile(netrc, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	logins, err := ReadNetrc(netrc, "127.0.0.1")
	if err != nil || len(logins) != 2 || logins[0].User != "user1" || logins[1].User != "user2" {
		t.Fatalf("logins = %v, %v; want user1 and user2 in file order", logins, err)
	}
	srv.mtx.Lock()
	srv.spendPartial = true
	srv.mtx.Unlock()

	// Write objects and read ranges of them from many goroutines.
	client := NewClient(Config{Addr: addr, Logins: logins, TLSConfig: tlsConf, ConnsPerLogin: 3, MaxSessions: 5})
	t.Cleanup(client.Close)
	if client.Conns() != 4 {
		t.Fatalf("conns = %d; want two slots on each login", client.Conns())
	}
	for i := range 6 {
		if err := client.PutObject(ctx, "b", "o"+strconv.Itoa(i), bytes.Repeat([]byte{byte('a' + i)}, 5000), ""); err != nil {
			t.Fatal(err)
		}
	}
	eg, egCtx := errgroup.WithContext(ctx)
	for g := range 8 {
		eg.Go(func() error {
			for n := range 6 {
				i := (g + n) % 6
				got, err := client.GetObjectRange(egCtx, "b", "o"+strconv.Itoa(i), 100, 50)
				if err != nil || !bytes.Equal(got, bytes.Repeat([]byte{byte('a' + i)}, 50)) {
					return errors.Errorf("range of o%d = %d bytes, %v", i, len(got), err)
				}
			}
			return nil
		})
	}
	if err := eg.Wait(); err != nil {
		t.Fatal(err)
	}
	srv.mtx.Lock()
	peaks := []int{srv.peak["user1"], srv.peak["user2"]}
	used := []int{srv.logins["user1"], srv.logins["user2"]}
	totalPeak := srv.totalPeak
	srv.mtx.Unlock()
	if totalPeak > 5 {
		t.Fatalf("peak %d sessions from the client; want at most 5", totalPeak)
	}
	for i, peak := range peaks {
		if peak > 3 || used[i] == 0 {
			t.Fatalf("login %d: peak %d sessions, %d logins; want use within the cap of 3", i+1, peak, used[i])
		}
	}

	// Reads to the end of the object keep the session and dial no spare.
	one := NewClient(Config{Addr: addr, Logins: logins[:1], TLSConfig: tlsConf, MaxSessions: 2})
	t.Cleanup(one.Close)
	if err := one.PutObject(ctx, "b", "tail", []byte("0123456789"), ""); err != nil {
		t.Fatal(err)
	}
	before := srvLogins(srv, "user1")
	for range 3 {
		if got, err := one.GetObjectRange(ctx, "b", "tail", 6, 20); err != nil || string(got) != "6789" {
			t.Fatalf("tail = %q, %v", got, err)
		}
	}
	if n := srvLogins(srv, "user1") - before; n > 1 {
		t.Fatalf("tail reads logged in %d times; want at most the pool's first session", n)
	}

	// Check the spare session and the refill flood against held reads.
	checkSpareHidesDial(t, ctx, srv, one)
	checkRefillFlood(t, ctx, srv, addr, tlsConf, logins)
}

// checkSpareHidesDial checks that the spare dialed during a spending read
// hides the dial of the next one: while each read is held inside the server,
// a spare session is greeted, so the next read finds its session ready. The
// server holds each read until the test releases it, so the order of events
// is checked, not their speed.
func checkSpareHidesDial(t *testing.T, ctx context.Context, srv *testServer, one *Client) {
	t.Helper()

	// Store an object longer than the ranges, so each read ends early.
	if err := one.PutObject(ctx, "b", "big", bytes.Repeat([]byte{'x'}, 5000), ""); err != nil {
		t.Fatal(err)
	}

	// Count greetings and hold each download in the server until released.
	greeted := make(chan struct{}, 64)
	downloads := make(chan string)
	step := make(chan struct{})
	var endSteps sync.Once
	srv.setHooks(
		func() { greeted <- struct{}{} },
		func(name string) {
			downloads <- name
			<-step
		},
	)
	t.Cleanup(func() {
		srv.setHooks(nil, nil)
		endSteps.Do(func() { close(step) })
	})
	one.Close()

	// Read four ranges one after another, each held in the server.
	seen := 0
	for i := range 4 {
		// Start a read that does not reach the end of the object.
		done := make(chan error, 1)
		go func() {
			got, err := one.GetObjectRange(ctx, "b", "big", 10, 20)
			if err == nil && len(got) != 20 {
				err = errors.Errorf("range = %d bytes", len(got))
			}
			done <- err
		}()

		// With the read held in the server, wait for the spare to be greeted.
		// The first read also dialed its own session.
		awaitRecv(t, ctx, downloads, "read "+strconv.Itoa(i)+" to reach the server")
		for seen < i+2 {
			awaitRecv(t, ctx, greeted, "the spare session of read "+strconv.Itoa(i)+" to be greeted")
			seen++
		}

		// Release the read and wait for it to finish, and for the logout of
		// the session it spent: its token frees only then, and the next
		// read dials its spare only while a token is free.
		step <- struct{}{}
		if err := awaitRecv(t, ctx, done, "read "+strconv.Itoa(i)+" to finish"); err != nil {
			t.Fatal(err)
		}
		one.quits.Wait()
	}
}

// checkRefillFlood checks that refills flooding the pool hold at most all but
// two slots, so an interactive read, and a refill an interactive reader
// raised, each take a slot at once while the queue of refills ahead of them
// waits. The server holds every refill read, so a read that waited for the
// queue could not finish, and the pool's counts show that no refill was
// admitted ahead of the two reads.
func checkRefillFlood(t *testing.T, ctx context.Context, srv *testServer, addr string, tlsConf *tls.Config, logins []Login) {
	t.Helper()

	// Hold every download of the flood object in the server.
	holding := make(chan struct{}, 64)
	holdFlood := make(chan struct{})
	var releaseFlood sync.Once
	srv.setHooks(nil, func(name string) {
		if strings.HasSuffix(name, "/flood") {
			holding <- struct{}{}
			<-holdFlood
		}
	})
	t.Cleanup(func() { srv.setHooks(nil, nil) })

	// Open a pool of five slots, which leaves refills three.
	five := NewClient(Config{Addr: addr, Logins: logins, TLSConfig: tlsConf, ConnsPerLogin: 4, MaxSessions: 6})
	t.Cleanup(five.Close)
	if five.Conns() != 5 {
		t.Fatalf("conns = %d; want 5", five.Conns())
	}
	for _, key := range []string{"big", "flood"} {
		if err := five.PutObject(ctx, "b", key, bytes.Repeat([]byte{'y'}, 5000), ""); err != nil {
			t.Fatal(err)
		}
	}

	// Flood the pool with twenty refill readers, counting the reads they finish.
	floodCtx, stopFlood := context.WithCancel(block.WithReadClass(ctx, block.ReadRefill))
	var flood errgroup.Group
	var floodDone atomic.Int64
	for range 20 {
		flood.Go(func() error {
			for floodCtx.Err() == nil {
				if _, err := five.GetObjectRange(floodCtx, "b", "flood", 10, 20); err == nil {
					floodDone.Add(1)
				}
			}
			return nil
		})
	}
	t.Cleanup(func() {
		stopFlood()
		releaseFlood.Do(func() { close(holdFlood) })
		_ = flood.Wait()
	})

	// Wait until three refills are held in the server and the other
	// seventeen wait for a slot: the pool lets refills hold at most three.
	for range 3 {
		awaitRecv(t, ctx, holding, "a refill read to reach the server")
	}
	awaitState(t, ctx, "three refills held and seventeen queued", func() bool {
		held, queued := five.pool.Held()
		if held > 3 {
			t.Fatalf("refills hold %d slots; want at most 3", held)
		}
		return held == 3 && queued == 17
	})
	checkFlood := func(what string) {
		t.Helper()
		if n := floodDone.Load(); n != 0 {
			t.Fatalf("%s: %d refills finished first; want none ahead of it", what, n)
		}
		if held, queued := five.pool.Held(); held != 3 || queued != 17 {
			t.Fatalf("%s: refills hold %d slots with %d queued; want 3 and 17", what, held, queued)
		}
	}

	// An interactive read finishes while every refill is still held.
	if got, err := five.GetObjectRange(ctx, "b", "big", 10, 20); err != nil || len(got) != 20 {
		t.Fatalf("interactive range = %d bytes, %v", len(got), err)
	}
	checkFlood("interactive read")

	// Queue a refill behind the flood and raise it once it waits.
	raised := make(chan struct{})
	raisedDone := make(chan error, 1)
	go func() {
		got, err := five.GetObjectRange(block.WithRaise(floodCtx, raised), "b", "big", 10, 20)
		if err == nil && len(got) != 20 {
			err = errors.Errorf("range = %d bytes", len(got))
		}
		raisedDone <- err
	}()
	awaitState(t, ctx, "the refill to queue behind the flood", func() bool {
		_, queued := five.pool.Held()
		return queued == 18
	})
	close(raised)

	// The raised refill finishes with every flood read still held: it left
	// the refill queue for a free slot.
	if err := awaitRecv(t, ctx, raisedDone, "the raised refill to finish"); err != nil {
		t.Fatalf("raised range: %v", err)
	}
	checkFlood("raised refill")

	// Release the flood.
	stopFlood()
	releaseFlood.Do(func() { close(holdFlood) })
	_ = flood.Wait()
}

// awaitRecv receives from ch, failing the test if ctx ends first. It waits on
// the event itself, so a loaded host only makes it slower.
func awaitRecv[T any](t *testing.T, ctx context.Context, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-ctx.Done():
		t.Fatalf("test ended while waiting for %s", what)
		panic("unreachable")
	}
}

// awaitState yields until cond holds, failing the test if ctx ends first.
func awaitState(t *testing.T, ctx context.Context, what string, cond func() bool) {
	t.Helper()
	for !cond() {
		if ctx.Err() != nil {
			t.Fatalf("test ended while waiting for %s", what)
		}
		runtime.Gosched()
	}
}

// srvLogins returns the logins the server has seen for user.
func srvLogins(srv *testServer, user string) int {
	srv.mtx.Lock()
	defer srv.mtx.Unlock()
	return srv.logins[user]
}

// TestIsFull recognizes the server's session limit replies at the greeting
// and at the login, and no other login failure.
func TestIsFull(t *testing.T) {
	full := &textproto.Error{Code: 530, Msg: "Sorry, the maximum number of connections (10) for your host are already connected."}
	if !isFull(errors.Wrap(full, "connect")) {
		t.Fatal("a 530 maximum number reply is not full")
	}
	if isFull(&textproto.Error{Code: 530, Msg: "Login incorrect."}) || isFull(errors.New("x")) {
		t.Fatal("a bad login is not full")
	}
}

// TestMoveObject checks the move contract over the server's renames.
func TestMoveObject(t *testing.T) {
	addr, tlsConf := startTestServer(t)
	client := NewClient(Config{Addr: addr, Logins: []Login{{User: "user", Password: "pass"}}, TLSConfig: tlsConf, MaxSessions: 2})
	t.Cleanup(client.Close)
	s3test.CheckMover(t, client, "b")
}

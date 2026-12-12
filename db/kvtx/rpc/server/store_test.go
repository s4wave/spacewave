package kvtx_rpc_server

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_rpc "github.com/s4wave/spacewave/db/kvtx/rpc"
	kvtx_rpc_client "github.com/s4wave/spacewave/db/kvtx/rpc/client"
	"github.com/s4wave/spacewave/db/s4db"
)

func TestTxHandleCloseOpsWaitsForActiveStreams(t *testing.T) {
	// Prepare a transaction handle with observable operations shutdown.
	h := &txHandle{
		active: make(map[uint64]func()),
		idle:   make(chan struct{}),
	}

	// Acquire a transaction operations stream with a cancellation signal.
	released := make(chan struct{})
	_, release, err := h.acquire(func() {
		close(released)
	})
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}

	// Start transaction operations shutdown while the stream remains active.
	closed := make(chan struct{})
	go func() {
		h.closeOps()
		close(closed)
	}()

	// Require transaction shutdown to cancel the active operations stream.
	select {
	case <-released:
	case <-time.After(time.Second):
		t.Fatal("closeOps did not release active stream")
	}

	// Require transaction shutdown to wait for the active stream release.
	select {
	case <-closed:
		t.Fatal("closeOps returned before active stream released")
	default:
	}

	// Allow transaction shutdown to finish by releasing its retained stream.
	release()

	// Require transaction shutdown to finish after the stream release.
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("closeOps did not return after active stream released")
	}

	// Require the closed transaction handle to reject further operations streams.
	_, _, err = h.acquire(nil)
	if !errors.Is(err, kvtx.ErrDiscarded) {
		t.Fatalf("acquire after close error = %v, want %v", err, kvtx.ErrDiscarded)
	}
}

// failingStore injects failures at transaction open, commit, and watch boundaries.
type failingStore struct {
	openErr   error
	commitErr error
	watchErr  error
}

// NewTransaction returns openErr or a failingTx whose Commit returns commitErr.
func (s failingStore) NewTransaction(context.Context, bool) (kvtx.Tx, error) {
	if s.openErr != nil {
		return nil, s.openErr
	}
	return failingTx{commitErr: s.commitErr}, nil
}

// WatchPrefixBounded returns watchErr.
func (s failingStore) WatchPrefixBounded(context.Context, []byte, kvtx.WatchLimits, func([]kvtx.WatchEntry) error) error {
	return s.watchErr
}

// failingTx embeds failedOps and returns commitErr from Commit.
type failingTx struct {
	failedOps
	commitErr error
}

// Commit returns the injected commit failure.
func (t failingTx) Commit(context.Context) error { return t.commitErr }

// Discard is a no-op for the failing test transaction.
func (t failingTx) Discard() {}

func TestStoreSentinelErrorsSurviveRPC(t *testing.T) {
	// Verify wrapped sentinels survive transaction open, commit, and bounded watch.
	cases := []struct {
		name     string
		store    failingStore
		sentinel error
		call     func(context.Context, *kvtx_rpc_client.Store) error
	}{
		{
			name:     "open-invalid-snapshot",
			store:    failingStore{openErr: errors.Join(errors.New("open detail"), kvtx.ErrInvalidSnapshot)},
			sentinel: kvtx.ErrInvalidSnapshot,
			call: func(ctx context.Context, client *kvtx_rpc_client.Store) error {
				_, err := client.NewTransaction(ctx, false)
				return err
			},
		},
		{
			name:     "commit-conflict",
			store:    failingStore{commitErr: errors.Join(errors.New("commit detail"), kvtx.ErrConflict)},
			sentinel: kvtx.ErrConflict,
			call: func(ctx context.Context, client *kvtx_rpc_client.Store) error {
				tx, err := client.NewTransaction(ctx, true)
				if err != nil {
					return err
				}
				defer tx.Discard()
				return tx.Commit(ctx)
			},
		},
		{
			name:     "commit-not-write",
			store:    failingStore{commitErr: errors.Join(errors.New("commit ro detail"), kvtx.ErrNotWrite)},
			sentinel: kvtx.ErrNotWrite,
			call: func(ctx context.Context, client *kvtx_rpc_client.Store) error {
				tx, err := client.NewTransaction(ctx, false)
				if err != nil {
					return err
				}
				defer tx.Discard()
				return tx.Commit(ctx)
			},
		},
		{
			name:     "watch-limit",
			store:    failingStore{watchErr: errors.Join(errors.New("watch detail"), kvtx.ErrWatchLimit)},
			sentinel: kvtx.ErrWatchLimit,
			call: func(ctx context.Context, client *kvtx_rpc_client.Store) error {
				return client.WatchPrefixBounded(ctx, nil, kvtx.WatchLimits{MaxRecords: 1}, func([]kvtx.WatchEntry) error {
					return nil
				})
			},
		},
	}

	// Run each store RPC scenario and check sentinel identity and wrapped text.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Register the failing store on an in-memory SRPC server pipe.
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			mux := srpc.NewMux()
			if err := kvtx_rpc.SRPCRegisterKvtx(mux, NewStore(tc.store)); err != nil {
				t.Fatal(err)
			}
			transport := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux)))
			client := kvtx_rpc_client.NewStore(kvtx_rpc.NewSRPCKvtxClient(transport))

			// Execute the store operation and require the sentinel identity.
			err := tc.call(ctx, client)
			if !errors.Is(err, tc.sentinel) {
				t.Fatalf("store error = %v, want %v", err, tc.sentinel)
			}
			if !strings.Contains(err.Error(), "detail") {
				t.Fatalf("store error = %q, want wrapped detail text", err.Error())
			}
		})
	}
}

type transactionTestStream struct {
	ctx       context.Context
	requests  chan *kvtx_rpc.KvtxTransactionRequest
	responses chan *kvtx_rpc.KvtxTransactionResponse
}

func (s *transactionTestStream) Context() context.Context   { return s.ctx }
func (s *transactionTestStream) MsgSend(srpc.Message) error { return errors.New("unexpected MsgSend") }

func (s *transactionTestStream) MsgRecv(srpc.Message) error { return errors.New("unexpected MsgRecv") }
func (s *transactionTestStream) CloseSend() error           { return nil }
func (s *transactionTestStream) Close() error               { return nil }
func (s *transactionTestStream) Send(resp *kvtx_rpc.KvtxTransactionResponse) error {
	s.responses <- resp
	return nil
}

func (s *transactionTestStream) SendAndClose(resp *kvtx_rpc.KvtxTransactionResponse) error {
	return s.Send(resp)
}

func (s *transactionTestStream) Recv() (*kvtx_rpc.KvtxTransactionRequest, error) {
	select {
	case req := <-s.requests:
		return req, nil
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}

func (s *transactionTestStream) RecvTo(req *kvtx_rpc.KvtxTransactionRequest) error {
	got, err := s.Recv()
	if err == nil {
		*req = *got
	}
	return err
}

type blockingScanStream struct {
	ctx          context.Context
	request      *kvtx_rpc.KvtxScanPrefixRequest
	sendStarted  chan struct{}
	allowReturn  chan struct{}
	requestTaken bool
}

func (s *blockingScanStream) Context() context.Context { return s.ctx }
func (s *blockingScanStream) MsgSend(srpc.Message) error {
	select {
	case <-s.sendStarted:
	default:
		close(s.sendStarted)
	}
	<-s.ctx.Done()
	<-s.allowReturn
	return s.ctx.Err()
}

func (s *blockingScanStream) MsgRecv(msg srpc.Message) error {
	// Reject repeated scan request reads after the test stream consumes its request.
	if s.requestTaken {
		return io.EOF
	}

	// Copy the initial KV scan request into the RPC message.
	req, ok := msg.(*kvtx_rpc.KvtxScanPrefixRequest)
	if !ok {
		return errors.New("unexpected scan request type")
	}
	*req = *s.request
	s.requestTaken = true
	return nil
}
func (s *blockingScanStream) CloseSend() error { return nil }
func (s *blockingScanStream) Close() error     { return nil }

func TestKvtxTransactionDiscardWaitsForActiveScanPrefix(t *testing.T) {
	// Open and seed the real s4db transaction store.
	db, err := s4db.Open(t.TempDir()+"/kvtx.s4wave", s4db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	// Commit the KV record that the retained scan will read.
	seed, err := db.NewTransaction(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Set(context.Background(), []byte("prefix/key"), []byte("value")); err != nil {
		seed.Discard()
		t.Fatal(err)
	}
	if err := seed.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Start one retained RPC transaction and capture its operations route.
	store := NewStore(db)
	txStream := &transactionTestStream{
		ctx:       context.Background(),
		requests:  make(chan *kvtx_rpc.KvtxTransactionRequest, 2),
		responses: make(chan *kvtx_rpc.KvtxTransactionResponse, 2),
	}
	txDone := make(chan error, 1)
	go func() { txDone <- store.KvtxTransaction(txStream) }()
	txStream.requests <- &kvtx_rpc.KvtxTransactionRequest{
		Body: &kvtx_rpc.KvtxTransactionRequest_Init{Init: &kvtx_rpc.KvtxTransactionInit{}},
	}
	ack := <-txStream.responses
	txID := ack.GetAck().GetTransactionId()
	if txID == "" {
		t.Fatalf("transaction ack = %v, want transaction id", ack)
	}

	// Hold ScanPrefix inside its response send so discard must join it.
	scanCtx, cancelScan := context.WithCancel(context.Background())
	scanStream := &blockingScanStream{
		ctx:         scanCtx,
		request:     &kvtx_rpc.KvtxScanPrefixRequest{Prefix: []byte("prefix/")},
		sendStarted: make(chan struct{}),
		allowReturn: make(chan struct{}),
	}
	invoker, release, err := store.GetKvtxOpsMux(context.Background(), txID, cancelScan)
	if err != nil {
		t.Fatal(err)
	}
	scanDone := make(chan error, 1)
	go func() {
		defer release()
		found, err := invoker.InvokeMethod(kvtx_rpc.SRPCKvtxOpsServiceID, "ScanPrefix", scanStream)
		if !found && err == nil {
			err = errors.New("ScanPrefix method not found")
		}
		scanDone <- err
	}()
	select {
	case <-scanStream.sendStarted:
	case <-time.After(time.Second):
		t.Fatal("ScanPrefix did not start sending the s4db result")
	}

	// Request discard and require cancellation without an early acknowledgement.
	txStream.requests <- &kvtx_rpc.KvtxTransactionRequest{
		Body: &kvtx_rpc.KvtxTransactionRequest_Discard{Discard: true},
	}
	select {
	case <-scanCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("discard did not cancel the active ScanPrefix")
	}
	select {
	case resp := <-txStream.responses:
		t.Fatalf("discard completed before ScanPrefix returned: %v", resp)
	default:
	}

	// Let the scan return, then require discard and the transaction stream to finish.
	close(scanStream.allowReturn)
	select {
	case <-scanDone:
	case <-time.After(time.Second):
		t.Fatal("ScanPrefix did not return after cancellation")
	}
	select {
	case resp := <-txStream.responses:
		if !resp.GetComplete().GetDiscarded() {
			t.Fatalf("transaction response = %v, want discarded", resp)
		}
	case <-time.After(time.Second):
		t.Fatal("discard did not complete after ScanPrefix returned")
	}
	select {
	case err := <-txDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("KvtxTransaction did not return")
	}
}

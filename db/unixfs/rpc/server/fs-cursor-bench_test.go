package unixfs_rpc_server

import (
	"context"
	"strconv"
	"testing"

	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	unixfs_rpc "github.com/s4wave/spacewave/db/unixfs/rpc"
)

// benchClientStream is a cursor client event stream that reports its handle.
type benchClientStream struct {
	unixfs_rpc.SRPCFSCursorService_FSCursorClientStream
	ctx context.Context
	// init receives the client handle.
	init chan uint64
}

// Context returns the stream context.
func (s *benchClientStream) Context() context.Context { return s.ctx }

// Send reports the init message and discards changes.
func (s *benchClientStream) Send(resp *unixfs_rpc.FSCursorClientResponse) error {
	if init := resp.GetInit(); init != nil {
		s.init <- init.GetClientHandleId()
	}
	return nil
}

// BenchmarkLookupRelease measures one client looking up and releasing a path
// while other clients of the service are connected and idle.
func BenchmarkLookupRelease(b *testing.B) {
	for _, idle := range []int{0, 8, 64} {
		b.Run("idle="+strconv.Itoa(idle), func(b *testing.B) {
			// Serve a small tree and connect the clients.
			root, err := unixfs_iofs.NewFSCursor(testMapFS())
			if err != nil {
				b.Fatal(err)
			}
			svc := NewFSCursorService(root)
			ctx, cancel := context.WithCancel(b.Context())
			defer cancel()
			var client uint64
			for range idle + 1 {
				strm := &benchClientStream{ctx: ctx, init: make(chan uint64, 1)}
				go func() { _ = svc.FSCursorClient(&unixfs_rpc.FSCursorClientRequest{}, strm) }()
				client = <-strm.init
			}

			// Resolve the root's operations once.
			ops, err := svc.GetCursorOps(ctx, &unixfs_rpc.GetCursorOpsRequest{CursorHandleId: 1})
			if err != nil {
				b.Fatal(err)
			}

			// Look the directory up and release it.
			b.ReportAllocs()
			for b.Loop() {
				resp, err := svc.OpsLookup(ctx, &unixfs_rpc.OpsLookupRequest{
					OpsHandleId: ops.GetOpsHandleId(), CursorHandleId: 1, ClientHandleId: client, Name: "d",
				})
				if err == nil {
					err = resp.GetUnixfsError().ToGoError()
				}
				if err != nil {
					b.Fatal(err)
				}
				if _, err := svc.ReleaseFSCursor(ctx, &unixfs_rpc.ReleaseFSCursorRequest{
					CursorHandleId: resp.GetCursorHandleId(), ClientHandleId: client,
				}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// _ is a type assertion.
var _ unixfs_rpc.SRPCFSCursorService_FSCursorClientStream = (*benchClientStream)(nil)

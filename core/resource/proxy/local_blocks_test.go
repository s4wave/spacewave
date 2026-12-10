//go:build !js

package proxy

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/core/daemon/localstorage"
	"github.com/s4wave/spacewave/db/block"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/sirupsen/logrus"
)

func TestClientLocalStorageDirectReadAndRemoteFallback(t *testing.T) {
	// Prepare a local state directory with one open writable s4db Volume.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	stateDir := t.TempDir()
	volPath := filepath.Join(stateDir, "state.s4wave")

	writerVol, err := volume_s4db.NewVolume(ctx, le, &volume_s4db.Config{Path: volPath})
	if err != nil {
		t.Fatalf("open writable volume: %v", err)
	}

	// Populate a 1 MiB bundle of 64 KiB content-addressed blocks, then close the
	// in-process writer so the test process can open the file through ReadOnlyPool
	// (cross-process concurrent writer + reader is verified in volume_s4db).
	const blockSize = 64 * 1024
	const blockCount = 16
	refs := make([]*block.BlockRef, 0, blockCount)
	payloads := make([][]byte, 0, blockCount)
	for i := range blockCount {
		data := bytes.Repeat([]byte{byte(i + 1)}, blockSize)
		ref, _, putErr := writerVol.PutBlock(ctx, data, nil)
		if putErr != nil {
			_ = writerVol.Close()
			t.Fatalf("put block %d: %v", i, putErr)
		}
		refs = append(refs, ref)
		payloads = append(payloads, data)
	}
	if err := writerVol.Close(); err != nil {
		t.Fatalf("close writer volume: %v", err)
	}

	// Serve LocalStorageService on a short Unix socket under /tmp to stay within
	// macOS/Linux sun_path limits.
	sockDir, err := os.MkdirTemp("/tmp", "swp-*")
	if err != nil {
		t.Fatalf("mkdirtemp sock dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "d.sock")
	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer func() { _ = lis.Close() }()

	mux := srpc.NewMux()
	localAllowed := atomic.Bool{}
	localAllowed.Store(true)
	srvHandler := localstorage.NewServer(stateDir, func(context.Context) bool {
		return localAllowed.Load()
	})
	if err := localstorage.SRPCRegisterLocalStorageService(mux, srvHandler); err != nil {
		t.Fatalf("register localstorage: %v", err)
	}
	srv := srpc.NewServer(mux)
	go func() {
		for {
			nc, acceptErr := lis.Accept()
			if acceptErr != nil {
				return
			}
			mc, muxErr := srpc.NewMuxedConn(nc, false, nil)
			if muxErr != nil {
				_ = nc.Close()
				continue
			}
			go func() { _ = srv.AcceptMuxedConn(ctx, mc) }()
		}
	}()

	// Attach a proxy Client to the local Unix socket and verify s4db_ro activation.
	client := NewClient(le)
	defer func() {
		client.Disconnect()
		_ = client.CloseLocalPool()
	}()
	target, err := ParseRuntimeTarget(sockPath)
	if err != nil {
		t.Fatalf("parse target: %v", err)
	}
	if err := client.Attach(ctx, target); err != nil {
		t.Fatalf("attach local target: %v", err)
	}
	if got := client.ReadPlane(); got != ReadPlaneS4DBRO {
		t.Fatalf("ReadPlane() = %q, want %q", got, ReadPlaneS4DBRO)
	}

	// Read all 1 MiB of blocks (cold s4db.ReadOnly) and confirm zero SRPC fallback calls.
	var srpcCalls atomic.Int32
	start := time.Now()
	for i, ref := range refs {
		got, err := client.ReadBlock(ctx, ref, func(context.Context, *block.BlockRef) ([]byte, error) {
			srpcCalls.Add(1)
			return payloads[i], nil
		})
		if err != nil {
			t.Fatalf("ReadBlock %d: %v", i, err)
		}
		if !bytes.Equal(got, payloads[i]) {
			t.Fatalf("ReadBlock %d payload mismatch", i)
		}
	}
	direct1MiB := time.Since(start)
	if srpcCalls.Load() != 0 {
		t.Fatalf("expected 0 SRPC fallback calls on local s4db_ro, got %d", srpcCalls.Load())
	}

	// Measure 16 MiB of content-addressed reads (16 passes over the 1 MiB bundle
	// directly through client.localPool, bypassing RAM BlockCache) vs 256 Unix-socket
	// SRPC round trips.
	localVol := client.LocalVolumes()[0]
	start16 := time.Now()
	for range 16 {
		for _, ref := range refs {
			if _, ok, readErr := client.localPool.ReadBlock(ctx, localVol, ref); readErr != nil || !ok {
				t.Fatalf("localPool ReadBlock: ok=%v err=%v", ok, readErr)
			}
		}
	}
	direct16MiB := time.Since(start16)

	// Time 256 local Unix-socket SRPC round trips (same count as 16 MiB / 64 KiB).
	rpcSvc := localstorage.NewSRPCLocalStorageServiceClient(client.RPC())
	startSRPC := time.Now()
	for range 256 {
		if _, rpcErr := rpcSvc.GetLocalStorageMap(ctx, &localstorage.GetLocalStorageMapRequest{}); rpcErr != nil {
			t.Fatalf("baseline SRPC call: %v", rpcErr)
		}
	}
	srpc256 := time.Since(startSRPC)
	t.Logf("direct s4db.ReadOnly: 1 MiB=%v, 16 MiB (256x64KiB)=%v vs 256 empty Unix SRPC calls=%v (speedup %.1fx)",
		direct1MiB, direct16MiB, srpc256, float64(srpc256)/float64(direct16MiB))

	// Re-attach when server marks connection non-local (e.g., --web-listen) and verify SRPC fallback.
	localAllowed.Store(false)
	remoteClient := NewClient(le)
	defer func() {
		remoteClient.Disconnect()
		_ = remoteClient.CloseLocalPool()
	}()
	if err := remoteClient.Attach(ctx, target); err != nil {
		t.Fatalf("attach non-local target: %v", err)
	}
	if got := remoteClient.ReadPlane(); got != ReadPlaneSRPC {
		t.Fatalf("non-local ReadPlane() = %q, want %q", got, ReadPlaneSRPC)
	}
	if _, err := remoteClient.ReadBlock(ctx, refs[0], func(context.Context, *block.BlockRef) ([]byte, error) {
		srpcCalls.Add(1)
		return payloads[0], nil
	}); err != nil {
		t.Fatalf("ReadBlock SRPC fallback: %v", err)
	}
	if srpcCalls.Load() != 1 {
		t.Fatalf("expected 1 SRPC fallback call on non-local target, got %d", srpcCalls.Load())
	}
}

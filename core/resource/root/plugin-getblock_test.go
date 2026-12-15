package resource_root_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"strconv"
	"sync"
	"testing"

	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	resource "github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	resource_root "github.com/s4wave/spacewave/core/resource/root"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	block_rpc "github.com/s4wave/spacewave/db/block/rpc"
	block_rpc_server "github.com/s4wave/spacewave/db/block/rpc/server"
	"github.com/sirupsen/logrus"
)

// pluginGetBlockPath is the serve path a plugin's GetBlock takes: the plugin
// calls the host's PluginRpc, the host proxies it to native core over a
// pipe, and core serves it with ServePluginRpc, the plugin caller filter and
// the Resource server in front of a BlockStore.
type pluginGetBlockPath struct {
	// store holds the blocks the BlockStore serves.
	store block.StoreOps
	// blocks is the BlockStore client the plugin reads through.
	blocks block_rpc.SRPCBlockStoreClient
}

// newPluginGetBlockPath builds the plugin GetBlock serve path over an
// in-memory block store.
func newPluginGetBlockPath(ctx context.Context, tb testing.TB) *pluginGetBlockPath {
	tb.Helper()

	// Serve a BlockStore as the root Resource behind the plugin caller filter.
	store := block_mock.NewMockStore(0)
	blockMux := srpc.NewMux()
	if err := block_rpc.SRPCRegisterBlockStore(blockMux, block_rpc_server.NewBlockStore(store)); err != nil {
		tb.Fatal(err)
	}
	coreMux := srpc.NewMux()
	filter := resource_root.NewPluginCallerFilter(logrus.NewEntry(logrus.New()), nil)
	if err := resource_server.NewFilteredResourceServer(blockMux, filter, "").Register(coreMux); err != nil {
		tb.Fatal(err)
	}

	// Present core as a plugin over a pipe, as native core does in serve.
	coreMuxPlugin := srpc.NewMux()
	if err := bldr_plugin.SRPCRegisterPlugin(coreMuxPlugin, stampedPlugin{inv: coreMux}); err != nil {
		tb.Fatal(err)
	}
	coreClient := bldr_plugin.NewSRPCPluginClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(coreMuxPlugin))))

	// Serve the host's PluginRpc proxy to the plugin over a second pipe.
	hostMux := srpc.NewMux()
	host := &proxyPluginHost{core: coreClient, caller: &bldr_plugin.PluginCaller{PluginId: "reader", BindingKey: "reader"}}
	if err := bldr_plugin.SRPCRegisterPluginHost(hostMux, host); err != nil {
		tb.Fatal(err)
	}
	hostClient := bldr_plugin.NewSRPCPluginHostClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(hostMux))))

	// Open the plugin's Resource client to core.
	conn := rpcstream.NewRpcStreamClient(hostClient.PluginRpc, bldr_plugin.BuildPluginRpcComponentID("spacewave-core", "", ""), true)
	client, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClient(conn))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(client.Release)

	// Reach the BlockStore served as the root Resource.
	rootRef := client.AccessRootResource()
	tb.Cleanup(rootRef.Release)
	rootClient, err := rootRef.GetClient()
	if err != nil {
		tb.Fatal(err)
	}
	return &pluginGetBlockPath{store: store, blocks: block_rpc.NewSRPCBlockStoreClient(rootClient)}
}

// putRandom stores a block of size random bytes and returns its data and ref.
func (p *pluginGetBlockPath) putRandom(ctx context.Context, tb testing.TB, size int) ([]byte, *block.BlockRef) {
	tb.Helper()

	// Fill the block with random bytes and store it.
	data := make([]byte, size)
	_, _ = rand.Read(data)
	ref, _, err := p.store.PutBlock(ctx, data, nil)
	if err != nil {
		tb.Fatal(err)
	}
	return data, ref
}

// proxyPluginHost serves PluginRpc by proxying it to core stamped with
// caller, as the plugin host server does. Its other methods are
// unimplemented.
type proxyPluginHost struct {
	bldr_plugin.SRPCPluginHostServer
	// core is the native core plugin client.
	core bldr_plugin.SRPCPluginClient
	// caller is the identity the host stamps on the proxied stream.
	caller *bldr_plugin.PluginCaller
}

// PluginRpc proxies the plugin's stream to core with the host's proxy.
func (h *proxyPluginHost) PluginRpc(strm bldr_plugin.SRPCPluginHost_PluginRpcStream) error {
	return bldr_plugin.ProxyPluginRpc(
		strm,
		func(context.Context, string) (rpcstream.RpcStreamCaller[bldr_plugin.SRPCPlugin_PluginRpcClient], string, func(), error) {
			return h.core.PluginRpc, h.caller.ComponentID(), nil, nil
		},
	)
}

// BenchmarkPluginGetBlock measures one plugin GetBlock through the serve
// path for realistic block sizes.
func BenchmarkPluginGetBlock(b *testing.B) {
	for _, size := range []int{64 << 10, 256 << 10} {
		b.Run(strconv.Itoa(size>>10)+"KiB", func(b *testing.B) {
			// Store one block and warm the path's pools with a first read.
			ctx := b.Context()
			path := newPluginGetBlockPath(ctx, b)
			_, ref := path.putRandom(ctx, b, size)
			req := &block_rpc.GetBlockRequest{Ref: ref}
			if _, err := path.blocks.GetBlock(ctx, req); err != nil {
				b.Fatal(err)
			}

			// Read the block through the plugin path.
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				resp, err := path.blocks.GetBlock(ctx, req)
				if err != nil {
					b.Fatal(err)
				}
				if len(resp.GetData()) != size {
					b.Fatalf("read %d bytes, want %d", len(resp.GetData()), size)
				}
			}
		})
	}
}

// TestPluginGetBlockConcurrentReaders reads distinct blocks from many
// concurrent plugin readers through the serve path and checks every byte, so
// a buffer shared between two replies or reused before its send completes
// shows up as corruption or, under -race, as a data race.
func TestPluginGetBlockConcurrentReaders(t *testing.T) {
	// Store distinct blocks at both realistic sizes.
	ctx := t.Context()
	path := newPluginGetBlockPath(ctx, t)
	type stored struct {
		data []byte
		ref  *block.BlockRef
	}
	var blocks []stored
	for i := range 16 {
		size := 64 << 10
		if i%2 == 1 {
			size = 256 << 10
		}
		data, ref := path.putRandom(ctx, t, size)
		blocks = append(blocks, stored{data: data, ref: ref})
	}

	// Read every block repeatedly from concurrent readers and compare bytes.
	const readers, reads = 8, 24
	var wg sync.WaitGroup
	errs := make(chan string, readers)
	for r := range readers {
		wg.Go(func() {
			for i := range reads {
				want := blocks[(r*reads+i)%len(blocks)]
				resp, err := path.blocks.GetBlock(ctx, &block_rpc.GetBlockRequest{Ref: want.ref})
				if err != nil {
					errs <- err.Error()
					return
				}
				if !resp.GetExists() || !bytes.Equal(resp.GetData(), want.data) {
					errs <- "reader " + strconv.Itoa(r) + " read corrupt block " + want.ref.MarshalString()
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
}

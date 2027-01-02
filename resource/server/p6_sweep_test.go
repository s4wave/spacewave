package resource_server_test

import (
	"context"
	"net"
	"strconv"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/resource"
	resource_client "github.com/s4wave/spacewave/resource/client"
	resource_server "github.com/s4wave/spacewave/resource/server"
)

func BenchmarkResourceAttachDetachScaling(b *testing.B) {
	for _, n := range []int{200, 2000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			ctx, cancel := context.WithCancel(b.Context())
			defer cancel()

			clientPipe, serverPipe := net.Pipe()
			clientMp, err := srpc.NewMuxedConn(clientPipe, true, nil)
			if err != nil {
				b.Fatal(err)
			}
			serverMp, err := srpc.NewMuxedConn(serverPipe, false, nil)
			if err != nil {
				b.Fatal(err)
			}
			mux := srpc.NewMux()
			rs := resource_server.NewResourceServer(srpc.NewMux(), "")
			if err := rs.Register(mux); err != nil {
				b.Fatal(err)
			}
			go func() { _ = srpc.NewServer(mux).AcceptMuxedConn(ctx, serverMp) }()

			rc, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClient(srpc.NewClientWithMuxedConn(clientMp)))
			if err != nil {
				b.Fatal(err)
			}
			defer func() {
				rc.Release()
				_ = clientPipe.Close()
				_ = serverPipe.Close()
			}()

			emptyMux := srpc.NewMux()
			b.ResetTimer()
			for b.Loop() {
				ids := make([]uint32, n)
				for i := range n {
					id, err := rc.AttachRawInvoker(ctx, "bench", emptyMux)
					if err != nil {
						b.Fatal(err)
					}
					ids[i] = id
				}
				for _, id := range ids {
					if err := rc.DetachResource(ctx, id); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

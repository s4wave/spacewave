//go:build !js

package resource_world_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_space_bridge "github.com/s4wave/spacewave/sdk/space/bridge"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// TestScopedReadRefusesCachedBodies checks that a read scope decides on every
// read, before any body comes from the cache its engine shares with every
// mount. A full mount reads each body first, so each is cached. A scoped mount
// is then refused a key outside its scope, alone or beside one it may read, a
// key whose type left the scope, and every key once its lease is revoked.
func TestScopedReadRefusesCachedBodies(t *testing.T) {
	// Store one object inside the scope and one outside it.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	public, private := bytes.Repeat([]byte("P"), 512), bytes.Repeat([]byte("X"), 512)
	seedTypedObject(ctx, t, tb.Engine, "pub/1", "type/public", public)
	seedTypedObject(ctx, t, tb.Engine, "priv/1", "type/private", private)

	// Mount the engine twice: whole, and limited to the public objects.
	leaseCtx, revokeLease := context.WithCancelCause(ctx)
	defer revokeLease(nil)
	scoped := resource_world.NewReadScopedEngine(leaseCtx, tb.Engine, []*device_policy.WorldReadScope{
		{TypeId: "type/public", KeyPrefix: "pub/"},
	})
	le := logrus.NewEntry(logrus.New())
	fullMount := resource_world.NewMount(le, tb.Bus, nil).NewEngineResource(tb.Engine, nil)
	defer fullMount.Close()
	scopedMount := resource_world.NewMount(le, tb.Bus, nil, resource_world.WithReadOnlyScope()).NewEngineResource(scoped, nil)
	defer scopedMount.Close()

	// read asks a mount for the bodies of keys as a client does.
	resourceCtx := &worldStateOperationResourceContext{ctx: ctx}
	rpcCtx := resource_server.WithResourceClientContext(ctx, resourceCtx)
	read := func(mount *resource_world.EngineResource, keys ...string) ([][]byte, error) {
		txResp, err := mount.NewTransaction(rpcCtx, &s4wave_world.NewTransactionRequest{})
		if err != nil {
			return nil, err
		}
		defer resourceCtx.ReleaseResource(txResp.GetResourceId())
		attached, err := resourceCtx.GetAttachedResource(txResp.GetResourceId())
		if err != nil {
			return nil, err
		}
		strm, err := s4wave_world.NewSRPCWorldStateResourceServiceClient(attached).GetObjectBodiesBatch(
			ctx, &s4wave_world.GetObjectBodiesBatchRequest{ObjectKeys: keys},
		)
		if err != nil {
			return nil, err
		}
		var out [][]byte
		for {
			resp, err := strm.Recv()
			if err == io.EOF {
				return out, nil
			}
			if err != nil {
				return nil, err
			}
			for _, body := range resp.GetBodies() {
				out = append(out, body.GetBody())
			}
		}
	}

	// Read both bodies through the full mount twice, so the cache holds them.
	for range 2 {
		got, err := read(fullMount, "pub/1", "priv/1")
		if err != nil || len(got) != 2 || !bytes.Equal(got[0], public) || !bytes.Equal(got[1], private) {
			t.Fatalf("full mount read %d bodies: %v", len(got), err)
		}
	}

	// The scoped mount reads the public body and never the private one.
	if got, err := read(scopedMount, "pub/1"); err != nil || len(got) != 1 || !bytes.Equal(got[0], public) {
		t.Fatalf("scoped mount read %d bodies: %v", len(got), err)
	}
	for _, keys := range [][]string{{"priv/1"}, {"pub/1", "priv/1"}} {
		if got, err := read(scopedMount, keys...); err == nil || len(got) != 0 {
			t.Fatalf("scoped read of %q returned %d bodies, err=%v", keys, len(got), err)
		}
	}

	// Refuse the public key while its type is outside the scope.
	setType := func(typeID string) {
		t.Helper()
		if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
			return world_types.SetObjectType(ctx, ws, "pub/1", typeID)
		}); err != nil {
			t.Fatal(err)
		}
	}
	setType("type/private")
	if got, err := read(scopedMount, "pub/1"); err == nil || len(got) != 0 {
		t.Fatalf("scoped read after the type changed returned %d bodies, err=%v", len(got), err)
	}
	setType("type/public")
	if _, err := read(scopedMount, "pub/1"); err != nil {
		t.Fatalf("scoped read after the type came back: %v", err)
	}

	// Refuse every key once the lease ends.
	revokeLease(s4wave_space_bridge.NewError(s4wave_space_bridge.ErrCodeRevoked, "lease revoked"))
	if got, err := read(scopedMount, "pub/1"); err == nil || len(got) != 0 {
		t.Fatalf("scoped read after the revocation returned %d bodies, err=%v", len(got), err)
	}
}

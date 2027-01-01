//go:build !js

package sdk_world_engine_test

import (
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
)

// TestSDKWorldErrors refuses each World call through a local engine and
// through an SDK client, and expects the same error identity from both, so a
// caller that handles a missing object or a taken key works over either.
func TestSDKWorldErrors(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		tb := world_testbed.MustDefault(t, t.Context())
		defer tb.Release()
		checkWorldErrors(t, tb.Engine)
	})
	t.Run("sdk", func(t *testing.T) {
		engine, cleanup := setupSDKEngine(t.Context(), t)
		defer cleanup()
		checkWorldErrors(t, engine)
	})
}

// checkWorldErrors makes each refused call on one write transaction of engine.
func checkWorldErrors(t *testing.T, engine world.Engine) {
	// Create the objects the calls conflict with.
	ctx := t.Context()
	wtx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer wtx.Discard()
	for _, key := range []string{"held", "taken"} {
		obj, _, err := world.CreateWorldObject(ctx, wtx, key, func(bcs *block.Cursor) error {
			bcs.SetBlock(block_mock.NewExample(key), true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
	}

	// Hold a handle to an object that is deleted under it.
	held, err := world.MustGetObject(ctx, wtx, "held")
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(held)
	root, _, err := held.GetRootRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wtx.DeleteObject(ctx, "held"); err != nil {
		t.Fatal(err)
	}

	// Release each call's handle, which a refused call does not return.
	create := func(key string) error {
		obj, err := wtx.CreateObject(ctx, key, root)
		world.ReleaseObjectState(obj)
		return err
	}
	rename := func(from, to string) error {
		obj, err := wtx.RenameObject(ctx, from, to, false)
		world.ReleaseObjectState(obj)
		return err
	}
	get := func(key string) (bool, error) {
		obj, found, err := wtx.GetObject(ctx, key)
		world.ReleaseObjectState(obj)
		return found, err
	}
	edge := func(subject, pred, object string) error {
		return wtx.SetGraphQuad(ctx, world.NewGraphQuad(subject, pred, object, ""))
	}

	// Refuse each call and compare the error's identity.
	taken := world.KeyToGraphValue("taken").String()
	for _, c := range []struct {
		name string
		call func() error
		want error
	}{
		{"create a taken key", func() error { return create("taken") }, world.ErrObjectExists},
		{"rename onto a taken key", func() error { return errors.Join(create("moved"), rename("moved", "taken")) }, world.ErrObjectExists},
		{"create an empty key", func() error { return create("") }, world.ErrEmptyObjectKey},
		{"get an empty key", func() error { _, err := get(""); return err }, world.ErrEmptyObjectKey},
		{"rename a missing object", func() error { return rename("missing", "new") }, world.ErrObjectNotFound},
		{"read a deleted object", func() error { _, _, err := held.GetRootRef(ctx); return err }, world.ErrObjectNotFound},
		{"advance a deleted object", func() error { _, err := held.IncrementRev(ctx); return err }, world.ErrObjectNotFound},
		{"wait on a deleted object", func() error { _, err := held.WaitRev(ctx, 5, false); return err }, world.ErrObjectNotFound},
		{"link a missing object", func() error { return edge("<missing>", "<p>", taken) }, world.ErrObjectNotFound},
		{"link an empty subject", func() error { return edge("", "<p>", taken) }, world.ErrEmptyQuadSubject},
		{"link an empty predicate", func() error { return edge(taken, "", taken) }, world.ErrEmptyQuadPred},
		{"link an empty object", func() error { return edge(taken, "<p>", "") }, world.ErrEmptyQuadObject},
		{"link a bare subject", func() error { return edge("bare", "<p>", taken) }, world.ErrQuadSubjectNotIRI},
		{"link a bare object", func() error { return edge(taken, "<p>", "bare") }, world.ErrQuadObjectNotIRI},
	} {
		if err := c.call(); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}

	// A missing object is an answer, not an error.
	if found, err := get("missing"); err != nil || found {
		t.Errorf("get a missing object: found=%v err=%v", found, err)
	}

	// Refuse a write on a read transaction.
	rtx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx.Discard()
	if _, err := rtx.DeleteObject(ctx, "taken"); !errors.Is(err, tx.ErrNotWrite) {
		t.Errorf("write on a read transaction: got %v, want %v", err, tx.ErrNotWrite)
	}
}

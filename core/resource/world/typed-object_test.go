//go:build !js

package resource_world_test

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/object"
	_ "github.com/go-git/go-git/v6/plumbing/transport/file"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	core_git "github.com/s4wave/spacewave/core/git"
	resource_testbed "github.com/s4wave/spacewave/core/resource/testbed"
	space_world_ops "github.com/s4wave/spacewave/core/space/world/ops"
	_ "github.com/s4wave/spacewave/core/space/world/optypes/git"
	"github.com/s4wave/spacewave/db/bucket"
	git_block "github.com/s4wave/spacewave/db/git/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	sql_rpc "github.com/s4wave/spacewave/db/sql/rpc"
	sql_rpc_client "github.com/s4wave/spacewave/db/sql/rpc/client"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_device_world "github.com/s4wave/spacewave/sdk/device/world"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
	s4wave_git_world "github.com/s4wave/spacewave/sdk/git/world"
	s4wave_layout_world "github.com/s4wave/spacewave/sdk/layout/world"
	s4wave_sql_world "github.com/s4wave/spacewave/sdk/sql/world"
	s4wave_testbed "github.com/s4wave/spacewave/sdk/testbed"
	s4wave_unixfs "github.com/s4wave/spacewave/sdk/unixfs"
	s4wave_unixfs_world "github.com/s4wave/spacewave/sdk/unixfs/world"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	objecttype_controller "github.com/s4wave/spacewave/sdk/world/objecttype/controller"
	"github.com/sirupsen/logrus"
)

// TestTypedObjectResource tests the TypedObjectResourceService.
func TestTypedObjectResource(t *testing.T) {

	// background ctx via context.
	ctx := context.Background()

	// setupWorldTestbed tb,tbCleanup.
	tb, tbCleanup := setupWorldTestbed(ctx, t)
	defer tbCleanup()

	// Run the AccessTypedObjectNotFound subtest.
	t.Run("AccessTypedObjectNotFound", func(t *testing.T) {

		// setupWorldResourceClientWithObjectTypes _,engine,cleanup.
		_, engine, cleanup := setupWorldResourceClientWithObjectTypes(ctx, t, tb)
		defer cleanup()

		// newTransaction tx,err via engine.
		tx, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}
		defer tx.Release()

		// Try to access a non-existent object
		srpcClient, err := tx.GetResourceRef().GetClient()
		if err != nil {
			t.Fatalf("GetClient failed: %v", err)
		}
		typedSvcClient := s4wave_world.NewSRPCTypedObjectResourceServiceClient(srpcClient)
		_, err = s4wave_world.AccessTypedObject(ctx, typedSvcClient, &s4wave_world.AccessTypedObjectRequest{
			ObjectKey: "nonexistent-object",
		})
		if !errors.Is(err, world.ErrObjectNotFound) {
			t.Fatalf("AccessTypedObject error = %v, want ErrObjectNotFound", err)
		}
	})

	// Run the AccessTypedObjectNoType subtest.
	t.Run("AccessTypedObjectNoType", func(t *testing.T) {

		// setupWorldResourceClientWithObjectTypes resClient,engine,cleanup.
		resClient, engine, cleanup := setupWorldResourceClientWithObjectTypes(ctx, t, tb)
		defer cleanup()

		// Create an object without a type using the SDK
		sdkTx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}

		// name objectKey.
		objectKey := "test-untyped-object-" + t.Name()
		obj, err := sdkTx.CreateObject(ctx, objectKey, &bucket.ObjectRef{})
		defer world.ReleaseObjectState(obj)
		if err != nil {
			sdkTx.Release()
			t.Fatalf("CreateObject failed: %v", err)
		}
		_ = obj
		err = sdkTx.Commit(ctx)
		if err != nil {
			sdkTx.Release()
			t.Fatalf("Commit failed: %v", err)
		}
		sdkTx.Release()

		// Create a new read transaction to try to access the typed object
		readTx, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}
		defer readTx.Release()

		// Verify the object was created
		obj2, found, err := readTx.GetObject(ctx, objectKey)
		defer world.ReleaseObjectState(obj2)
		if err != nil {
			t.Fatalf("GetObject failed: %v", err)
		}
		if !found {
			t.Fatal("expected object to exist")
		}
		t.Logf("Created object with key: %s", obj2.GetKey())

		// Now try to access the object as a typed object. Access should
		// fail because the object has no type
		srpcClient, err := readTx.GetResourceRef().GetClient()
		if err != nil {
			t.Fatalf("GetClient failed: %v", err)
		}
		typedSvcClient := s4wave_world.NewSRPCTypedObjectResourceServiceClient(srpcClient)
		_, err = typedSvcClient.AccessTypedObject(ctx, &s4wave_world.AccessTypedObjectRequest{
			ObjectKey: objectKey,
		})
		if err == nil {
			t.Fatal("expected error for object without type")
		}

		// logf.
		t.Logf("Correctly returned error for object without type: %v", err)

		// Cleanup: release the object reference

		// Record _.
		_ = resClient // referenced for cleanup func
	})

	// Run the AccessTypedObjectSharesFactoryHandleUntilLastRelease subtest.
	t.Run("AccessTypedObjectSharesFactoryHandleUntilLastRelease", func(t *testing.T) {

		// Perform the action.
		var mu sync.Mutex
		var opens int
		var cleanups int
		cleanupCh := make(chan struct{})
		baseFactory := s4wave_layout_world.ObjectLayoutType.GetFactory()
		sharedType := objecttype.NewObjectType(s4wave_layout_world.ObjectLayoutTypeID, func(
			ctx context.Context,
			le *logrus.Entry,
			b bus.Bus,
			engine world.Engine,
			ws world.WorldState,
			objectKey string,
		) (srpc.Invoker, func(), error) {

			// lock via mu.
			mu.Lock()
			opens++
			mu.Unlock()
			invoker, cleanup, err := baseFactory(ctx, le, b, engine, ws, objectKey)
			if err != nil {
				return nil, nil, err
			}
			return invoker, func() {

				// lock via mu.
				mu.Lock()
				cleanups++
				if cleanups == 1 {
					close(cleanupCh)
				}
				mu.Unlock()
				cleanup()
			}, nil
		})
		resClient, engine, cleanup := setupWorldResourceClientWithObjectTypesAndExtras(ctx, t, tb, map[string]objecttype.ObjectType{
			s4wave_layout_world.ObjectLayoutTypeID: sharedType,
		})
		defer cleanup()

		// Record objectKey.
		objectKey := "object-layout/shared-handle"
		sdkTx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}
		op := space_world_ops.NewInitObjectLayoutOp(objectKey, time.Now())

		// marshalBlock opData,err via op.
		opData, err := op.MarshalVT()
		if err != nil {
			sdkTx.Release()
			t.Fatalf("MarshalVT failed: %v", err)
		}
		if _, _, err := sdkTx.ApplyWorldOp(ctx, space_world_ops.InitObjectLayoutOpTypeID, opData, ""); err != nil {
			sdkTx.Release()
			t.Fatalf("ApplyWorldOp failed: %v", err)
		}
		if err := sdkTx.Commit(ctx); err != nil {
			sdkTx.Release()
			t.Fatalf("Commit failed: %v", err)
		}
		sdkTx.Release()

		// getResourceRef engineClient,err via engine.
		engineClient, err := engine.GetResourceRef().GetClient()
		if err != nil {
			t.Fatalf("GetClient(engine) failed: %v", err)
		}
		typedSvcClient := s4wave_world.NewSRPCTypedObjectResourceServiceClient(engineClient)
		first, err := typedSvcClient.AccessTypedObject(ctx, &s4wave_world.AccessTypedObjectRequest{ObjectKey: objectKey})
		if err != nil {
			t.Fatalf("AccessTypedObject(first) failed: %v", err)
		}
		second, err := typedSvcClient.AccessTypedObject(ctx, &s4wave_world.AccessTypedObjectRequest{ObjectKey: objectKey})
		if err != nil {
			t.Fatalf("AccessTypedObject(second) failed: %v", err)
		}

		// lock via mu.
		mu.Lock()
		gotOpens := opens
		mu.Unlock()
		if gotOpens != 1 {
			t.Fatalf("factory opens = %d, want 1", gotOpens)
		}

		// createResourceReference firstRef via resClient.
		firstRef := resClient.CreateResourceReference(first.GetResourceId())
		secondRef := resClient.CreateResourceReference(second.GetResourceId())
		firstRef.Release()
		select {
		case <-cleanupCh:
			t.Fatal("factory cleanup ran before last resource release")
		default:
		}
		secondRef.Release()

		// Handle the ready channel.
		select {
		case <-cleanupCh:
		case <-time.After(5 * time.Second):
			t.Fatal("factory cleanup did not run after last resource release")
		}
		mu.Lock()
		gotCleanups := cleanups
		mu.Unlock()
		if gotCleanups != 1 {
			t.Fatalf("factory cleanups = %d, want 1", gotCleanups)
		}
	})

	// Run the AccessTypedObjectLayout subtest.
	t.Run("AccessTypedObjectLayout", func(t *testing.T) {

		// setupWorldResourceClientWithObjectTypes _,engine,cleanup.
		_, engine, cleanup := setupWorldResourceClientWithObjectTypes(ctx, t, tb)
		defer cleanup()

		// Create an ObjectLayout using the InitObjectLayoutOp
		objectKey := "object-layout/test-layout"

		// newTransaction sdkTx,err via engine.
		sdkTx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}

		// Create and serialize the operation
		op := space_world_ops.NewInitObjectLayoutOp(objectKey, time.Now())
		opData, err := op.MarshalVT()
		if err != nil {
			sdkTx.Release()
			t.Fatalf("MarshalVT failed: %v", err)
		}

		// Apply the operation
		_, _, err = sdkTx.ApplyWorldOp(ctx, space_world_ops.InitObjectLayoutOpTypeID, opData, "")
		if err != nil {
			sdkTx.Release()
			t.Fatalf("ApplyWorldOp failed: %v", err)
		}

		// Commit the transaction
		err = sdkTx.Commit(ctx)
		if err != nil {
			sdkTx.Release()
			t.Fatalf("Commit failed: %v", err)
		}
		sdkTx.Release()

		// Create a new read transaction to access the typed object
		readTx, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}
		defer readTx.Release()

		// Verify the object was created
		obj, found, err := readTx.GetObject(ctx, objectKey)
		defer world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatalf("GetObject failed: %v", err)
		}
		if !found {
			t.Fatal("expected object to exist")
		}
		t.Logf("Created object with key: %s", obj.GetKey())

		// Access the typed object
		srpcClient, err := readTx.GetResourceRef().GetClient()
		if err != nil {
			t.Fatalf("GetClient failed: %v", err)
		}
		typedSvcClient := s4wave_world.NewSRPCTypedObjectResourceServiceClient(srpcClient)
		resp, err := typedSvcClient.AccessTypedObject(ctx, &s4wave_world.AccessTypedObjectRequest{
			ObjectKey: objectKey,
		})
		if err != nil {
			t.Fatalf("AccessTypedObject failed: %v", err)
		}

		// Verify the response
		if resp.TypeId != s4wave_layout_world.ObjectLayoutTypeID {
			t.Fatalf("expected type %q, got %q", s4wave_layout_world.ObjectLayoutTypeID, resp.TypeId)
		}
		if resp.ResourceId == 0 {
			t.Fatal("expected non-zero resource ID")
		}

		// logf.
		t.Logf("Successfully accessed typed object with type=%s resourceId=%d", resp.TypeId, resp.ResourceId)
	})

	// Run the AccessTypedObjectFromWatchedWorldState subtest.
	t.Run("AccessTypedObjectFromWatchedWorldState", func(t *testing.T) {

		// setupWorldResourceClientWithObjectTypes resClient,engine,cleanup.
		resClient, engine, cleanup := setupWorldResourceClientWithObjectTypes(ctx, t, tb)
		defer cleanup()

		// Record objectKey.
		objectKey := "object-layout/watched-layout"
		sdkTx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}

		// newInitObjectLayoutOp op via space_world_ops.
		op := space_world_ops.NewInitObjectLayoutOp(objectKey, time.Now())
		opData, err := op.MarshalVT()
		if err != nil {
			sdkTx.Release()
			t.Fatalf("MarshalVT failed: %v", err)
		}
		_, _, err = sdkTx.ApplyWorldOp(ctx, space_world_ops.InitObjectLayoutOpTypeID, opData, "")
		if err != nil {
			sdkTx.Release()
			t.Fatalf("ApplyWorldOp failed: %v", err)
		}
		if err := sdkTx.Commit(ctx); err != nil {
			sdkTx.Release()
			t.Fatalf("Commit failed: %v", err)
		}
		sdkTx.Release()

		// watchWorldState stream,err via engine.
		stream, err := engine.WatchWorldState(ctx)
		if err != nil {
			t.Fatalf("WatchWorldState failed: %v", err)
		}
		defer stream.Close()

		// recv msg,err via stream.
		msg, err := stream.Recv()
		if err != nil {
			t.Fatalf("Recv failed: %v", err)
		}
		if msg.GetResourceId() == 0 {
			t.Fatal("expected non-zero watched resource ID")
		}

		// createResourceReference trackedRef via resClient.
		trackedRef := resClient.CreateResourceReference(msg.GetResourceId())
		defer trackedRef.Release()
		trackedClient, err := trackedRef.GetClient()
		if err != nil {
			t.Fatalf("GetClient failed: %v", err)
		}

		// newSRPCTypedObjectResourceServiceClient typedSvcClient via s4wave_world.
		typedSvcClient := s4wave_world.NewSRPCTypedObjectResourceServiceClient(trackedClient)
		resp, err := typedSvcClient.AccessTypedObject(ctx, &s4wave_world.AccessTypedObjectRequest{
			ObjectKey: objectKey,
		})
		if err != nil {
			t.Fatalf("AccessTypedObject from watched WorldState failed: %v", err)
		}
		if resp.GetTypeId() != s4wave_layout_world.ObjectLayoutTypeID {
			t.Fatalf("expected type %q, got %q", s4wave_layout_world.ObjectLayoutTypeID, resp.GetTypeId())
		}
		if resp.GetResourceId() == 0 {
			t.Fatal("expected non-zero typed resource ID")
		}

		// createResourceReference typedRef via resClient.
		typedRef := resClient.CreateResourceReference(resp.GetResourceId())
		typedRef.Release()
	})

	// Run the AccessTypedObjectUnixFSEngineResource subtest.
	t.Run("AccessTypedObjectUnixFSEngineResource", func(t *testing.T) {

		// setupWorldResourceClientWithObjectTypes resClient,engine,cleanup.
		resClient, engine, cleanup := setupWorldResourceClientWithObjectTypes(ctx, t, tb)
		defer cleanup()

		// Record objectKey.
		objectKey := "fs/typed-object-engine"
		sdkTx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}

		// newInitUnixFSOp op via space_world_ops.
		op := space_world_ops.NewInitUnixFSOp(objectKey, time.Now())
		opData, err := op.MarshalVT()
		if err != nil {
			sdkTx.Release()
			t.Fatalf("MarshalVT failed: %v", err)
		}
		_, _, err = sdkTx.ApplyWorldOp(ctx, space_world_ops.InitUnixFSOpTypeID, opData, "")
		if err != nil {
			sdkTx.Release()
			t.Fatalf("ApplyWorldOp failed: %v", err)
		}
		if err := sdkTx.Commit(ctx); err != nil {
			sdkTx.Release()
			t.Fatalf("Commit failed: %v", err)
		}
		sdkTx.Release()

		// newTransaction readTx,err via engine.
		readTx, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}
		obj, found, err := readTx.GetObject(ctx, objectKey)
		defer world.ReleaseObjectState(obj)
		if err != nil {
			readTx.Release()
			t.Fatalf("GetObject failed: %v", err)
		}

		// Check the condition before continuing.
		if !found {
			readTx.Release()
			t.Fatal("expected UnixFS object to exist")
		}
		rootRef, _, err := obj.GetRootRef(ctx)
		if err != nil {
			readTx.Release()
			t.Fatalf("GetRootRef failed: %v", err)
		}
		if rootRef.GetRootRef().GetEmpty() {
			readTx.Release()
			t.Fatal("expected UnixFS object to have a root ref")
		}
		readTx.Release()

		// getResourceRef engineClient,err via engine.
		engineClient, err := engine.GetResourceRef().GetClient()
		if err != nil {
			t.Fatalf("GetClient(engine) failed: %v", err)
		}
		typedSvcClient := s4wave_world.NewSRPCTypedObjectResourceServiceClient(engineClient)
		resp, err := typedSvcClient.AccessTypedObject(ctx, &s4wave_world.AccessTypedObjectRequest{
			ObjectKey: objectKey,
		})
		if err != nil {
			t.Fatalf("AccessTypedObject via engine failed: %v", err)
		}
		if resp.GetTypeId() != s4wave_unixfs_world.UnixFSTypeID {
			t.Fatalf("expected type %q, got %q", s4wave_unixfs_world.UnixFSTypeID, resp.GetTypeId())
		}

		// createResourceReference fsRef via resClient.
		fsRef := resClient.CreateResourceReference(resp.GetResourceId())
		defer fsRef.Release()
		fsClient, err := fsRef.GetClient()
		if err != nil {
			t.Fatalf("GetClient(unixfs) failed: %v", err)
		}

		// newSRPCFSHandleResourceServiceClient fsSvc via s4wave_unixfs.
		fsSvc := s4wave_unixfs.NewSRPCFSHandleResourceServiceClient(fsClient)
		nodeType, err := fsSvc.GetNodeType(ctx, &s4wave_unixfs.HandleGetNodeTypeRequest{})
		if err != nil {
			t.Fatalf("GetNodeType failed: %v", err)
		}
		if !nodeType.GetNodeType().GetIsDir() {
			t.Fatal("expected root UnixFS handle to resolve as a directory")
		}
		if _, err := fsSvc.Mknod(ctx, &s4wave_unixfs.HandleMknodRequest{
			Names:      []string{"probe.txt"},
			NodeType:   s4wave_unixfs.MknodType_MKNOD_TYPE_FILE,
			Mode:       0o644,
			CheckExist: true,
		}); err != nil {
			t.Fatalf("Mknod failed: %v", err)
		}

		// lookup fileResp,err via fsSvc.
		fileResp, err := fsSvc.Lookup(ctx, &s4wave_unixfs.HandleLookupRequest{Name: "probe.txt"})
		if err != nil {
			t.Fatalf("Lookup(probe.txt) failed: %v", err)
		}
		fileRef := resClient.CreateResourceReference(fileResp.GetResourceId())
		defer fileRef.Release()
		fileClient, err := fileRef.GetClient()

		// Abort if fileRef getClient fails.
		if err != nil {
			t.Fatalf("GetClient(probe.txt) failed: %v", err)
		}
		fileSvc := s4wave_unixfs.NewSRPCFSHandleResourceServiceClient(fileClient)
		writeResp, err := fileSvc.WriteAt(ctx, &s4wave_unixfs.HandleWriteAtRequest{
			Data: []byte("engine typed-object unixfs probe\n"),
		})
		if err != nil {
			t.Fatalf("WriteAt failed: %v", err)
		}
		if writeResp.GetBytesWritten() != int64(len("engine typed-object unixfs probe\n")) {
			t.Fatalf("expected full write, wrote %d", writeResp.GetBytesWritten())
		}
	})

	// Run the AccessTypedObjectUnixFSWritableTxBeforeCommit subtest.
	t.Run("AccessTypedObjectUnixFSWritableTxBeforeCommit", func(t *testing.T) {

		// setupWorldResourceClientWithObjectTypes resClient,engine,cleanup.
		resClient, engine, cleanup := setupWorldResourceClientWithObjectTypes(ctx, t, tb)
		defer cleanup()

		// Record objectKey.
		objectKey := "fs/typed-object-write-tx"
		sdkTx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}
		defer sdkTx.Release()

		// newInitUnixFSOp op via space_world_ops.
		op := space_world_ops.NewInitUnixFSOp(objectKey, time.Now())
		opData, err := op.MarshalVT()
		if err != nil {
			t.Fatalf("MarshalVT failed: %v", err)
		}
		_, _, err = sdkTx.ApplyWorldOp(ctx, space_world_ops.InitUnixFSOpTypeID, opData, "")
		if err != nil {
			t.Fatalf("ApplyWorldOp failed: %v", err)
		}

		// getResourceRef txClient,err via sdkTx.
		txClient, err := sdkTx.GetResourceRef().GetClient()
		if err != nil {
			t.Fatalf("GetClient(tx) failed: %v", err)
		}
		typedSvcClient := s4wave_world.NewSRPCTypedObjectResourceServiceClient(txClient)
		resp, err := typedSvcClient.AccessTypedObject(ctx, &s4wave_world.AccessTypedObjectRequest{
			ObjectKey: objectKey,
		})
		if err != nil {
			t.Fatalf("AccessTypedObject via write tx failed: %v", err)
		}
		if resp.GetTypeId() != s4wave_unixfs_world.UnixFSTypeID {
			t.Fatalf("expected type %q, got %q", s4wave_unixfs_world.UnixFSTypeID, resp.GetTypeId())
		}

		// createResourceReference fsRef via resClient.
		fsRef := resClient.CreateResourceReference(resp.GetResourceId())
		defer fsRef.Release()
		fsClient, err := fsRef.GetClient()
		if err != nil {
			t.Fatalf("GetClient(unixfs) failed: %v", err)
		}
		fsSvc := s4wave_unixfs.NewSRPCFSHandleResourceServiceClient(fsClient)
		if _, err := fsSvc.Mknod(ctx, &s4wave_unixfs.HandleMknodRequest{
			Names:      []string{"before-commit.txt"},
			NodeType:   s4wave_unixfs.MknodType_MKNOD_TYPE_FILE,
			Mode:       0o644,
			CheckExist: true,
		}); err != nil {
			t.Fatalf("Mknod before commit failed: %v", err)
		}
		fileResp, err := fsSvc.Lookup(ctx, &s4wave_unixfs.HandleLookupRequest{Name: "before-commit.txt"})

		// Abort if fsSvc lookup fails.
		if err != nil {
			t.Fatalf("Lookup(before-commit.txt) failed: %v", err)
		}
		fileRef := resClient.CreateResourceReference(fileResp.GetResourceId())
		defer fileRef.Release()
		fileClient, err := fileRef.GetClient()
		if err != nil {
			t.Fatalf("GetClient(before-commit.txt) failed: %v", err)
		}
		fileSvc := s4wave_unixfs.NewSRPCFSHandleResourceServiceClient(fileClient)
		if _, err := fileSvc.WriteAt(ctx, &s4wave_unixfs.HandleWriteAtRequest{
			Data: []byte("write tx typed-object unixfs probe\n"),
		}); err != nil {
			t.Fatalf("WriteAt before commit failed: %v", err)
		}
		if err := sdkTx.Commit(ctx); err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
	})

	// Run the AccessTypedObjectGitRepo subtest.
	t.Run("AccessTypedObjectGitRepo", func(t *testing.T) {

		// setupWorldResourceClientWithObjectTypes resClient,engine,cleanup.
		resClient, engine, cleanup := setupWorldResourceClientWithObjectTypes(ctx, t, tb)
		defer cleanup()

		// newLookupOpController gitOpc via world.
		gitOpc := world.NewLookupOpController("test-typed-object-git", tb.EngineID, world.NewSchema(git_world.GitTypes).LookupOp)
		gitOpRelease, err := tb.Bus.AddController(ctx, gitOpc, nil)
		if err != nil {
			t.Fatalf("AddController(git op): %v", err)
		}
		defer gitOpRelease()

		// Look up the World the init op commits to: a stage keeps its
		// blocks in its own Engine until that Engine commits them.
		engineInfo, err := engine.GetEngineInfo(ctx)
		if err != nil {
			t.Fatalf("GetEngineInfo: %v", err)
		}
		worldEngine, _, worldEngineRef, err := world.ExLookupWorldEngine(ctx, tb.Bus, false, engineInfo.GetEngineInfo().GetEngineId(), nil)
		if err != nil {
			t.Fatalf("ExLookupWorldEngine: %v", err)
		}
		defer worldEngineRef.Release()

		// Open a stage on that World, held until the test ends.
		objectKey := "repo/typed-object"
		stage, err := worldEngine.StageWorldState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer stage.Release()

		// Clone the repo through the stage.
		repoRef, err := core_git.CloneGitRepoToRef(ctx, stage, &git_block.CloneOpts{
			Url: createTypedObjectSourceRepo(t),
		}, nil, nil)
		if err != nil {
			t.Fatalf("CloneGitRepoToRef: %v", err)
		}

		// Publish the clone with the init op.
		sdkTx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}
		op := git_world.NewGitInitOp(objectKey, repoRef, true, nil, nil)

		// marshalBlock opData,err via op.
		opData, err := op.MarshalVT()
		if err != nil {
			sdkTx.Release()
			t.Fatalf("MarshalVT failed: %v", err)
		}
		_, _, err = sdkTx.ApplyWorldOp(ctx, git_world.GitInitOpTypeID, opData, "")
		if err != nil {
			sdkTx.Release()
			t.Fatalf("ApplyWorldOp failed: %v", err)
		}
		if err := sdkTx.Commit(ctx); err != nil {
			sdkTx.Release()
			t.Fatalf("Commit failed: %v", err)
		}
		sdkTx.Release()

		// newTransaction readTx,err via engine.
		readTx, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}
		defer readTx.Release()

		// getResourceRef srpcClient,err via readTx.
		srpcClient, err := readTx.GetResourceRef().GetClient()
		if err != nil {
			t.Fatalf("GetClient failed: %v", err)
		}
		typedSvcClient := s4wave_world.NewSRPCTypedObjectResourceServiceClient(srpcClient)
		resp, err := typedSvcClient.AccessTypedObject(ctx, &s4wave_world.AccessTypedObjectRequest{
			ObjectKey: objectKey,
		})
		if err != nil {
			t.Fatalf("AccessTypedObject failed: %v", err)
		}
		if resp.GetTypeId() != s4wave_git_world.GitRepoTypeID {
			t.Fatalf("expected type %q, got %q", s4wave_git_world.GitRepoTypeID, resp.GetTypeId())
		}

		// createResourceReference gitRef via resClient.
		gitRef := resClient.CreateResourceReference(resp.GetResourceId())
		defer gitRef.Release()
		gitClient, err := gitRef.GetClient()
		if err != nil {
			t.Fatalf("GetClient(git): %v", err)
		}
		gitSvc := s4wave_git.NewSRPCGitRepoResourceServiceClient(gitClient)
		info, err := gitSvc.GetRepoInfo(ctx, &s4wave_git.GetRepoInfoRequest{})
		if err != nil {
			t.Fatalf("GetRepoInfo: %v", err)
		}

		// Check the condition before continuing.
		if info.GetIsEmpty() {
			t.Fatal("expected imported repo with commits")
		}
		if _, err := gitSvc.ListRefs(ctx, &s4wave_git.ListRefsRequest{}); err != nil {
			t.Fatalf("ListRefs: %v", err)
		}
		if _, err := gitSvc.Log(ctx, &s4wave_git.LogRequest{}); err != nil {
			t.Fatalf("Log: %v", err)
		}
		treeResp, err := gitSvc.GetTreeResource(ctx, &s4wave_git.GetTreeResourceRequest{})
		if err != nil {
			t.Fatalf("GetTreeResource: %v", err)
		}
		treeRef := resClient.CreateResourceReference(treeResp.GetResourceId())
		treeRef.Release()
	})
}

func TestSqlTypedObjectResourceFirstTransactionFromEmptyRoot(t *testing.T) {

	// background ctx via context.
	ctx := context.Background()

	// setupWorldTestbed tb,tbCleanup.
	tb, tbCleanup := setupWorldTestbed(ctx, t)
	defer tbCleanup()

	// setupWorldResourceClientWithObjectTypesAndExtras resClient,engine,cleanup.
	resClient, engine, cleanup := setupWorldResourceClientWithObjectTypesAndExtras(ctx, t, tb, map[string]objecttype.ObjectType{
		s4wave_sql_world.SqlDbTypeID: s4wave_sql_world.SqlDbType,
	})
	defer cleanup()

	// newTransaction tx,err via engine.
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatalf("NewTransaction failed: %v", err)
	}
	defer tx.Discard(ctx)

	// Perform the action.
	const objectKey = "sql/resource-empty-root"
	var createdObject world.ObjectState
	createdObject, err = tx.CreateObject(ctx, objectKey, nil)
	world.ReleaseObjectState(createdObject)
	if err != nil {
		t.Fatalf("CreateObject(%s): %v", objectKey, err)
	}

	// buildTypeObjectKey typeObjectKey via world_types.
	typeObjectKey := world_types.BuildTypeObjectKey(s4wave_sql_world.SqlDbTypeID)
	{
		createdObject2, err := tx.CreateObject(ctx, typeObjectKey, nil)
		world.ReleaseObjectState(createdObject2)
		if err != nil && !errors.Is(err, world.ErrObjectExists) {
			t.Fatalf("CreateObject(%s): %v", typeObjectKey, err)
		}
	}
	typeQuad := world.NewGraphQuadWithKeys(
		objectKey,
		world_types.TypePred.String(),
		typeObjectKey,
		"",
	)
	if err := tx.SetGraphQuad(ctx, typeQuad); err != nil {
		t.Fatalf("SetGraphQuad(%s type): %v", objectKey, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// getResourceRef engineClient,err via engine.
	engineClient, err := engine.GetResourceRef().GetClient()
	if err != nil {
		t.Fatalf("GetClient failed: %v", err)
	}
	typedSvcClient := s4wave_world.NewSRPCTypedObjectResourceServiceClient(engineClient)
	resp, err := typedSvcClient.AccessTypedObject(ctx, &s4wave_world.AccessTypedObjectRequest{
		ObjectKey: objectKey,
	})
	if err != nil {
		t.Fatalf("AccessTypedObject(%s): %v", objectKey, err)
	}
	if resp.GetTypeId() != s4wave_sql_world.SqlDbTypeID {
		t.Fatalf("typed object type = %q, want %q", resp.GetTypeId(), s4wave_sql_world.SqlDbTypeID)
	}

	// createResourceReference sqlRef via resClient.
	sqlRef := resClient.CreateResourceReference(resp.GetResourceId())
	defer sqlRef.Release()
	sqlClient, err := sqlRef.GetClient()
	if err != nil {
		t.Fatalf("sql resource client: %v", err)
	}
	store := sql_rpc_client.NewStore(sql_rpc.NewSRPCSqlClient(sqlClient))
	sqlTx, err := store.NewSqlTransaction(ctx, true, "")
	if err != nil {
		t.Fatalf("NewSqlTransaction: %v", err)
	}
	defer sqlTx.Discard()
}

func createTypedObjectSourceRepo(t *testing.T) string {

	// helper.
	t.Helper()

	// tempDir dir.
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatalf("PlainInit: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Demo\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	wt, err := repo.Worktree()

	// Abort if repo worktree fails.
	if err != nil {
		t.Fatalf("Worktree: %v", err)
	}
	if _, err := wt.Add("README.md"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	_, err = wt.Commit("initial commit", &git.CommitOptions{
		Author: &object.Signature{
			Name:  "Tester",
			Email: "tester@example.com",
			When:  time.Now(),
		},
	})
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	return dir
}

// setupWorldResourceClientWithObjectTypes sets up resource client with ObjectType controller.
func setupWorldResourceClientWithObjectTypes(ctx context.Context, t *testing.T, tb *world_testbed.Testbed) (*resource_client.Client, *s4wave_world.Engine, func()) {
	return setupWorldResourceClientWithObjectTypesAndExtras(ctx, t, tb, nil)
}

func setupWorldResourceClientWithObjectTypesAndExtras(
	ctx context.Context,
	t *testing.T,
	tb *world_testbed.Testbed,
	extraTypes map[string]objecttype.ObjectType,
) (*resource_client.Client, *s4wave_world.Engine, func()) {
	// Register ObjectType controller with known types on the testbed's bus
	objectTypes := map[string]objecttype.ObjectType{
		s4wave_layout_world.ObjectLayoutTypeID: s4wave_layout_world.ObjectLayoutType,
		s4wave_git_world.GitRepoTypeID:         s4wave_git_world.GitRepoType,
		s4wave_unixfs_world.UnixFSTypeID:       s4wave_unixfs_world.UnixFSType,
		s4wave_device.DeviceTypeID:             s4wave_device_world.DeviceType,
	}
	maps.Copy(objectTypes, extraTypes)
	lookupFunc := func(ctx context.Context, typeID string) (objecttype.ObjectType, error) {
		return objectTypes[typeID], nil
	}
	objectTypeCtrl := objecttype_controller.NewController(lookupFunc)
	objectTypeCtrlRelease, err := tb.Bus.AddController(ctx, objectTypeCtrl, nil)
	if err != nil {
		t.Fatalf("Failed to add ObjectType controller: %v", err)
	}

	// setupResourceClient resClient,clientCleanup via resource_testbed.
	resClient, clientCleanup := resource_testbed.SetupResourceClient(ctx, t, tb)

	// accessRootResource rootRef via resClient.
	rootRef := resClient.AccessRootResource()

	// getClient srpcClient,err via rootRef.
	srpcClient, err := rootRef.GetClient()
	if err != nil {
		objectTypeCtrlRelease()
		rootRef.Release()
		clientCleanup()
		t.Fatal(err.Error())
	}

	// newSRPCTestbedResourceServiceClient testbedClient via s4wave_testbed.
	testbedClient := s4wave_testbed.NewSRPCTestbedResourceServiceClient(srpcClient)
	createWorldResp, err := testbedClient.CreateWorld(ctx, &s4wave_testbed.CreateWorldRequest{})
	if err != nil {
		objectTypeCtrlRelease()
		rootRef.Release()
		clientCleanup()
		t.Fatal(err.Error())
	}

	// createResourceReference engineRef via resClient.
	engineRef := resClient.CreateResourceReference(createWorldResp.ResourceId)
	engine, err := s4wave_world.NewEngine(resClient, engineRef)
	if err != nil {
		objectTypeCtrlRelease()
		rootRef.Release()
		clientCleanup()
		t.Fatal(err.Error())
	}

	// Record cleanup.
	cleanup := func() {
		engine.Release()
		rootRef.Release()
		clientCleanup()
		objectTypeCtrlRelease()
	}

	return resClient, engine, cleanup
}

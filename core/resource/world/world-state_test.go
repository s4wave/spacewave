//go:build !js

package resource_world_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	resource "github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	resource_testbed "github.com/s4wave/spacewave/core/resource/testbed"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/block/quad"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_vlogger "github.com/s4wave/spacewave/db/world/vlogger"
	"github.com/s4wave/spacewave/identity"
	identity_world "github.com/s4wave/spacewave/identity/world"
	spacewave_crypto "github.com/s4wave/spacewave/net/crypto"
	s4wave_testbed "github.com/s4wave/spacewave/sdk/testbed"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	sdk_world_engine "github.com/s4wave/spacewave/sdk/world/engine"
	"github.com/sirupsen/logrus"
)

// setupWorldTestbed creates a hydra world testbed and returns it.
func setupWorldTestbed(ctx context.Context, t *testing.T) (*world_testbed.Testbed, func()) {
	// Create the World testbed and release callback.
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	cleanup := func() {
		tb.Release()
	}

	return tb, cleanup
}

// setupWorldResourceClient sets up a resource client and returns an Engine SDK
// wrapper.
func setupWorldResourceClient(ctx context.Context, t *testing.T, tb *world_testbed.Testbed) (*resource_client.Client, *s4wave_world.Engine, func()) {
	// Acquire the resource client and create a World engine.
	resClient, clientCleanup := resource_testbed.SetupResourceClient(ctx, t, tb)

	// Get rootRef via resClient.AccessRootResource.
	rootRef := resClient.AccessRootResource()

	// Get srpcClient and err via rootRef.GetClient.
	srpcClient, err := rootRef.GetClient()
	if err != nil {
		rootRef.Release()
		clientCleanup()
		t.Fatal(err.Error())
	}

	// Create testbedClient via
	// s4wave_testbed.NewSRPCTestbedResourceServiceClient.
	testbedClient := s4wave_testbed.NewSRPCTestbedResourceServiceClient(srpcClient)
	createWorldResp, err := testbedClient.CreateWorld(ctx, &s4wave_testbed.CreateWorldRequest{})
	if err != nil {
		rootRef.Release()
		clientCleanup()
		t.Fatal(err.Error())
	}

	// Build the engine wrapper and cleanup closure.
	engineRef := resClient.CreateResourceReference(createWorldResp.ResourceId)
	engine, err := s4wave_world.NewEngine(resClient, engineRef)
	if err != nil {
		rootRef.Release()
		clientCleanup()
		t.Fatal(err.Error())
	}

	// Record cleanup.
	cleanup := func() {
		engine.Release()
		rootRef.Release()
		clientCleanup()
	}

	return resClient, engine, cleanup
}

func TestRemoteWorldPersistsIdentityKeypair(t *testing.T) {

	// Get the test context ctx.
	ctx := t.Context()
	tb, cleanup := setupWorldTestbed(ctx, t)
	defer cleanup()
	resourceClient, resourceEngine, cleanupClient := setupWorldResourceClient(ctx, t, tb)

	// Defer cleanupClient.
	defer cleanupClient()
	engineRef := resourceClient.CreateResourceReference(resourceEngine.GetResourceRef().GetResourceID())
	engine, err := sdk_world_engine.NewSDKEngine(resourceClient, engineRef)
	if err != nil {
		engineRef.Release()
		t.Fatal(err)
	}
	defer engine.Release()

	// Get _, publicKey, and err via spacewave_crypto.GenerateEd25519Key.
	_, publicKey, err := spacewave_crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keypair, err := identity.NewKeypair(publicKey, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	sender, err := keypair.ParsePeerID()
	if err != nil {
		t.Fatal(err)
	}
	if err := world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		_, err := identity_world.EnsureKeypairsExist(ctx, ws, sender, []*identity.Keypair{keypair}, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := world.ExecTransaction(ctx, engine, false, func(ctx context.Context, ws world.WorldState) error {
		stored, err := identity_world.LookupKeypairBody(ctx, ws, identity_world.NewKeypairKey(sender.String()))
		if err != nil {
			return err
		}
		if stored == nil || !stored.EqualVT(keypair) {
			return errors.New("remote World did not retain the identity keypair")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestGraphPathQueryResourceClose tests path query resource paging and close behavior.
func TestGraphPathQueryResourceClose(t *testing.T) {

	// Get ctx via context.Background.
	ctx := context.Background()

	// Get tb and tbCleanup from setupWorldTestbed.
	tb, tbCleanup := setupWorldTestbed(ctx, t)
	defer tbCleanup()

	// Get resClient, engine and cleanup from setupWorldResourceClient.
	resClient, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
	defer cleanup()

	// Create graph objects and commit their edges.
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer tx.Release()

	// Iterate the test cases.
	for _, key := range []string{"query/a", "query/b", "query/c"} {
		{
			createdObject, err := tx.CreateObject(ctx, key, nil)
			world.ReleaseObjectState(createdObject)
			if err != nil {
				t.Fatal(err.Error())
			}
		}
	}
	for _, edge := range [][2]string{
		{"query/a", "query/b"},
		{"query/a", "query/c"},
	} {
		if err := tx.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(edge[0], "<query-rel>", edge[1], "")); err != nil {
			t.Fatal(err.Error())
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err.Error())
	}

	// Open a read transaction and execute the graph-path query.
	readTx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer readTx.Release()

	// Get srpcClient and err via readTx.GetResourceRef().GetClient.
	srpcClient, err := readTx.GetResourceRef().GetClient()
	if err != nil {
		t.Fatal(err.Error())
	}
	worldService := s4wave_world.NewSRPCWorldStateResourceServiceClient(srpcClient)
	resp, err := worldService.QueryGraphPath(ctx, &s4wave_world.QueryGraphPathRequest{
		StartKeys: []string{"query/a"},
		Steps: []*s4wave_world.GraphPathStep{
			{
				Direction: s4wave_world.GraphPathDirection_GRAPH_PATH_DIRECTION_OUT,
				Predicate: "<query-rel>",
				Limit:     10,
			},
		},
		ResultLimit: 10,
		PageSize:    1,
	})
	if err != nil {
		t.Fatal(err.Error())
	}

	// Page and close the query resource.
	queryRef := resClient.CreateResourceReference(resp.GetResourceId())
	defer queryRef.Release()
	queryClient, err := queryRef.GetClient()
	if err != nil {
		t.Fatal(err.Error())
	}
	queryService := s4wave_world.NewSRPCGraphPathQueryResourceServiceClient(queryClient)
	page, err := queryService.Next(ctx, &s4wave_world.NextGraphPathQueryRequest{})

	// Abort if queryService.Next fails.
	if err != nil {
		t.Fatal(err.Error())
	}
	if len(page.GetObjectKeys()) != 1 || page.GetDone() {
		t.Fatalf("expected one non-terminal page, got keys=%#v done=%v", page.GetObjectKeys(), page.GetDone())
	}
	if _, err := queryService.Close(ctx, &s4wave_world.CloseGraphPathQueryRequest{}); err != nil {
		t.Fatal(err.Error())
	}
	page, err = queryService.Next(ctx, &s4wave_world.NextGraphPathQueryRequest{})
	if err != nil {
		t.Fatal(err.Error())
	}
	if !page.GetDone() || len(page.GetObjectKeys()) != 0 {
		t.Fatalf("expected closed query to return done, got keys=%#v done=%v", page.GetObjectKeys(), page.GetDone())
	}

	// Verify canceled and closed resource behavior.
	resource := resource_world.NewGraphPathQueryResource(nil, nil, &world.GraphPathQueryResult{
		ObjectKeys: []string{"query/direct"},
	}, 1)
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := resource.Next(cancelCtx, &s4wave_world.NextGraphPathQueryRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled Next to return context.Canceled, got %v", err)
	}
	if _, err := resource.Close(ctx, &s4wave_world.CloseGraphPathQueryRequest{}); err != nil {
		t.Fatal(err.Error())
	}
}

func TestWorldStateListGraphEdgeBuckets(t *testing.T) {

	// Get ctx via context.Background.
	ctx := context.Background()

	// Get tb and tbCleanup from setupWorldTestbed.
	tb, tbCleanup := setupWorldTestbed(ctx, t)
	defer tbCleanup()

	// Get resClient, engine and cleanup from setupWorldResourceClient.
	resClient, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
	defer cleanup()

	// Get tx and err via engine.NewTransaction.
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer tx.Release()

	// Iterate the test cases.
	for _, key := range []string{
		"bucket/origin",
		"bucket/source-a",
		"bucket/source-b",
		"bucket/target-a",
		"bucket/target-b",
		"bucket/target-c",
	} {
		{
			createdObject, err := tx.CreateObject(ctx, key, nil)
			world.ReleaseObjectState(createdObject)
			if err != nil {
				t.Fatal(err.Error())
			}
		}
	}
	for _, edge := range [][3]string{
		{"bucket/origin", "<bucket-z>", "bucket/target-c"},
		{"bucket/origin", "<bucket-a>", "bucket/target-a"},
		{"bucket/origin", "<bucket-b>", "bucket/target-b"},
		{"bucket/source-b", "<bucket-in-b>", "bucket/origin"},
		{"bucket/source-a", "<bucket-in-a>", "bucket/origin"},
	} {
		if err := tx.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(edge[0], edge[1], edge[2], "")); err != nil {
			t.Fatal(err.Error())
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err.Error())
	}

	// Get readTx and err via engine.NewTransaction.
	readTx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer readTx.Release()

	// Get buckets and err via readTx.ListGraphEdgeBuckets.
	buckets, err := readTx.ListGraphEdgeBuckets(ctx, &world.GraphEdgeBucketQuery{
		OriginObjectKeys: []string{"bucket/origin"},
		LimitPerOrigin:   2,
	})
	if err != nil {
		t.Fatal(err.Error())
	}

	// Check the condition before continuing.
	if len(buckets) != 1 {
		t.Fatalf("expected one bucket, got %d", len(buckets))
	}
	bucket := buckets[0]
	if bucket.OriginObjectKey != "bucket/origin" {
		t.Fatalf("expected origin bucket, got %q", bucket.OriginObjectKey)
	}
	if len(bucket.Outgoing) != 2 || len(bucket.Incoming) != 2 {
		t.Fatalf("expected limited outgoing/incoming buckets, got outgoing=%d incoming=%d", len(bucket.Outgoing), len(bucket.Incoming))
	}
	if bucket.CreationOrder {
		t.Fatal("collected edges in key order report creation order")
	}
	if !bucket.OutgoingTruncated || bucket.IncomingTruncated {
		t.Fatalf("unexpected truncation outgoing=%v incoming=%v", bucket.OutgoingTruncated, bucket.IncomingTruncated)
	}
	if got := bucket.Outgoing[0].GetPredicate(); got != "<bucket-a>" {
		t.Fatalf("expected sorted outgoing first predicate <bucket-a>, got %q", got)
	}
	if got := bucket.Incoming[0].GetSubject(); got != "<bucket/source-a>" {
		t.Fatalf("expected sorted incoming first subject <bucket/source-a>, got %q", got)
	}

	// Page one predicate's edges through the node graph, on a World state
	// that reaches the Engine through the SDK, then on a wrapper of that
	// state.
	sdkRef := resClient.CreateResourceReference(engine.GetResourceRef().GetResourceID())
	sdkEngine, err := sdk_world_engine.NewSDKEngine(resClient, sdkRef)
	if err != nil {
		sdkRef.Release()
		t.Fatal(err.Error())
	}
	defer sdkEngine.Release()

	// Link six endpoints in an order unlike their text order. page/e1 also
	// has a labeled edge and page/e4 only labeled ones, so its unlabeled key
	// is absent. Node IDs, and so the pager's order, follow creation.
	writeTx, err := sdkEngine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer writeTx.Discard()
	const origin, pred = "page/origin", "<page/link>"
	edges := [][2]string{
		{"page/e3", ""},
		{"page/e1", ""},
		{"page/e1", "<page/la>"},
		{"page/e5", ""},
		{"page/e0", ""},
		{"page/e4", "<page/la>"},
		{"page/e4", "<page/lb>"},
		{"page/e2", ""},
	}
	for _, key := range []string{origin, "page/e3", "page/e1", "page/e5", "page/e0", "page/e4", "page/e2"} {
		obj, err := writeTx.CreateObject(ctx, key, nil)
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err.Error())
		}
	}
	for _, edge := range edges {
		if err := writeTx.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(origin, pred, edge[0], edge[1])); err != nil {
			t.Fatal(err.Error())
		}
	}
	want := make([]string, len(edges))
	for i, edge := range edges {
		want[i] = edge[0] + " " + edge[1]
	}
	wantReverse := slices.Clone(want)
	slices.Reverse(wantReverse)

	// Page each limit in both directions, uncommitted inside the write
	// transaction, then committed on a read transaction and its wrapper.
	checkPages := func(name string, ws world.WorldStateGraph) {
		for limit := uint32(1); limit <= 3; limit++ {
			for _, reverse := range []bool{false, true} {
				got, err := pageLinkEdges(ctx, ws, origin, pred, limit, reverse)
				if err != nil {
					t.Fatalf("%s limit %d reverse %v: %v", name, limit, reverse, err)
				}
				expect := want
				if reverse {
					expect = wantReverse
				}
				if !slices.Equal(got, expect) {
					t.Fatalf("%s limit %d reverse %v paged %q, want %q", name, limit, reverse, got, expect)
				}
			}
		}
	}
	checkPages("uncommitted", writeTx)
	if err := writeTx.Commit(ctx); err != nil {
		t.Fatal(err.Error())
	}
	pageTx, err := sdkEngine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err.Error())
	}
	checkPages("committed", pageTx)
	checkPages("wrapped", world_vlogger.NewWorldState(logrus.NewEntry(logrus.New()), pageTx))
	pageTx.Discard()

	// A cursor whose endpoint lost every edge reports that the endpoint is
	// gone.
	deleteTx, err := sdkEngine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer deleteTx.Discard()
	if err := deleteTx.DeleteGraphQuad(ctx, world.NewGraphQuadWithKeys(origin, pred, "page/e5", "")); err != nil {
		t.Fatal(err.Error())
	}
	_, err = deleteTx.ListGraphEdgeBuckets(ctx, &world.GraphEdgeBucketQuery{
		OriginObjectKeys: []string{origin},
		Predicate:        pred,
		LimitPerOrigin:   2,
		Direction:        world.GraphEdgeBucketDirectionOut,
		After:            "page/e5",
	})
	if err == nil || !strings.Contains(err.Error(), world.ErrGraphEdgeBucketAfterGone.Error()) {
		t.Fatalf("expected after gone error, got %v", err)
	}
}

// pageLinkEdges pages origin's outgoing pred edges at limit per page until
// the last page, resuming each after the previous page's last endpoint, and
// returns each edge as its endpoint key and label.
func pageLinkEdges(
	ctx context.Context,
	ws world.WorldStateGraph,
	origin, pred string,
	limit uint32,
	reverse bool,
) ([]string, error) {
	var edges []string
	var after string
	for range 16 {
		buckets, err := ws.ListGraphEdgeBuckets(ctx, &world.GraphEdgeBucketQuery{
			OriginObjectKeys: []string{origin},
			Predicate:        pred,
			LimitPerOrigin:   limit,
			Direction:        world.GraphEdgeBucketDirectionOut,
			After:            after,
			Reverse:          reverse,
		})
		if err != nil {
			return nil, err
		}
		bucket := buckets[0]
		for _, q := range bucket.Outgoing {
			after = strings.Trim(q.GetObj(), "<>")
			edges = append(edges, after+" "+q.GetLabel())
		}
		if !bucket.OutgoingTruncated {
			return edges, nil
		}
	}
	return nil, errors.New("paging did not end")
}

func TestGraphPathQueryResourceReturnsQuadsWithoutObjectKeys(t *testing.T) {

	// Get ctx via context.Background.
	ctx := context.Background()
	resource := resource_world.NewGraphPathQueryResource(nil, nil, &world.GraphPathQueryResult{
		Quads: []world.GraphQuad{
			world.NewGraphQuadWithKeys("query/a", "<query-rel>", "query/b", ""),
		},
	}, 1)

	// Get page and err via resource.Next.
	page, err := resource.Next(ctx, &s4wave_world.NextGraphPathQueryRequest{})
	if err != nil {
		t.Fatal(err.Error())
	}
	if !page.GetDone() {
		t.Fatal("expected terminal page")
	}
	if len(page.GetObjectKeys()) != 0 {
		t.Fatalf("expected no object keys, got %#v", page.GetObjectKeys())
	}
	if len(page.GetQuads()) != 1 {
		t.Fatalf("expected traversed quad on terminal empty-key page, got %d", len(page.GetQuads()))
	}

	// Get page and err via resource.Next.
	page, err = resource.Next(ctx, &s4wave_world.NextGraphPathQueryRequest{})
	if err != nil {
		t.Fatal(err.Error())
	}
	if !page.GetDone() || len(page.GetQuads()) != 0 {
		t.Fatalf("expected already drained terminal page, got done=%v quads=%d", page.GetDone(), len(page.GetQuads()))
	}
}

func TestWorldStateResourceOperationObserverLookupGraphQuadsBatch(t *testing.T) {

	// Get ctx via context.Background.
	ctx := context.Background()

	// Get tb and tbCleanup from setupWorldTestbed.
	tb, tbCleanup := setupWorldTestbed(ctx, t)
	defer tbCleanup()

	// Iterate the test cases.
	for _, key := range []string{"operation/a", "operation/b", "operation/c"} {
		{
			createdObject, err := tb.WorldState.CreateObject(ctx, key, nil)
			world.ReleaseObjectState(createdObject)
			if err != nil {
				t.Fatal(err.Error())
			}
		}
	}
	for _, edge := range [][2]string{
		{"operation/a", "operation/c"},
		{"operation/b", "operation/c"},
	} {
		if err := tb.WorldState.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(edge[0], "<operation-rel>", edge[1], "")); err != nil {
			t.Fatal(err.Error())
		}
	}

	// Perform the action.
	var records []resource_world.WorldStateOperationRecord
	resource := resource_world.NewMount(nil, nil, nil, resource_world.WithWorldStateOperationObserver(func(record resource_world.WorldStateOperationRecord) {
		records = append(records, record)
	})).NewWorldStateResource(tb.WorldState)
	subjFilter := world.NewGraphQuadWithKeys("operation/a", "<operation-rel>", "", "")
	objFilter := world.NewGraphQuadWithKeys("", "<operation-rel>", "operation/c", "")
	resp, err := resource.LookupGraphQuadsBatch(ctx, &s4wave_world.LookupGraphQuadsBatchRequest{
		Filters: []*quad.Quad{
			{Subject: subjFilter.GetSubject(), Predicate: subjFilter.GetPredicate()},
			{Predicate: objFilter.GetPredicate(), Obj: objFilter.GetObj()},
		},
		LimitPerFilter: 10,
	})
	if err != nil {
		t.Fatal(err.Error())
	}
	if len(resp.GetResults()) != 2 {
		t.Fatalf("expected two result sets, got %d", len(resp.GetResults()))
	}

	// Check the condition before continuing.
	if len(records) != 1 {
		t.Fatalf("expected one operation record, got %d", len(records))
	}
	record := records[0]
	if record.Name != "LookupGraphQuadsBatch" {
		t.Fatalf("record name = %q", record.Name)
	}
	if record.FilterCount != 2 || record.Limit != 10 {
		t.Fatalf("unexpected request counts: %+v", record)
	}
	if record.ResultSetCount != 2 || record.ResultQuadCount != 3 {
		t.Fatalf("unexpected result counts: %+v", record)
	}
	if record.Duration <= 0 {
		t.Fatalf("expected positive duration, got %s", record.Duration)
	}
	if record.Error != "" {
		t.Fatalf("unexpected error record: %+v", record)
	}

	// Zero limit_per_filter is treated as unlimited, matching in-process WorldState.
	records = nil
	unlimitedResp, err := resource.LookupGraphQuadsBatch(ctx, &s4wave_world.LookupGraphQuadsBatchRequest{
		Filters:        []*quad.Quad{{Subject: subjFilter.GetSubject(), Predicate: subjFilter.GetPredicate()}},
		LimitPerFilter: 0,
	})
	if err != nil {
		t.Fatalf("expected zero limit to succeed as unlimited, got %v", err)
	}
	if len(unlimitedResp.GetResults()) != 1 || len(unlimitedResp.GetResults()[0].GetQuads()) != 1 {
		t.Fatalf("unexpected unlimited results: %+v", unlimitedResp.GetResults())
	}
	if len(records) != 1 {
		t.Fatalf("expected one unlimited operation record, got %d", len(records))
	}
	record = records[0]
	if record.Name != "LookupGraphQuadsBatch" || record.Error != "" {
		t.Fatalf("unexpected unlimited record: %+v", record)
	}
	if record.FilterCount != 1 || record.Limit != 0 || record.ResultQuadCount != 1 {
		t.Fatalf("unexpected unlimited counts: %+v", record)
	}
}

func TestWorldStateResourceGetObjectRootRefsBatch(t *testing.T) {

	// Get ctx via context.Background.
	ctx := context.Background()

	// Get tb and tbCleanup from setupWorldTestbed.
	tb, tbCleanup := setupWorldTestbed(ctx, t)
	defer tbCleanup()

	// Record alphaRef.
	alphaRef := &bucket.ObjectRef{BucketId: "alpha-bucket"}
	betaRef := &bucket.ObjectRef{BucketId: "beta-bucket"}
	{
		createdObject, err := tb.WorldState.CreateObject(ctx, "root-ref/alpha", alphaRef)
		world.ReleaseObjectState(createdObject)
		if err != nil {
			t.Fatal(err.Error())
		}
	}
	{
		createdObject2, err := tb.WorldState.CreateObject(ctx, "root-ref/beta", betaRef)
		world.ReleaseObjectState(createdObject2)
		if err != nil {
			t.Fatal(err.Error())
		}
	}

	// Perform the action.
	var records []resource_world.WorldStateOperationRecord
	resource := resource_world.NewMount(nil, nil, nil, resource_world.WithWorldStateOperationObserver(func(record resource_world.WorldStateOperationRecord) {
		records = append(records, record)
	})).NewWorldStateResource(tb.WorldState)
	resp, err := resource.GetObjectRootRefsBatch(ctx, &s4wave_world.GetObjectRootRefsBatchRequest{
		ObjectKeys: []string{"root-ref/beta", "missing", "root-ref/alpha", "root-ref/alpha"},
	})
	if err != nil {
		t.Fatal(err.Error())
	}

	// Get refs via resp.GetRootRefs.
	refs := resp.GetRootRefs()
	if len(refs) != 4 {
		t.Fatalf("expected 4 root refs, got %d", len(refs))
	}
	checkRootRef := func(ref *s4wave_world.ObjectRootRef, key string, exists bool, bucketID string) {
		if ref.GetObjectKey() != key || ref.GetExists() != exists {
			t.Fatalf("unexpected root ref for %s: %+v", key, ref)
		}
		if !exists {
			if ref.GetRootRef().SizeVT() != 0 || ref.GetRev() != 0 {
				t.Fatalf("expected missing root ref for %s to be empty: %+v", key, ref)
			}
			return
		}
		if ref.GetRootRef().GetBucketId() != bucketID || ref.GetRev() != 1 {
			t.Fatalf("unexpected root ref for %s: %+v", key, ref)
		}
	}
	checkRootRef(refs[0], "root-ref/beta", true, "beta-bucket")
	checkRootRef(refs[1], "missing", false, "")
	checkRootRef(refs[2], "root-ref/alpha", true, "alpha-bucket")
	checkRootRef(refs[3], "root-ref/alpha", true, "alpha-bucket")

	// Check the condition before continuing.
	if len(records) != 1 {
		t.Fatalf("expected one operation record, got %d", len(records))
	}
	record := records[0]
	if record.Name != "GetObjectRootRefsBatch" {
		t.Fatalf("record name = %q", record.Name)
	}
	if record.StartKeyCount != 4 || record.ResultObjectCount != 3 {
		t.Fatalf("unexpected object counts: %+v", record)
	}
	if record.Duration <= 0 {
		t.Fatalf("expected positive duration, got %s", record.Duration)
	}
}

func TestWorldStateResourceGetObjectBodiesBatch(t *testing.T) {

	// Get ctx via context.Background.
	ctx := context.Background()

	// Get tb and tbCleanup from setupWorldTestbed.
	tb, tbCleanup := setupWorldTestbed(ctx, t)
	defer tbCleanup()

	// Iterate the test cases.
	for _, entry := range []struct {
		key string
		msg string
	}{
		{key: "body/alpha", msg: "alpha"},
		{key: "body/beta", msg: "beta"},
		{key: "body/gamma", msg: "gamma"},
	} {
		createdObject, _, err := world.CreateWorldObject(ctx, tb.WorldState, entry.key, func(bcs *block.Cursor) error {
			bcs.SetBlock(block_mock.NewExample(entry.msg), true)
			return nil
		})
		world.ReleaseObjectState(createdObject)
		if err != nil {
			t.Fatal(err)
		}
	}

	// Perform the action.
	var records []resource_world.WorldStateOperationRecord
	resource := resource_world.NewMount(nil, nil, nil, resource_world.WithWorldStateOperationObserver(func(record resource_world.WorldStateOperationRecord) {
		records = append(records, record)
	})).NewWorldStateResource(tb.WorldState)
	mux := srpc.NewMux()
	if err := s4wave_world.SRPCRegisterWorldStateResourceService(mux, resource); err != nil {
		t.Fatal(err)
	}
	service := s4wave_world.NewSRPCWorldStateResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	bodies, err := s4wave_world.GetObjectBodiesBatch(ctx, service, []string{"body/gamma", "body/missing", "body/alpha", "body/alpha"})
	if err != nil {
		t.Fatal(err)
	}

	// Check the condition before continuing.
	if len(bodies) != 4 {
		t.Fatalf("expected 4 bodies, got %d", len(bodies))
	}
	checkBody := func(index int, key string, msg string, exists bool) {

		// Mark the function as a test helper.
		t.Helper()
		body := bodies[index]
		if body.ObjectKey != key || body.Exists != exists {
			t.Fatalf("body %d = key %q exists %v, want key %q exists %v", index, body.ObjectKey, body.Exists, key, exists)
		}
		if !exists {
			if body.Body != nil {
				t.Fatalf("body %d has data for missing key", index)
			}
			return
		}
		decoded := block_mock.NewExample("")
		if err := decoded.UnmarshalVT(body.Body); err != nil {
			t.Fatalf("decode body %d: %v", index, err)
		}
		if decoded.GetMsg() != msg {
			t.Fatalf("body %d message = %q, want %q", index, decoded.GetMsg(), msg)
		}
	}
	checkBody(0, "body/gamma", "gamma", true)
	checkBody(1, "body/missing", "", false)
	checkBody(2, "body/alpha", "alpha", true)
	checkBody(3, "body/alpha", "alpha", true)

	// Check the condition before continuing.
	if len(records) != 1 {
		t.Fatalf("expected one operation record, got %d", len(records))
	}
	record := records[0]
	if record.Name != "GetObjectBodiesBatch" {
		t.Fatalf("record name = %q", record.Name)
	}
	if record.StartKeyCount != 4 || record.ResultObjectCount != 3 {
		t.Fatalf("unexpected object counts: %+v", record)
	}
}

func TestWorldStateResourceLookupGraphQuadsBatchUsesOwnerOperation(t *testing.T) {

	// Get ctx via context.Background.
	ctx := context.Background()

	// Get graphQuad via world.NewGraphQuadWithKeys.
	graphQuad := world.NewGraphQuadWithKeys("owner-batch/a", "<owner-batch-rel>", "owner-batch/b", "")
	ws := &worldStateOwnerBatchTestState{
		results: [][]world.GraphQuad{{graphQuad}},
	}
	resource := resource_world.NewMount(nil, nil, nil).NewWorldStateResource(ws)
	resp, err := resource.LookupGraphQuadsBatch(ctx, &s4wave_world.LookupGraphQuadsBatchRequest{
		Filters: []*quad.Quad{
			{
				Subject:   graphQuad.GetSubject(),
				Predicate: graphQuad.GetPredicate(),
			},
		},
		LimitPerFilter: 10,
	})

	// Abort on the error.
	if err != nil {
		t.Fatal(err.Error())
	}
	if ws.lookupCalls != 0 {
		t.Fatalf("expected resource to use owner batch operation, got %d primitive lookups", ws.lookupCalls)
	}
	if ws.batchCalls != 1 {
		t.Fatalf("expected one owner batch call, got %d", ws.batchCalls)
	}
	if ws.limit != 10 || len(ws.filters) != 1 || ws.filters[0].GetSubject() != graphQuad.GetSubject() {
		t.Fatalf("unexpected owner batch request: limit=%d filters=%#v", ws.limit, ws.filters)
	}
	if len(resp.GetResults()) != 1 || len(resp.GetResults()[0].GetQuads()) != 1 {
		t.Fatalf("unexpected owner batch response: %#v", resp.GetResults())
	}
}

func TestWorldStateResourceOperationObserverQueryGraphPath(t *testing.T) {

	// Get ctx via context.Background.
	ctx := context.Background()

	// Get tb and tbCleanup from setupWorldTestbed.
	tb, tbCleanup := setupWorldTestbed(ctx, t)
	defer tbCleanup()

	// Iterate the test cases.
	for _, key := range []string{"operation-path/a", "operation-path/b", "operation-path/c"} {
		{
			createdObject, err := tb.WorldState.CreateObject(ctx, key, nil)
			world.ReleaseObjectState(createdObject)
			if err != nil {
				t.Fatal(err.Error())
			}
		}
	}
	for _, edge := range [][2]string{
		{"operation-path/a", "operation-path/b"},
		{"operation-path/b", "operation-path/c"},
	} {
		if err := tb.WorldState.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(edge[0], "<operation-path-rel>", edge[1], "")); err != nil {
			t.Fatal(err.Error())
		}
	}

	// Perform the action.
	var records []resource_world.WorldStateOperationRecord
	resource := resource_world.NewMount(nil, nil, nil, resource_world.WithWorldStateOperationObserver(func(record resource_world.WorldStateOperationRecord) {
		records = append(records, record)
	})).NewWorldStateResource(tb.WorldState)
	resourceCtx := &worldStateOperationResourceContext{ctx: ctx}
	resp, err := resource.QueryGraphPath(resource_server.WithResourceClientContext(ctx, resourceCtx), &s4wave_world.QueryGraphPathRequest{
		StartKeys: []string{"operation-path/a"},
		Steps: []*s4wave_world.GraphPathStep{
			{
				Direction: s4wave_world.GraphPathDirection_GRAPH_PATH_DIRECTION_OUT,
				Predicate: "<operation-path-rel>",
				Limit:     10,
			},
			{
				Direction: s4wave_world.GraphPathDirection_GRAPH_PATH_DIRECTION_OUT,
				Predicate: "<operation-path-rel>",
				Limit:     10,
			},
		},
		ResultLimit:  10,
		IncludeQuads: true,
		PageSize:     1,
	})
	if err != nil {
		t.Fatal(err.Error())
	}
	if resp.GetResourceId() != 1 {
		t.Fatalf("resource id = %d, want 1", resp.GetResourceId())
	}
	if len(records) != 1 {
		t.Fatalf("expected one operation record, got %d", len(records))
	}

	// Record record.
	record := records[0]
	if record.Name != "QueryGraphPath" {
		t.Fatalf("record name = %q", record.Name)
	}
	if record.StartKeyCount != 1 || record.StepCount != 2 || record.Limit != 10 || record.PageSize != 1 {
		t.Fatalf("unexpected request counts: %+v", record)
	}
	if record.ResultObjectCount != 1 || record.ResultQuadCount != 2 || !record.ResourceCreated {
		t.Fatalf("unexpected result counts: %+v", record)
	}
	if record.Duration <= 0 {
		t.Fatalf("expected positive duration, got %s", record.Duration)
	}
	if record.Error != "" {
		t.Fatalf("unexpected error record: %+v", record)
	}
	resourceCtx.ReleaseResource(resp.GetResourceId())
}

func TestEngineResourceOperationObserverPropagatesToTransactions(t *testing.T) {

	// Get ctx via context.Background.
	ctx := context.Background()

	// Get tb and tbCleanup from setupWorldTestbed.
	tb, tbCleanup := setupWorldTestbed(ctx, t)
	defer tbCleanup()

	// Perform the action.
	var records []resource_world.WorldStateOperationRecord
	engineResource := resource_world.NewMount(nil, nil, nil, resource_world.WithWorldStateOperationObserver(func(record resource_world.WorldStateOperationRecord) {
		records = append(records, record)
	})).NewEngineResource(tb.Engine, nil)
	resourceCtx := &worldStateOperationResourceContext{ctx: ctx}
	ctx = resource_server.WithResourceClientContext(ctx, resourceCtx)

	// Get writeResp and err via engineResource.NewTransaction.
	writeResp, err := engineResource.NewTransaction(ctx, &s4wave_world.NewTransactionRequest{Write: true})
	if err != nil {
		t.Fatal(err.Error())
	}
	writeClient, err := resourceCtx.GetAttachedResource(writeResp.GetResourceId())
	if err != nil {
		t.Fatal(err.Error())
	}
	writeWorld := s4wave_world.NewSRPCWorldStateResourceServiceClient(writeClient)

	// Get writeTx via s4wave_world.NewSRPCTxResourceServiceClient.
	writeTx := s4wave_world.NewSRPCTxResourceServiceClient(writeClient)
	for _, key := range []string{"engine-observer/a", "engine-observer/b"} {
		resp, err := writeWorld.CreateObject(ctx, &s4wave_world.CreateObjectRequest{ObjectKey: key})
		if err != nil {
			t.Fatal(err.Error())
		}
		resourceCtx.ReleaseResource(resp.GetResourceId())
	}
	graphQuad := world.NewGraphQuadWithKeys("engine-observer/a", "<engine-observer-rel>", "engine-observer/b", "")
	if _, err := writeWorld.SetGraphQuad(ctx, &s4wave_world.SetGraphQuadRequest{
		Quad: &quad.Quad{
			Subject:   graphQuad.GetSubject(),
			Predicate: graphQuad.GetPredicate(),
			Obj:       graphQuad.GetObj(),
		},
	}); err != nil {
		t.Fatal(err.Error())
	}
	if err := s4wave_world.CommitRemote(ctx, writeTx); err != nil {
		t.Fatal(err.Error())
	}
	resourceCtx.ReleaseResource(writeResp.GetResourceId())

	// Get readResp and err via engineResource.NewTransaction.
	readResp, err := engineResource.NewTransaction(ctx, &s4wave_world.NewTransactionRequest{})
	if err != nil {
		t.Fatal(err.Error())
	}
	defer resourceCtx.ReleaseResource(readResp.GetResourceId())

	// Get readClient and err via resourceCtx.GetAttachedResource.
	readClient, err := resourceCtx.GetAttachedResource(readResp.GetResourceId())
	if err != nil {
		t.Fatal(err.Error())
	}
	readWorld := s4wave_world.NewSRPCWorldStateResourceServiceClient(readClient)
	resp, err := readWorld.LookupGraphQuadsBatch(ctx, &s4wave_world.LookupGraphQuadsBatchRequest{
		Filters: []*quad.Quad{
			{
				Subject:   graphQuad.GetSubject(),
				Predicate: graphQuad.GetPredicate(),
			},
		},
		LimitPerFilter: 10,
	})
	if err != nil {
		t.Fatal(err.Error())
	}

	// Check the condition before continuing.
	if len(resp.GetResults()) != 1 || len(resp.GetResults()[0].GetQuads()) != 1 {
		t.Fatalf("expected one propagated transaction result, got %#v", resp.GetResults())
	}
	if len(records) != 1 {
		t.Fatalf("expected one operation record, got %d", len(records))
	}
	record := records[0]
	if record.Name != "LookupGraphQuadsBatch" || record.FilterCount != 1 || record.Limit != 10 {
		t.Fatalf("unexpected propagated record request counts: %+v", record)
	}
	if record.ResultSetCount != 1 || record.ResultQuadCount != 1 || record.Error != "" {
		t.Fatalf("unexpected propagated record result counts: %+v", record)
	}
}

type worldStateOperationResourceContext struct {
	ctx      context.Context
	mtx      sync.Mutex
	nextID   uint32
	releases map[uint32]func()
	invokers map[uint32]srpc.Invoker
}

func (c *worldStateOperationResourceContext) Context() context.Context {
	return c.ctx
}

func (c *worldStateOperationResourceContext) AddResource(mux srpc.Invoker, releaseFn func()) (uint32, error) {
	return c.AddResourceValue(mux, nil, releaseFn)
}

func (c *worldStateOperationResourceContext) AddResourceValue(mux srpc.Invoker, _ any, releaseFn func()) (uint32, error) {
	// Guard resource registration maps against concurrent release and lookup.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.releases == nil {
		c.releases = make(map[uint32]func())
	}
	if c.invokers == nil {
		c.invokers = make(map[uint32]srpc.Invoker)
	}
	if releaseFn == nil {
		releaseFn = func() {}
	}

	// Assign a new resource ID and store its release and invoker hooks.
	c.nextID++
	c.releases[c.nextID] = releaseFn
	c.invokers[c.nextID] = mux
	return c.nextID, nil
}

func (c *worldStateOperationResourceContext) ReleaseResource(resourceID uint32) bool {
	// Remove the resource entry under the lock before invoking its release hook.
	c.mtx.Lock()
	releaseFn, ok := c.releases[resourceID]
	if !ok {
		c.mtx.Unlock()
		return false
	}
	delete(c.releases, resourceID)
	delete(c.invokers, resourceID)
	c.mtx.Unlock()
	releaseFn()
	return true
}

func (c *worldStateOperationResourceContext) GetResourceValue(uint32) (any, error) {
	return nil, resource.ErrResourceNotFound
}

func (c *worldStateOperationResourceContext) GetAttachedResource(resourceID uint32) (srpc.Client, error) {
	// Snapshot the attached invoker under the lock.
	c.mtx.Lock()
	mux, ok := c.invokers[resourceID]
	c.mtx.Unlock()
	if !ok {
		return nil, resource.ErrResourceNotFound
	}
	return srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))), nil
}

// _ is a type assertion
var _ resource_server.ResourceClientContext = (*worldStateOperationResourceContext)(nil)

type worldStateOwnerBatchTestState struct {
	world.WorldState

	filters     []world.GraphQuad
	limit       uint32
	results     [][]world.GraphQuad
	lookupCalls int
	batchCalls  int
}

func (s *worldStateOwnerBatchTestState) LookupGraphQuads(ctx context.Context, filter world.GraphQuad, limit uint32) ([]world.GraphQuad, error) {
	s.lookupCalls++
	return nil, nil
}

func (s *worldStateOwnerBatchTestState) LookupGraphQuadsBatch(ctx context.Context, filters []world.GraphQuad, limitPerFilter uint32) ([][]world.GraphQuad, error) {
	s.batchCalls++
	s.filters = filters
	s.limit = limitPerFilter
	return s.results, nil
}

// TestWorldStateBasicOperations tests basic WorldState operations using the SDK.
func TestWorldStateBasicOperations(t *testing.T) {

	// Get ctx via context.Background.
	ctx := context.Background()

	// Get tb and tbCleanup from setupWorldTestbed.
	tb, tbCleanup := setupWorldTestbed(ctx, t)
	defer tbCleanup()

	// Run the CreateAndGetObject subtest.
	t.Run("CreateAndGetObject", func(t *testing.T) {

		// Get _, engine and cleanup from setupWorldResourceClient.
		_, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
		defer cleanup()

		// Get tx and err via engine.NewTransaction.
		tx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}
		defer tx.Release()

		// Set the object key objKey.
		objKey := "test-object-" + t.Name()
		rootRef := &bucket.ObjectRef{}

		// Get obj and err via tx.CreateObject.
		obj, err := tx.CreateObject(ctx, objKey, rootRef)
		defer world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatalf("CreateObject failed: %v", err)
		}

		// Get key via obj.GetKey.
		key := obj.GetKey()
		if key != objKey {
			t.Fatalf("expected key %q, got %q", objKey, key)
		}

		// Get retrievedObj, found, and err via tx.GetObject.
		retrievedObj, found, err := tx.GetObject(ctx, objKey)
		defer world.ReleaseObjectState(retrievedObj)
		if err != nil {
			t.Fatalf("GetObject failed: %v", err)
		}
		if !found {
			t.Fatal("object not found")
		}

		// Get retrievedKey via retrievedObj.GetKey.
		retrievedKey := retrievedObj.GetKey()
		if retrievedKey != objKey {
			t.Fatalf("expected retrieved key %q, got %q", objKey, retrievedKey)
		}

		// Log the result with Logf.
		t.Logf("Successfully created and retrieved object with key: %s", objKey)
	})

	// Run the GetNonexistentObject subtest.
	t.Run("GetNonexistentObject", func(t *testing.T) {

		// Get _, engine and cleanup from setupWorldResourceClient.
		_, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
		defer cleanup()

		// Get tx and err via engine.NewTransaction.
		tx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}
		defer tx.Release()

		// Get obj, found, and err via tx.GetObject.
		obj, found, err := tx.GetObject(ctx, "nonexistent-key")
		if err != nil {
			t.Fatalf("GetObject failed: %v", err)
		}
		if found {
			t.Fatal("expected object not found, but found=true")
		}
		if obj != nil {
			t.Fatal("expected nil object for not found")
		}

		// Log.
		t.Log("Correctly returned not found for nonexistent object")
	})

	// Run the DeleteObject subtest.
	t.Run("DeleteObject", func(t *testing.T) {

		// Get _, engine and cleanup from setupWorldResourceClient.
		_, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
		defer cleanup()

		// Get tx and err via engine.NewTransaction.
		tx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}
		defer tx.Release()

		// Set the object key objKey.
		objKey := "test-delete-" + t.Name()
		rootRef := &bucket.ObjectRef{}

		// Perform the action.
		var createdObject world.ObjectState
		createdObject, err = tx.CreateObject(ctx, objKey, rootRef)
		world.ReleaseObjectState(createdObject)
		if err != nil {
			t.Fatalf("CreateObject failed: %v", err)
		}

		// Get deleted and err via tx.DeleteObject.
		deleted, err := tx.DeleteObject(ctx, objKey)
		if err != nil {
			t.Fatalf("DeleteObject failed: %v", err)
		}
		if !deleted {
			t.Fatal("expected deleted=true")
		}

		// Get objectState, found, and err via tx.GetObject.
		objectState, found, err := tx.GetObject(ctx, objKey)
		world.ReleaseObjectState(objectState)
		if err != nil {
			t.Fatalf("GetObject after delete failed: %v", err)
		}
		if found {
			t.Fatal("expected object not found after delete")
		}

		// Log the result with Logf.
		t.Logf("Successfully deleted object: %s", objKey)
	})

	// Run the GetReadOnly subtest.
	t.Run("GetReadOnly", func(t *testing.T) {

		// Get _, engine and cleanup from setupWorldResourceClient.
		_, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
		defer cleanup()

		// Get tx and err via engine.NewTransaction.
		tx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}
		defer tx.Release()

		// Get readOnly via tx.GetReadOnly.
		readOnly := tx.GetReadOnly()
		if readOnly {
			t.Fatal("expected read-write transaction, got read-only")
		}

		// Log.
		t.Log("Correctly returned read-only status")
	})

	// Run the GetSeqno subtest.
	t.Run("GetSeqno", func(t *testing.T) {

		// Get _, engine and cleanup from setupWorldResourceClient.
		_, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
		defer cleanup()

		// Get tx and err via engine.NewTransaction.
		tx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}
		defer tx.Release()

		// Get seqno and err via tx.GetSeqno.
		seqno, err := tx.GetSeqno(ctx)
		if err != nil {
			t.Fatalf("GetSeqno failed: %v", err)
		}

		// Log the result with Logf.
		t.Logf("Current seqno: %d", seqno)
	})

	// Run the BuildStorageCursorOnTx subtest.
	t.Run("BuildStorageCursorOnTx", func(t *testing.T) {

		// Get resClient, engine and cleanup from
		// setupWorldResourceClient.
		resClient, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
		defer cleanup()

		// Get tx and err via engine.NewTransaction.
		tx, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}
		defer tx.Release()

		// Get cursorResourceId and err via tx.BuildStorageCursor.
		cursorResourceId, err := tx.BuildStorageCursor(ctx)
		if err != nil {
			t.Fatalf("BuildStorageCursor failed: %v", err)
		}

		// Check the condition before continuing.
		if cursorResourceId == 0 {
			t.Fatal("expected non-zero cursor resource ID")
		}

		// Get cursorRef via resClient.CreateResourceReference.
		cursorRef := resClient.CreateResourceReference(cursorResourceId)
		defer cursorRef.Release()

		// Log the result with Logf.
		t.Logf("Successfully built storage cursor from transaction, resource_id: %d", cursorResourceId)
	})

	// Run the BuildStorageCursorOnEngine subtest.
	t.Run("BuildStorageCursorOnEngine", func(t *testing.T) {

		// Get resClient, engine and cleanup from
		// setupWorldResourceClient.
		resClient, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
		defer cleanup()

		// Get cursorResourceId and err via engine.BuildStorageCursor.
		cursorResourceId, err := engine.BuildStorageCursor(ctx)
		if err != nil {
			t.Fatalf("BuildStorageCursor failed: %v", err)
		}

		// Check the condition before continuing.
		if cursorResourceId == 0 {
			t.Fatal("expected non-zero cursor resource ID")
		}

		// Get cursorRef via resClient.CreateResourceReference.
		cursorRef := resClient.CreateResourceReference(cursorResourceId)
		defer cursorRef.Release()

		// Log the result with Logf.
		t.Logf("Successfully built storage cursor from engine, resource_id: %d", cursorResourceId)
	})

	// Run the AccessWorldStateOnTx subtest.
	t.Run("AccessWorldStateOnTx", func(t *testing.T) {

		// Get resClient, engine and cleanup from
		// setupWorldResourceClient.
		resClient, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
		defer cleanup()

		// Get tx and err via engine.NewTransaction.
		tx, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatalf("NewTransaction failed: %v", err)
		}
		defer tx.Release()

		// Get cursorResourceId and err via tx.AccessWorldState.
		cursorResourceId, err := tx.AccessWorldState(ctx, nil)
		if err != nil {
			t.Fatalf("AccessWorldState failed: %v", err)
		}

		// Check the condition before continuing.
		if cursorResourceId == 0 {
			t.Fatal("expected non-zero cursor resource ID")
		}

		// Get cursorRef via resClient.CreateResourceReference.
		cursorRef := resClient.CreateResourceReference(cursorResourceId)
		defer cursorRef.Release()

		// Log the result with Logf.
		t.Logf("Successfully accessed world state from transaction, resource_id: %d", cursorResourceId)
	})

	// Run the AccessWorldStateOnEngine subtest.
	t.Run("AccessWorldStateOnEngine", func(t *testing.T) {

		// Get resClient, engine and cleanup from
		// setupWorldResourceClient.
		resClient, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
		defer cleanup()

		// Get cursorResourceId and err via engine.AccessWorldState.
		cursorResourceId, err := engine.AccessWorldState(ctx, nil)
		if err != nil {
			t.Fatalf("AccessWorldState failed: %v", err)
		}

		// Check the condition before continuing.
		if cursorResourceId == 0 {
			t.Fatal("expected non-zero cursor resource ID")
		}

		// Get cursorRef via resClient.CreateResourceReference.
		cursorRef := resClient.CreateResourceReference(cursorResourceId)
		defer cursorRef.Release()

		// Log the result with Logf.
		t.Logf("Successfully accessed world state from engine, resource_id: %d", cursorResourceId)
	})
}

func TestEngineWorldRootSnapshots(t *testing.T) {

	// Get ctx via context.Background.
	ctx := context.Background()

	// Get tb and tbCleanup from setupWorldTestbed.
	tb, tbCleanup := setupWorldTestbed(ctx, t)
	defer tbCleanup()

	// Get _, engine and cleanup from setupWorldResourceClient.
	_, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
	defer cleanup()

	// Get initial and err via engine.GetWorldRootSnapshot.
	initial, err := engine.GetWorldRootSnapshot(ctx)
	if err != nil {
		t.Fatalf("GetWorldRootSnapshot failed: %v", err)
	}
	if initial.GetRootRef().GetBucketId() == "" {
		t.Fatalf("initial root bucket id is empty: %#v", initial.GetRootRef())
	}
	if initial.GetEngineInfo().GetEngineId() == "" || initial.GetEngineInfo().GetBucketId() == "" {
		t.Fatalf("missing engine info: %#v", initial.GetEngineInfo())
	}
	if initial.GetEngineInfo().GetBucketId() != initial.GetRootRef().GetBucketId() {
		t.Fatalf("engine bucket %q differs from root bucket %q", initial.GetEngineInfo().GetBucketId(), initial.GetRootRef().GetBucketId())
	}
	if initial.GetStorageVolumeId() == "" {
		t.Fatal("storage volume id is empty")
	}

	// Get readTx and err via engine.NewTransaction.
	readTx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatalf("NewTransaction(read) failed: %v", err)
	}
	readTx.Release()
	afterReadOnly, err := engine.GetWorldRootSnapshot(ctx)
	if err != nil {
		t.Fatalf("GetWorldRootSnapshot after read-only tx failed: %v", err)
	}
	if afterReadOnly.GetSeqno() != initial.GetSeqno() || !afterReadOnly.GetRootRef().EqualsRef(initial.GetRootRef()) {
		t.Fatalf("read-only transaction changed root: before=%#v after=%#v", initial, afterReadOnly)
	}

	// Get stream and err via engine.WatchWorldRootSnapshots.
	stream, err := engine.WatchWorldRootSnapshots(ctx)
	if err != nil {
		t.Fatalf("WatchWorldRootSnapshots failed: %v", err)
	}
	watchedInitial, err := stream.Recv()
	if err != nil {
		t.Fatalf("initial root snapshot recv failed: %v", err)
	}
	if watchedInitial.GetSeqno() != initial.GetSeqno() || !watchedInitial.GetRootRef().EqualsRef(initial.GetRootRef()) {
		t.Fatalf("initial stream snapshot mismatch: get=%#v watch=%#v", initial, watchedInitial)
	}

	// Get writeTx and err via engine.NewTransaction.
	writeTx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatalf("NewTransaction(write) failed: %v", err)
	}
	obj, err := writeTx.CreateObject(ctx, "root-snapshot/object", &bucket.ObjectRef{})
	defer world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatalf("CreateObject failed: %v", err)
	}
	if _, err := obj.IncrementRev(ctx); err != nil {
		t.Fatalf("IncrementRev failed: %v", err)
	}
	if err := writeTx.Commit(ctx); err != nil {
		t.Fatalf("Commit failed: %v", err)
	}
	writeTx.Release()

	// Get next and err via stream.Recv.
	next, err := stream.Recv()
	if err != nil {
		t.Fatalf("next root snapshot recv failed: %v", err)
	}
	if next.GetSeqno() <= initial.GetSeqno() {
		t.Fatalf("root snapshot seqno did not advance: before=%d after=%d", initial.GetSeqno(), next.GetSeqno())
	}
	if next.GetRootRef().EqualsRef(initial.GetRootRef()) {
		t.Fatalf("root snapshot ref did not advance: before=%#v after=%#v", initial.GetRootRef(), next.GetRootRef())
	}

	// Get current and err via engine.GetWorldRootSnapshot.
	current, err := engine.GetWorldRootSnapshot(ctx)
	if err != nil {
		t.Fatalf("GetWorldRootSnapshot after write failed: %v", err)
	}
	if current.GetSeqno() != next.GetSeqno() || !current.GetRootRef().EqualsRef(next.GetRootRef()) {
		t.Fatalf("get/watch root mismatch: get=%#v watch=%#v", current, next)
	}
}

// TestWatchWorldState tests the reactive WorldState watch functionality.
func TestWatchWorldState(t *testing.T) {

	// Get ctx via context.Background.
	ctx := context.Background()

	// Get tb and tbCleanup from setupWorldTestbed.
	tb, tbCleanup := setupWorldTestbed(ctx, t)
	defer tbCleanup()

	// Run the ReceivesInitialResourceId subtest.
	t.Run("ReceivesInitialResourceId", func(t *testing.T) {

		// Get _, engine and cleanup from setupWorldResourceClient.
		_, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
		defer cleanup()

		// Get stream and err via engine.WatchWorldState.
		stream, err := engine.WatchWorldState(ctx)
		if err != nil {
			t.Fatalf("WatchWorldState failed: %v", err)
		}

		// Get msg and err via stream.Recv.
		msg, err := stream.Recv()
		if err != nil {
			t.Fatalf("Recv failed: %v", err)
		}

		// Check the condition before continuing.
		if msg.ResourceId == 0 {
			t.Fatal("expected non-zero resource_id")
		}

		// Log the result with Logf.
		t.Logf("Received initial resource_id: %d", msg.ResourceId)
	})

	// Run the DetectsObjectChanges subtest.
	t.Run("DetectsObjectChanges", func(t *testing.T) {

		// Get resClient, engine and cleanup from
		// setupWorldResourceClient.
		resClient, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
		defer cleanup()

		// Get stream and err via engine.WatchWorldState.
		stream, err := engine.WatchWorldState(ctx)
		if err != nil {
			t.Fatalf("WatchWorldState failed: %v", err)
		}

		// Get initialMsg and err via stream.Recv.
		initialMsg, err := stream.Recv()
		if err != nil {
			t.Fatalf("Recv failed: %v", err)
		}
		t.Logf("Initial resource_id: %d", initialMsg.ResourceId)

		// Get the tracked WorldState for object access.
		trackedRef := resClient.CreateResourceReference(initialMsg.ResourceId)
		defer trackedRef.Release()

		// Get trackedWs and err via s4wave_world.NewWorldState.
		trackedWs, err := s4wave_world.NewWorldState(resClient, trackedRef, false)
		if err != nil {
			t.Fatalf("NewWorldState failed: %v", err)
		}

		// Access an object through the tracked WorldState to register
		// tracking
		objKey := "test-watch-object-" + t.Name()
		objectState, found, err := trackedWs.GetObject(ctx, objKey)
		world.ReleaseObjectState(objectState)
		if err != nil {
			t.Fatalf("GetObject failed: %v", err)
		}
		if found {
			t.Fatal("expected object not found initially")
		}

		// Create a NEW write transaction for making changes
		writeTx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction for write failed: %v", err)
		}
		defer writeTx.Release()

		// Make changes through the write transaction
		obj, err := writeTx.CreateObject(ctx, objKey, &bucket.ObjectRef{})
		defer world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatalf("CreateObject failed: %v", err)
		}

		// Get _ and err via obj.IncrementRev.
		_, err = obj.IncrementRev(ctx)
		if err != nil {
			t.Fatalf("IncrementRev failed: %v", err)
		}

		// Commit the write transaction
		err = writeTx.Commit(ctx)
		if err != nil {
			t.Fatalf("Commit failed: %v", err)
		}

		// Watch should detect changes
		changeMsg, err := stream.Recv()
		if err != nil {
			t.Fatalf("Recv after change failed: %v", err)
		}

		// Check the condition before continuing.
		if changeMsg.ResourceId == initialMsg.ResourceId {
			t.Fatal("expected different resource_id after change")
		}

		// Log the result with Logf.
		t.Logf("Detected change - new resource_id: %d", changeMsg.ResourceId)
	})

	// Run the ContextCancellation subtest.
	t.Run("ContextCancellation", func(t *testing.T) {

		// Get _, engine and cleanup from setupWorldResourceClient.
		_, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
		defer cleanup()

		// Get watchCtx and watchCancel via context.WithCancel.
		watchCtx, watchCancel := context.WithCancel(ctx)

		// Get stream and err via engine.WatchWorldState.
		stream, err := engine.WatchWorldState(watchCtx)
		if err != nil {
			t.Fatalf("WatchWorldState failed: %v", err)
		}

		// Get _ and err via stream.Recv.
		_, err = stream.Recv()
		if err != nil {
			t.Fatalf("Recv failed: %v", err)
		}

		// Call watchCancel.
		watchCancel()

		// Get _ and err via stream.Recv.
		_, err = stream.Recv()
		if err == nil {
			t.Fatal("expected error after context cancellation")
		}
		if err != io.EOF && err != context.Canceled {
			t.Logf("Got expected error: %v", err)
		}

		// Log.
		t.Log("Correctly handled context cancellation")
	})

	// Run the UniqueResourceIds subtest.
	t.Run("UniqueResourceIds", func(t *testing.T) {

		// Get resClient, engine and cleanup from
		// setupWorldResourceClient.
		resClient, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
		defer cleanup()

		// Get stream and err via engine.WatchWorldState.
		stream, err := engine.WatchWorldState(ctx)
		if err != nil {
			t.Fatalf("WatchWorldState failed: %v", err)
		}

		// Get msg1 and err via stream.Recv.
		msg1, err := stream.Recv()
		if err != nil {
			t.Fatalf("Recv failed: %v", err)
		}

		// Check the condition before continuing.
		if msg1.ResourceId == 0 {
			t.Fatal("expected non-zero initial resource_id")
		}
		t.Logf("Received initial resource_id: %d", msg1.ResourceId)

		// Record seenIds.
		seenIds := map[uint32]bool{msg1.ResourceId: true}

		// Get trackedRef via resClient.CreateResourceReference.
		trackedRef := resClient.CreateResourceReference(msg1.ResourceId)
		defer trackedRef.Release()
		trackedWs, err := s4wave_world.NewWorldState(resClient, trackedRef, false)
		if err != nil {
			t.Fatalf("NewWorldState failed: %v", err)
		}

		// Iterate the test cases.
		for i := range 3 {
			objKey := fmt.Sprintf("test-unique-%s-%d", t.Name(), i)

			// Access an object through the tracked WorldState to
			// register tracking
			objectState, _, err := trackedWs.GetObject(ctx, objKey)
			world.ReleaseObjectState(objectState)
			if err != nil {
				t.Fatalf("GetObject failed: %v", err)
			}

			// Create a NEW write transaction for each change
			writeTx, err := engine.NewTransaction(ctx, true)
			if err != nil {
				t.Fatalf("NewTransaction for write failed: %v", err)
			}

			obj, err := writeTx.CreateObject(ctx, objKey, &bucket.ObjectRef{})
			if err != nil {
				world.ReleaseObjectState(obj)
				writeTx.Release()
				t.Fatalf("CreateObject failed: %v", err)
			}

			_, err = obj.IncrementRev(ctx)
			world.ReleaseObjectState(obj)
			if err != nil {
				writeTx.Release()
				t.Fatalf("IncrementRev failed: %v", err)
			}

			// Commit the write transaction
			err = writeTx.Commit(ctx)
			if err != nil {
				writeTx.Release()
				t.Fatalf("Commit failed: %v", err)
			}
			writeTx.Release()

			msg, err := stream.Recv()
			if err != nil {
				t.Fatalf("Recv failed: %v", err)
			}

			if seenIds[msg.ResourceId] {
				t.Fatalf("duplicate resource_id: %d", msg.ResourceId)
			}
			seenIds[msg.ResourceId] = true
			t.Logf("Received unique resource_id %d after change %d", msg.ResourceId, i+1)

			trackedRef.Release()
			trackedRef = resClient.CreateResourceReference(msg.ResourceId)
			trackedWs, err = s4wave_world.NewWorldState(resClient, trackedRef, false)
			if err != nil {
				t.Fatalf("NewWorldState failed: %v", err)
			}
		}

		// Check the condition before continuing.
		if len(seenIds) != 4 {
			t.Fatalf("expected 4 unique resource_ids, got %d", len(seenIds))
		}

		// Log.
		t.Log("Successfully received unique resource IDs for each change")
	})
}

// TestWatchWorldStateWaitsForRelease checks that a client reading slower than
// the World changes keeps its snapshot until it releases it, and that the next
// snapshot covers every change made meanwhile.
func TestWatchWorldStateWaitsForRelease(t *testing.T) {
	// Open a paced watch over a resource client.
	ctx := t.Context()
	tb, tbCleanup := setupWorldTestbed(ctx, t)
	defer tbCleanup()
	resClient, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
	defer cleanup()
	rpc, err := engine.GetResourceRef().GetClient()
	if err != nil {
		t.Fatal(err)
	}
	stream, err := s4wave_world.NewSRPCWatchWorldStateResourceServiceClient(rpc).WatchWorldState(ctx, &s4wave_world.WatchWorldStateRequest{WaitForRelease: true})
	if err != nil {
		t.Fatal(err)
	}

	// openNext takes the next snapshot from the stream.
	openNext := func() (*s4wave_world.WorldState, func()) {
		t.Helper()
		msg, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		ref := resClient.CreateResourceReference(msg.GetResourceId())
		ws, err := s4wave_world.NewWorldState(resClient, ref, false)
		if err != nil {
			t.Fatal(err)
		}
		return ws, ref.Release
	}

	// Read the counted keys on the first snapshot between commits that each
	// change something it read.
	const commits = 20
	key := func(i int) string { return fmt.Sprintf("paced-%d", i) }
	ws, release := openNext()
	start, err := ws.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range commits {
		// Read the key, then commit it on the live World.
		held, found, err := ws.GetObject(ctx, key(i))
		world.ReleaseObjectState(held)
		if err != nil || found {
			t.Fatalf("read %d on the held snapshot: found=%v err=%v", i, found, err)
		}
		tx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		obj, err := tx.CreateObject(ctx, key(i), &bucket.ObjectRef{})
		world.ReleaseObjectState(obj)
		if err == nil {
			err = tx.Commit(ctx)
		}
		tx.Release()
		if err != nil {
			t.Fatal(err)
		}

		// The snapshot still reads as it did, at its own revision.
		if seqno, err := ws.GetSeqno(ctx); err != nil || seqno != start {
			t.Fatalf("held snapshot after commit %d: seqno=%d want %d err=%v", i, seqno, start, err)
		}
	}
	release()

	// One snapshot covers all the commits.
	ws, release = openNext()
	defer release()
	obj, found, err := ws.GetObject(ctx, key(commits-1))
	world.ReleaseObjectState(obj)
	if err != nil || !found {
		t.Fatalf("read the last commit: found=%v err=%v", found, err)
	}
	if seqno, err := ws.GetSeqno(ctx); err != nil || seqno < start+commits {
		t.Fatalf("next snapshot: seqno=%d want at least %d err=%v", seqno, start+commits, err)
	}
}

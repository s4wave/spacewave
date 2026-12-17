package s4wave_worldop_registry

import (
	"context"
	"sync"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// testOpTypeID is the type ID of the operation the tests decode.
const testOpTypeID = "test/worldop"

// testObjectKey is the key of the attached object in the tests.
const testObjectKey = "test/object"

// testOp is an operation whose data selects its outcome: "ok", "reject" or
// "syserr". It reads the attached state once, so the call crosses the client.
type testOp struct {
	mode string
}

// MarshalVT returns the mode as the operation data.
func (o *testOp) MarshalVT() ([]byte, error) { return []byte(o.mode), nil }

// UnmarshalVT reads the mode from the operation data.
func (o *testOp) UnmarshalVT(data []byte) error {
	o.mode = string(data)
	return nil
}

// TypeID returns testOpTypeID.
func (o *testOp) TypeID() string { return testOpTypeID }

// ApplyWorldOp reads the World's seqno, then reports the outcome of the mode.
func (o *testOp) ApplyWorldOp(ctx context.Context, _ *logrus.Entry, ws world.WorldState, _ peer.ID) (bool, error) {
	if _, err := ws.GetSeqno(ctx); err != nil {
		return false, err
	}
	return o.outcome()
}

// ApplyWorldObjectOp reads the object's mod seqno, then reports the outcome of
// the mode.
func (o *testOp) ApplyWorldObjectOp(ctx context.Context, _ *logrus.Entry, os world.ObjectState, _ peer.ID) (bool, error) {
	if _, err := os.GetModSeqno(ctx); err != nil {
		return false, err
	}
	return o.outcome()
}

// outcome returns the result the mode selects.
func (o *testOp) outcome() (bool, error) {
	switch o.mode {
	case "reject":
		return false, &world.OperationRejection{Code: "test/rejected", Message: "rejected for test"}
	case "syserr":
		return true, nil
	}
	return false, nil
}

// testLookup constructs a testOp for testOpTypeID.
func testLookup(_ context.Context, typeID string) (world.Operation, error) {
	if typeID != testOpTypeID {
		return nil, world.ErrUnhandledOp
	}
	return &testOp{}, nil
}

// fakeWorldState serves the World state calls the tests make.
type fakeWorldState struct {
	s4wave_world.SRPCWorldStateResourceServiceServer
}

// GetSeqno reports seqno 7.
func (fakeWorldState) GetSeqno(context.Context, *s4wave_world.GetSeqnoRequest) (*s4wave_world.GetSeqnoResponse, error) {
	return &s4wave_world.GetSeqnoResponse{Seqno: 7}, nil
}

// fakeObjectState serves the object state calls the tests make.
type fakeObjectState struct {
	s4wave_world.SRPCObjectStateResourceServiceServer
	// key is the key GetKey reports.
	key string
}

// GetKey reports the configured key.
func (f fakeObjectState) GetKey(context.Context, *s4wave_world.GetKeyRequest) (*s4wave_world.GetKeyResponse, error) {
	return &s4wave_world.GetKeyResponse{ObjectKey: f.key}, nil
}

// GetModSeqno reports mod seqno 9.
func (fakeObjectState) GetModSeqno(context.Context, *s4wave_world.GetModSeqnoRequest) (*s4wave_world.GetModSeqnoResponse, error) {
	return &s4wave_world.GetModSeqnoResponse{ModSeqno: 9}, nil
}

// fakeResourceContext is a ResourceClientContext whose attached resources are
// in-process SRPC clients. It records the resources released.
type fakeResourceContext struct {
	resource_server.ResourceClientContext
	// client is the attached SRPC client.
	client srpc.Client

	mu       sync.Mutex
	released []uint32
}

// newFakeResourceContext serves a World state and an object state over one
// in-process SRPC client.
func newFakeResourceContext(t *testing.T, objectKey string) *fakeResourceContext {
	t.Helper()

	// Serve the World state and object state on one mux.
	mux := srpc.NewMux()
	if err := s4wave_world.SRPCRegisterWorldStateResourceService(mux, fakeWorldState{}); err != nil {
		t.Fatal(err)
	}
	if err := s4wave_world.SRPCRegisterObjectStateResourceService(mux, fakeObjectState{key: objectKey}); err != nil {
		t.Fatal(err)
	}

	// Connect an in-process client to the mux.
	return &fakeResourceContext{client: srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux)))}
}

// GetAttachedResource returns the in-process client.
func (f *fakeResourceContext) GetAttachedResource(uint32) (srpc.Client, error) {
	return f.client, nil
}

// ReleaseResource records the release.
func (f *fakeResourceContext) ReleaseResource(id uint32) bool {
	// Record the release under the lock.
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released = append(f.released, id)
	return true
}

// releasedIDs returns the resources released so far.
func (f *fakeResourceContext) releasedIDs() []uint32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]uint32(nil), f.released...)
}

// countingClient wraps an SRPC client and counts its unary calls.
type countingClient struct {
	srpc.Client
	mu    sync.Mutex
	calls []string
}

// ExecCall records the method, then performs the call.
func (c *countingClient) ExecCall(ctx context.Context, service, method string, in, out srpc.Message) error {
	// Record the method, then perform the call.
	c.mu.Lock()
	c.calls = append(c.calls, method)
	c.mu.Unlock()
	return c.Client.ExecCall(ctx, service, method, in, out)
}

// callMethods returns the methods called so far.
func (c *countingClient) callMethods() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

// countingCreator wraps a ReferenceCreator so each reference's client counts
// its calls.
type countingCreator struct {
	inner  resource_client.ReferenceCreator
	client *countingClient
	mu     sync.Mutex
	// created lists the resource IDs referenced.
	created []uint32
}

// CreateResourceReference references id through the wrapped creator.
func (c *countingCreator) CreateResourceReference(id uint32) resource_client.ResourceRef {
	c.mu.Lock()
	c.created = append(c.created, id)
	c.mu.Unlock()
	return &countingRef{ResourceRef: c.inner.CreateResourceReference(id), creator: c}
}

// createdIDs returns the resource IDs referenced so far.
func (c *countingCreator) createdIDs() []uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]uint32(nil), c.created...)
}

// countingRef returns a counting client for its resource.
type countingRef struct {
	resource_client.ResourceRef
	creator *countingCreator
}

// GetClient returns the counting client over the resource's client.
func (r *countingRef) GetClient() (srpc.Client, error) {
	inner, err := r.ResourceRef.GetClient()
	if err != nil {
		return nil, err
	}
	r.creator.client.Client = inner
	return r.creator.client, nil
}

// newCountingWrap returns a wrap option function and the creator it builds.
func newCountingWrap() (func(resource_client.ReferenceCreator) resource_client.ReferenceCreator, *countingCreator) {
	creator := &countingCreator{client: &countingClient{}}
	return func(inner resource_client.ReferenceCreator) resource_client.ReferenceCreator {
		creator.inner = inner
		return creator
	}, creator
}

// worldRequest builds an ApplyWorldOp request with mode as the operation data.
func worldRequest(mode string) *ApplyWorldOpRequest {
	return &ApplyWorldOpRequest{OperationTypeId: testOpTypeID, OpData: []byte(mode), AttachedWorldStateResourceId: 11}
}

// objectRequest builds an ApplyWorldObjectOp request with mode as the
// operation data.
func objectRequest(mode string) *ApplyWorldObjectOpRequest {
	return &ApplyWorldObjectOpRequest{
		OperationTypeId:               testOpTypeID,
		OpData:                        []byte(mode),
		AttachedObjectStateResourceId: 12,
		ObjectKey:                     testObjectKey,
	}
}

// TestHandlerDefaultUnchanged checks that NewHandler without options applies
// operations to the attached state as before, with rejections and system
// errors in the response.
func TestHandlerDefaultUnchanged(t *testing.T) {
	// Apply each mode to the World and to the object.
	rc := newFakeResourceContext(t, testObjectKey)
	ctx := resource_server.WithResourceClientContext(context.Background(), rc)
	h := NewHandler(logrus.NewEntry(logrus.New()), testLookup)
	for _, tc := range []struct {
		mode, code string
		sysErr     bool
	}{{"ok", "", false}, {"reject", "test/rejected", false}, {"syserr", "", true}} {
		resp, err := h.ApplyWorldOp(ctx, worldRequest(tc.mode))
		if err != nil || resp.GetRejectionCode() != tc.code || resp.GetSystemError() != tc.sysErr {
			t.Fatalf("ApplyWorldOp %s = %v, %v", tc.mode, resp, err)
		}
		oresp, err := h.ApplyWorldObjectOp(ctx, objectRequest(tc.mode))
		if err != nil || oresp.GetRejectionCode() != tc.code || oresp.GetSystemError() != tc.sysErr {
			t.Fatalf("ApplyWorldObjectOp %s = %v, %v", tc.mode, oresp, err)
		}
	}

	// Check each call released its attached resources.
	if got := len(rc.releasedIDs()); got != 6 {
		t.Fatalf("released %v, want 6 releases", rc.releasedIDs())
	}
}

// TestHandlerWrapAttachedClient checks that the wrapped client serves the
// World and object calls and keeps rejection codes and system errors.
func TestHandlerWrapAttachedClient(t *testing.T) {
	// Handle calls through a counting wrapper.
	rc := newFakeResourceContext(t, testObjectKey)
	ctx := resource_server.WithResourceClientContext(context.Background(), rc)
	wrap, creator := newCountingWrap()
	h := NewHandler(logrus.NewEntry(logrus.New()), testLookup, WithWrapAttachedClient(wrap))

	// Apply a World operation that the plugin rejects.
	resp, err := h.ApplyWorldOp(ctx, worldRequest("reject"))
	if err != nil || resp.GetRejectionCode() != "test/rejected" || resp.GetRejectionMessage() != "rejected for test" {
		t.Fatalf("ApplyWorldOp reject = %v, %v", resp, err)
	}
	if got := creator.client.callMethods(); len(got) != 1 || got[0] != "GetSeqno" {
		t.Fatalf("wrapped World calls = %v, want [GetSeqno]", got)
	}

	// Apply an object operation with a system error.
	oresp, err := h.ApplyWorldObjectOp(ctx, objectRequest("syserr"))
	if err != nil || !oresp.GetSystemError() || oresp.GetRejectionCode() != "" {
		t.Fatalf("ApplyWorldObjectOp syserr = %v, %v", oresp, err)
	}
	got := creator.client.callMethods()
	if len(got) != 3 || got[1] != "GetKey" || got[2] != "GetModSeqno" {
		t.Fatalf("wrapped calls = %v, want GetSeqno, GetKey, GetModSeqno", got)
	}

	// Check the wrapper referenced both attachments and releases passed through.
	if ids := creator.createdIDs(); len(ids) != 2 || ids[0] != 11 || ids[1] != 12 {
		t.Fatalf("wrapped references = %v, want [11 12]", ids)
	}
	if ids := rc.releasedIDs(); len(ids) != 2 {
		t.Fatalf("released %v, want both attachments", ids)
	}
}

// TestHandlerWrapOrder checks that options wrap in order, the first innermost.
func TestHandlerWrapOrder(t *testing.T) {
	// Record the order the wrappers run in.
	var order []string
	wrap := func(name string) func(resource_client.ReferenceCreator) resource_client.ReferenceCreator {
		return func(inner resource_client.ReferenceCreator) resource_client.ReferenceCreator {
			order = append(order, name)
			return inner
		}
	}
	rc := newFakeResourceContext(t, testObjectKey)
	ctx := resource_server.WithResourceClientContext(context.Background(), rc)
	h := NewHandler(logrus.NewEntry(logrus.New()), testLookup, WithWrapAttachedClient(wrap("first")), WithWrapAttachedClient(wrap("second")))

	// Apply an operation through both wrappers.
	if _, err := h.ApplyWorldOp(ctx, worldRequest("ok")); err != nil {
		t.Fatal(err)
	}
	if len(order) != 2 || order[0] != "first" || order[1] != "second" {
		t.Fatalf("wrap order = %v, want [first second]", order)
	}
}

// TestHandlerNilOptions checks that a nil option, a nil wrapper and a wrapper
// that returns nil leave the attached client unwrapped.
func TestHandlerNilOptions(t *testing.T) {
	// Build handlers whose options do nothing.
	rc := newFakeResourceContext(t, testObjectKey)
	ctx := resource_server.WithResourceClientContext(context.Background(), rc)
	le := logrus.NewEntry(logrus.New())
	nilResult := func(resource_client.ReferenceCreator) resource_client.ReferenceCreator { return nil }
	handlers := map[string]*Handler{
		"nil option":     NewHandler(le, testLookup, nil),
		"nil wrapper":    NewHandler(le, testLookup, WithWrapAttachedClient(nil)),
		"nil result":     NewHandler(le, testLookup, WithWrapAttachedClient(nilResult)),
		"mixed nil opts": NewHandler(le, testLookup, nil, WithWrapAttachedClient(nil), WithWrapAttachedClient(nilResult)),
	}

	// Apply a World and an object operation with each.
	for name, h := range handlers {
		if resp, err := h.ApplyWorldOp(ctx, worldRequest("reject")); err != nil || resp.GetRejectionCode() != "test/rejected" {
			t.Fatalf("%s: ApplyWorldOp = %v, %v", name, resp, err)
		}
		if resp, err := h.ApplyWorldObjectOp(ctx, objectRequest("ok")); err != nil || resp.GetRejectionCode() != "" || resp.GetSystemError() {
			t.Fatalf("%s: ApplyWorldObjectOp = %v, %v", name, resp, err)
		}
	}
}

// TestHandlerWrapMissingResourceContext checks that a call without an attached
// resource context fails before the wrapper runs.
func TestHandlerWrapMissingResourceContext(t *testing.T) {
	// Call without the registry's resource context.
	called := false
	h := NewHandler(logrus.NewEntry(logrus.New()), testLookup, WithWrapAttachedClient(
		func(inner resource_client.ReferenceCreator) resource_client.ReferenceCreator {
			called = true
			return inner
		}))

	// Check the error and that the wrapper never ran.
	if _, err := h.ApplyWorldOp(context.Background(), worldRequest("ok")); !errors.Is(err, resource.ErrNoResourceClientContext) {
		t.Fatalf("ApplyWorldOp = %v, want ErrNoResourceClientContext", err)
	}
	if called {
		t.Fatal("wrapper ran without a resource context")
	}
}

// TestHandlerWrapObjectKeyMismatch checks that the wrapped object path keeps
// the attached key check and releases the reference when it fails.
func TestHandlerWrapObjectKeyMismatch(t *testing.T) {
	// Attach an object whose key differs from the request's.
	rc := newFakeResourceContext(t, "other/object")
	ctx := resource_server.WithResourceClientContext(context.Background(), rc)
	wrap, _ := newCountingWrap()
	h := NewHandler(logrus.NewEntry(logrus.New()), testLookup, WithWrapAttachedClient(wrap))

	// Apply the operation and check it fails and releases the attachment.
	if _, err := h.ApplyWorldObjectOp(ctx, objectRequest("ok")); err == nil {
		t.Fatal("ApplyWorldObjectOp accepted a mismatched object key")
	}
	if ids := rc.releasedIDs(); len(ids) != 1 || ids[0] != 12 {
		t.Fatalf("released %v, want [12]", ids)
	}
}

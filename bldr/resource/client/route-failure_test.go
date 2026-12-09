package resource_client

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
)

// lifecyclePhrases are diagnostics that once selected lifecycle decisions.
var lifecyclePhrases = []string{
	"client was released",
	"resource not found",
	"invalid resource id",
	"resource or client was released",
}

// rewordedRouteFailure replaces every route refusal diagnostic in transit.
const rewordedRouteFailure = "the selected handle is gone"

// rewordingResourceServer serves real routes with reworded refusal text.
type rewordingResourceServer struct {
	*resource_server.ResourceServer
}

// ResourceRpc routes through the real server and rewrites its acknowledgement.
func (s *rewordingResourceServer) ResourceRpc(strm resource.SRPCResourceService_ResourceRpcStream) error {
	return s.ResourceServer.ResourceRpc(&rewordingRouteStream{SRPCResourceService_ResourceRpcStream: strm})
}

// rewordingRouteStream rewrites route failure messages and keeps their codes.
type rewordingRouteStream struct {
	resource.SRPCResourceService_ResourceRpcStream
}

// Send replaces the refusal diagnostic before the acknowledgement leaves.
func (s *rewordingRouteStream) Send(packet *resource.ResourceRpcPacket) error {
	if failure := packet.GetAck().GetFailure(); failure.SizeVT() != 0 {
		failure.Message = rewordedRouteFailure
	}
	return s.SRPCResourceService_ResourceRpcStream.Send(packet)
}

// lifecycleTestInvoker serves Ping and fails Fail with the requested text.
func lifecycleTestInvoker(serviceID string) srpc.Invoker {
	return srpc.InvokerFunc(func(gotService, method string, strm srpc.Stream) (bool, error) {
		// Leave other services to the next invoker.
		if gotService != serviceID {
			return false, nil
		}

		// Read the request text that Fail echoes back as its error.
		req := &resource.ResourceFailure{}
		if err := strm.MsgRecv(req); err != nil {
			return true, err
		}

		// Answer Ping with an empty message and fail Fail with the text.
		switch method {
		case "Ping":
			return true, strm.MsgSend(&resource.ResourceFailure{})
		case "Fail":
			return true, errors.New(req.GetMessage())
		}

		// Report any other method as unhandled.
		return false, nil
	})
}

// callLifecycleTest invokes method on ref with message as its request text.
func callLifecycleTest(ctx context.Context, ref ResourceRef, serviceID, method, message string) error {
	client, err := ref.GetClient()
	if err != nil {
		return err
	}
	return client.ExecCall(ctx, serviceID, method, &resource.ResourceFailure{Message: message}, &resource.ResourceFailure{})
}

// TestResourceRouteFailureDecidesLifetimeByCode checks that handler errors
// carrying former lifecycle phrases, and caller cancellation, leave valid
// handles alive, while a reworded route refusal still retires the handle.
func TestResourceRouteFailureDecidesLifetimeByCode(t *testing.T) {
	// Bound the test with a deadline.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Serve the real resource server with its refusals reworded.
	server := resource_server.NewResourceServer(lifecycleTestInvoker("test.Root"), "")
	serverMux := srpc.NewMux()
	rewording := &rewordingResourceServer{ResourceServer: server}
	if err := resource.SRPCRegisterResourceService(serverMux, rewording); err != nil {
		t.Fatal(err)
	}

	// Open one client generation against it and record the server baseline.
	service := resource.NewSRPCResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(serverMux))))
	client, err := NewClient(ctx, service)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Release()
	baseline := server.CountTrackedResources()

	// Reference a server-owned root and a client-attached tree root.
	rootRef := client.AccessRootResource()
	defer rootRef.Release()
	attachedID, err := client.AttachResourceTree(ctx, "lifecycle-test", lifecycleTestInvoker("test.Attached"))
	if err != nil {
		t.Fatal(err)
	}
	attachedRef := client.CreateResourceReference(attachedID)
	defer attachedRef.Release()

	// Name both handles with the service each one routes to.
	handles := []struct {
		name      string
		ref       ResourceRef
		serviceID string
	}{
		{"root", rootRef, "test.Root"},
		{"attached", attachedRef, "test.Attached"},
	}

	// Handler errors and cancellation are call results, not handle lifetime.
	canceledCtx, cancelCall := context.WithCancel(ctx)
	cancelCall()
	for _, handle := range handles {
		for _, phrase := range lifecyclePhrases {
			err := callLifecycleTest(ctx, handle.ref, handle.serviceID, "Fail", phrase)
			if err == nil || err.Error() != phrase {
				t.Fatalf("%s Fail(%q) error = %v", handle.name, phrase, err)
			}
			if errors.Is(err, resource.ErrResourceNotFound) || errors.Is(err, resource.ErrResourceOrClientReleased) {
				t.Fatalf("%s handler error %q matched a lifecycle failure", handle.name, phrase)
			}
		}
		if err := callLifecycleTest(canceledCtx, handle.ref, handle.serviceID, "Ping", ""); err == nil {
			t.Fatalf("%s canceled Ping succeeded", handle.name)
		}
		if err := callLifecycleTest(ctx, handle.ref, handle.serviceID, "Ping", ""); err != nil {
			t.Fatalf("%s Ping after failures: %v", handle.name, err)
		}
	}

	// Detach the attached root and wait until the server returns to baseline.
	if err := client.DetachResource(ctx, attachedID); err != nil {
		t.Fatal(err)
	}
	if got := server.WaitTrackedResourceCount(ctx, baseline); got != baseline {
		t.Fatalf("resource count = %d, want baseline %d", got, baseline)
	}

	// The next route refusal retires the detached handle by its code.
	err = callLifecycleTest(ctx, attachedRef, "test.Attached", "Ping", "")
	if !errors.Is(err, resource.ErrResourceOrClientReleased) || err.Error() != rewordedRouteFailure {
		t.Fatalf("detached Ping error = %v, want reworded released failure", err)
	}
	if _, err := attachedRef.GetClient(); err != resource.ErrResourceOrClientReleased {
		t.Fatalf("detached GetClient error = %v", err)
	}

	// The root survives on the open connection.
	if err := callLifecycleTest(ctx, rootRef, "test.Root", "Ping", ""); err != nil {
		t.Fatalf("root Ping after detach: %v", err)
	}
	if client.Retired() {
		t.Fatal("client generation retired")
	}
}

// discardedText is the handler error of a call whose state the release tore
// down, as a released World snapshot's transaction reports it.
const discardedText = "transaction has already been discarded or committed"

// TestResourceCallReleasedWhileRunning checks that a call running when the
// server releases its resource fails with ErrResourceReleased instead of the
// torn-down state's own error, that the failure retires the client's handle as
// server-released at the reply, and that a call after the release is refused.
func TestResourceCallReleasedWhileRunning(t *testing.T) {
	// Bound the test with a deadline.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// The child's Block call runs until the release tears its state down.
	started := make(chan struct{}, 1)
	torn := make(chan struct{})
	child := srpc.InvokerFunc(func(service, method string, strm srpc.Stream) (bool, error) {
		if service != "test.Child" || method != "Block" {
			return false, nil
		}
		started <- struct{}{}
		<-torn
		return true, errors.New(discardedText)
	})

	// The root's Child call registers the child and returns its ID as text.
	owner := make(chan resource_server.ResourceClientContext, 1)
	root := srpc.InvokerFunc(func(service, method string, strm srpc.Stream) (bool, error) {
		if service != "test.Root" || method != "Child" {
			return false, nil
		}
		if err := strm.MsgRecv(&resource.ResourceFailure{}); err != nil {
			return true, err
		}
		resourceCtx, err := resource_server.MustGetResourceClientContext(strm.Context())
		if err != nil {
			return true, err
		}
		id, err := resourceCtx.AddResource(child, func() { close(torn) })
		if err != nil {
			return true, err
		}
		owner <- resourceCtx
		return true, strm.MsgSend(&resource.ResourceFailure{Message: strconv.FormatUint(uint64(id), 10)})
	})

	// Serve the root and open one client generation.
	server := resource_server.NewResourceServer(root, "")
	serverMux := srpc.NewMux()
	if err := resource.SRPCRegisterResourceService(serverMux, server); err != nil {
		t.Fatal(err)
	}
	service := resource.NewSRPCResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(serverMux))))
	client, err := NewClient(ctx, service)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Release()
	rootRef := client.AccessRootResource()
	defer rootRef.Release()

	// Create the child and adopt it.
	rootClient, err := rootRef.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	reply := &resource.ResourceFailure{}
	if err := rootClient.ExecCall(ctx, "test.Root", "Child", &resource.ResourceFailure{}, reply); err != nil {
		t.Fatal(err)
	}
	childID, err := strconv.ParseUint(reply.GetMessage(), 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	childRef := client.CreateResourceReference(uint32(childID))
	defer childRef.Release()

	// Release the child on the server while its Block call runs.
	blocked := make(chan error, 1)
	go func() { blocked <- callLifecycleTest(ctx, childRef, "test.Child", "Block", "") }()
	<-started
	(<-owner).ReleaseResource(uint32(childID))
	err = <-blocked
	if !resource.IsResourceReleased(err) {
		t.Fatalf("Block error = %v, want ErrResourceReleased", err)
	}
	if got := childRef.ReleaseReason(); got != ResourceServerReleased {
		t.Fatalf("child release reason = %v, want server-released", got)
	}

	// A call after the release is refused.
	if _, err := childRef.GetClient(); err != resource.ErrResourceOrClientReleased {
		t.Fatalf("GetClient after release error = %v", err)
	}
}

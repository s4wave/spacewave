//go:build !js

package spacewave_cli

import (
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/starpc/srpc"
	billy_util "github.com/go-git/go-billy/v6/util"
	"github.com/pkg/errors"
	provider "github.com/s4wave/spacewave/core/provider"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/testbed"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	unixfs_world_testbed "github.com/s4wave/spacewave/db/unixfs/world/testbed"
	"github.com/s4wave/spacewave/db/world"
	resource_server "github.com/s4wave/spacewave/resource/server"
	s4wave_root "github.com/s4wave/spacewave/sdk/root"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_sobject "github.com/s4wave/spacewave/sdk/sobject"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	s4wave_unixfs_world "github.com/s4wave/spacewave/sdk/unixfs/world"
	sdk_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	objecttype_controller "github.com/s4wave/spacewave/sdk/world/objecttype/controller"
	"github.com/sirupsen/logrus"
)

// errReaderWrite is how a Space refuses a READER's write transaction.
var errReaderWrite = errors.New("reader cannot open a write transaction")

// readerEngine is the World engine of a Space the session may only read.
type readerEngine struct {
	world.Engine
	// writes counts the write transactions a command asked for.
	writes atomic.Int32
}

// NewTransaction refuses write transactions.
func (e *readerEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	if write {
		e.writes.Add(1)
		return nil, errReaderWrite
	}
	return e.Engine.NewTransaction(ctx, false)
}

// mountChainInvoker serves the Resource chain from the daemon root to the World
// engine of one Space. Every step returns a handle to the same invoker until
// AccessWorld returns the engine.
type mountChainInvoker struct {
	// spaceID is the only Space the session lists.
	spaceID string
	// engine serves the Space's World engine.
	engine srpc.Invoker
}

// InvokeMethod answers the calls that mount a Space.
func (i *mountChainInvoker) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	// The Resource server that owns the call adopts each returned handle.
	owner, err := resource_server.MustGetResourceClientContext(strm.Context())
	if err != nil {
		return true, err
	}

	// Answer each step with the next handle.
	switch methodID {
	case "MountSessionByIdx":
		id, err := i.receive(owner, strm, &s4wave_root.MountSessionByIdxRequest{}, i)
		if err != nil {
			return true, err
		}
		return true, strm.MsgSend(&s4wave_root.MountSessionByIdxResponse{ResourceId: id})
	case "WatchResourcesList":
		if err := strm.MsgRecv(&s4wave_session.WatchResourcesListRequest{}); err != nil {
			return true, err
		}
		return true, strm.MsgSend(&s4wave_session.WatchResourcesListResponse{SpacesList: []*space.SpaceSoListEntry{{
			Entry: &sobject.SharedObjectListEntry{Ref: &sobject.SharedObjectRef{
				ProviderResourceRef: &provider.ProviderResourceRef{Id: i.spaceID},
			}},
		}}})
	case "MountSharedObject":
		id, err := i.receive(owner, strm, &s4wave_session.MountSharedObjectRequest{}, i)
		if err != nil {
			return true, err
		}
		return true, strm.MsgSend(&s4wave_session.MountSharedObjectResponse{ResourceId: id})
	case "MountSharedObjectBody":
		id, err := i.receive(owner, strm, &s4wave_sobject.MountSharedObjectBodyRequest{}, i)
		if err != nil {
			return true, err
		}
		return true, strm.MsgSend(&s4wave_sobject.MountSharedObjectBodyResponse{
			Result: &s4wave_sobject.MountSharedObjectBodyResponse_ResourceId{ResourceId: id},
		})
	case "AccessWorld":
		id, err := i.receive(owner, strm, &s4wave_space.AccessWorldRequest{}, i.engine)
		if err != nil {
			return true, err
		}
		return true, strm.MsgSend(&s4wave_space.AccessWorldResponse{ResourceId: id})
	default:
		return false, errors.Errorf("unexpected call %s/%s", serviceID, methodID)
	}
}

// receive reads the request into req and adds a handle to next.
func (i *mountChainInvoker) receive(owner resource_server.ResourceClientContext, strm srpc.Stream, req srpc.Message, next srpc.Invoker) (uint32, error) {
	if err := strm.MsgRecv(req); err != nil {
		return 0, err
	}
	return owner.AddResource(next, nil)
}

// TestFsReadCommandsOnReaderSpace checks that fs ls, cat and stat read a Space
// whose session is a READER, without asking for a write transaction.
func TestFsReadCommandsOnReaderSpace(t *testing.T) {
	// Build a World holding a UnixFS object with one file.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	btb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	root, wtb, err := unixfs_world_testbed.BuildTestbed(btb, "files", false)
	if err != nil {
		t.Fatal(err)
	}
	root.Release()

	// Write the file as a writer of the Space would.
	fs, err := unixfs_world.BuildFSFromUnixfsRef(ctx, nil, wtb.WorldState, "", &unixfs_world.UnixfsRef{ObjectKey: "files"}, false, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	err = billy_util.WriteFile(unixfs_billy.NewBillyFS(ctx, fs, "", time.Now()), "hello.txt", []byte("hello reader"), 0o644)
	fs.Release()
	if err != nil {
		t.Fatal(err)
	}

	// Serve the UnixFS type on the World bus.
	relTypes, err := btb.Bus.AddController(ctx, objecttype_controller.NewController(func(_ context.Context, typeID string) (objecttype.ObjectType, error) {
		if typeID != s4wave_unixfs_world.UnixFSTypeID {
			return nil, nil
		}
		return s4wave_unixfs_world.UnixFSType, nil
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relTypes)

	// Serve the daemon's Resource chain over an engine that refuses writes.
	engine := &readerEngine{Engine: wtb.Engine}
	mount := resource_world.NewMount(le, btb.Bus, nil).NewEngineResource(engine, &sdk_world.EngineInfo{EngineId: wtb.EngineID})
	t.Cleanup(mount.Close)
	chain := &mountChainInvoker{spaceID: "reader-space", engine: mount.GetMux()}
	daemonMux := resource_server.NewResourceMux(resource_server.NewResourceServer(chain, "").Register)

	// Connect every command to that daemon.
	oldDial, oldBuildClient := connectDaemonDial, connectDaemonBuildClient
	t.Cleanup(func() { connectDaemonDial, connectDaemonBuildClient = oldDial, oldBuildClient })
	connectDaemonDial = func(context.Context, string) (net.Conn, error) {
		local, remote := net.Pipe()
		_ = remote.Close()
		return local, nil
	}
	connectDaemonBuildClient = func(ctx context.Context, conn net.Conn) (*sdkClient, error) {
		_ = conn.Close()
		return buildSDKClientFromInvoker(ctx, daemonMux)
	}
	t.Setenv(socketPathEnvVars[0], "reader.sock")

	// Run each read command and check what it prints.
	for _, tc := range []struct {
		command string
		uri     string
		want    string
	}{
		{"ls", "files", "hello.txt"},
		{"cat", "files/-/hello.txt", "hello reader"},
		{"stat", "files/-/hello.txt", "hello.txt"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			// Capture the command's output.
			app := cli.NewApp()
			app.Commands = []*cli.Command{newFsCommand(nil)}
			out, err := captureStdout(t, func() error {
				return app.RunContext(ctx, []string{"spacewave", "fs", tc.command, "--space", "reader-space", tc.uri})
			})
			if err != nil {
				t.Fatalf("fs %s: %v", tc.command, err)
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("fs %s printed %q, want %q", tc.command, out, tc.want)
			}
		})
	}
	if got := engine.writes.Load(); got != 0 {
		t.Fatalf("read commands asked for %d write transactions, want 0", got)
	}
}

// _ is a type assertion
var _ srpc.Invoker = (*mountChainInvoker)(nil)

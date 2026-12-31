package resource_root_test

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	plugin_access "github.com/s4wave/spacewave/core/plugin/access"
	resource_root "github.com/s4wave/spacewave/core/resource/root"
	block_rpc "github.com/s4wave/spacewave/db/block/rpc"
	bucket_rpc "github.com/s4wave/spacewave/db/bucket/store/rpc"
	kvtx_rpc "github.com/s4wave/spacewave/db/kvtx/rpc"
	object_rpc "github.com/s4wave/spacewave/db/object/rpc"
	sql_rpc "github.com/s4wave/spacewave/db/sql/rpc"
	unixfs_rpc "github.com/s4wave/spacewave/db/unixfs/rpc"
	unixfs_v86fs "github.com/s4wave/spacewave/db/unixfs/v86fs"
	volume_rpc "github.com/s4wave/spacewave/db/volume/rpc"
	stream_api "github.com/s4wave/spacewave/net/stream/api"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_sources_service "github.com/s4wave/spacewave/os/sources/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	paper_printer "github.com/s4wave/spacewave/paper/printer"
	paper_scanner "github.com/s4wave/spacewave/paper/scanner"
	resource "github.com/s4wave/spacewave/resource"
	resource_client "github.com/s4wave/spacewave/resource/client"
	resource_server "github.com/s4wave/spacewave/resource/server"
	s4wave_account "github.com/s4wave/spacewave/sdk/account"
	s4wave_block_cursor "github.com/s4wave/spacewave/sdk/block/cursor"
	s4wave_block_transaction "github.com/s4wave/spacewave/sdk/block/transaction"
	s4wave_bucket_lookup "github.com/s4wave/spacewave/sdk/bucket/lookup"
	s4wave_camera "github.com/s4wave/spacewave/sdk/camera"
	s4wave_canvas "github.com/s4wave/spacewave/sdk/canvas"
	s4wave_cdn "github.com/s4wave/spacewave/sdk/cdn"
	spacewave_chat_rpc "github.com/s4wave/spacewave/sdk/chat/rpc"
	s4wave_command_registry "github.com/s4wave/spacewave/sdk/command/registry"
	s4wave_configtype_registry "github.com/s4wave/spacewave/sdk/configtype/registry"
	s4wave_debugdb "github.com/s4wave/spacewave/sdk/debugdb"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_display "github.com/s4wave/spacewave/sdk/display"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_eventsource "github.com/s4wave/spacewave/sdk/flowgraph/eventsource"
	flowgraph_registry "github.com/s4wave/spacewave/sdk/flowgraph/registry"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
	s4wave_layout "github.com/s4wave/spacewave/sdk/layout"
	s4wave_objecttype_registry "github.com/s4wave/spacewave/sdk/objecttype/registry"
	s4wave_org "github.com/s4wave/spacewave/sdk/org"
	s4wave_paper "github.com/s4wave/spacewave/sdk/paper"
	s4wave_plugin_registration "github.com/s4wave/spacewave/sdk/plugin/registration"
	s4wave_process "github.com/s4wave/spacewave/sdk/process"
	s4wave_prom "github.com/s4wave/spacewave/sdk/prom"
	s4wave_provider "github.com/s4wave/spacewave/sdk/provider"
	s4wave_provider_local "github.com/s4wave/spacewave/sdk/provider/local"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	s4wave_quickstart_registry "github.com/s4wave/spacewave/sdk/quickstart/registry"
	s4wave_root "github.com/s4wave/spacewave/sdk/root"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_sobject "github.com/s4wave/spacewave/sdk/sobject"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	s4wave_space_bridge "github.com/s4wave/spacewave/sdk/space/bridge"
	s4wave_sql_query "github.com/s4wave/spacewave/sdk/sql/query"
	s4wave_sql_query_result "github.com/s4wave/spacewave/sdk/sql/query-result"
	s4wave_sql_schema "github.com/s4wave/spacewave/sdk/sql/schema"
	s4wave_sql_table_view "github.com/s4wave/spacewave/sdk/sql/table-view"
	s4wave_sql_workbench "github.com/s4wave/spacewave/sdk/sql/workbench"
	s4wave_sshhost "github.com/s4wave/spacewave/sdk/sshhost"
	s4wave_status "github.com/s4wave/spacewave/sdk/status"
	s4wave_terminal "github.com/s4wave/spacewave/sdk/terminal"
	s4wave_testbed "github.com/s4wave/spacewave/sdk/testbed"
	s4wave_timeseries "github.com/s4wave/spacewave/sdk/timeseries"
	s4wave_trace "github.com/s4wave/spacewave/sdk/trace"
	s4wave_unixfs "github.com/s4wave/spacewave/sdk/unixfs"
	s4wave_viewer_registry "github.com/s4wave/spacewave/sdk/viewer/registry"
	s4wave_vm "github.com/s4wave/spacewave/sdk/vm"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	s4wave_wizard "github.com/s4wave/spacewave/sdk/world/wizard"
	s4wave_worldop_registry "github.com/s4wave/spacewave/sdk/worldop/registry"
	"github.com/sirupsen/logrus"
	"github.com/sirupsen/logrus/hooks/test"
)

// TestPluginCallerFilterNestedSession calls protected session methods through
// PluginRpc on a session the root mounts beneath it, as a plugin would. A
// caller outside the host set is refused, but a host-set caller reaches the
// session.
func TestPluginCallerFilterNestedSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Serve a root whose MountSessionByIdx mounts a session beneath it, behind
	// the filter, through a Plugin service that serves stamped PluginRpc calls.
	sess := &fakeSession{}
	rootMux := srpc.NewMux()
	if err := s4wave_root.SRPCRegisterRootResourceService(rootMux, &fakeRoot{session: sess}); err != nil {
		t.Fatal(err)
	}
	coreMux := srpc.NewMux()
	server := resource_server.NewFilteredResourceServer(rootMux, resource_root.NewPluginCallerFilter(logrus.NewEntry(logrus.New()), nil), "")
	if err := server.Register(coreMux); err != nil {
		t.Fatal(err)
	}
	pluginMux := srpc.NewMux()
	if err := bldr_plugin.SRPCRegisterPlugin(pluginMux, stampedPlugin{inv: coreMux}); err != nil {
		t.Fatal(err)
	}
	pluginClient := bldr_plugin.NewSRPCPluginClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginMux))))

	// mountSession mounts the session as caller and returns its session client.
	mountSession := func(caller *bldr_plugin.PluginCaller) s4wave_session.SRPCSessionResourceServiceClient {
		t.Helper()
		conn := rpcstream.NewRpcStreamClient(pluginClient.PluginRpc, caller.ComponentID(), true)
		client, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClient(conn))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Release)
		rootRef := client.AccessRootResource()
		t.Cleanup(rootRef.Release)
		rootClient, err := rootRef.GetClient()
		if err != nil {
			t.Fatal(err)
		}
		resp, err := s4wave_root.NewSRPCRootResourceServiceClient(rootClient).MountSessionByIdx(ctx, &s4wave_root.MountSessionByIdxRequest{SessionIdx: 1})
		if err != nil {
			t.Fatal(err)
		}
		ref := client.CreateResourceReference(resp.GetResourceId())
		t.Cleanup(ref.Release)
		sessClient, err := ref.GetClient()
		if err != nil {
			t.Fatal(err)
		}
		return s4wave_session.NewSRPCSessionResourceServiceClient(sessClient)
	}

	// A plugin outside the host set is refused both methods.
	outside := mountSession(&bldr_plugin.PluginCaller{PluginId: "colors", BindingKey: "colors"})
	_, err := outside.SetPluginApproval(ctx, &s4wave_session.SetPluginApprovalRequest{PluginId: "colors"})
	requireRefused(t, "SetPluginApproval", err)
	_, err = outside.DeleteSpace(ctx, &s4wave_session.DeleteSpaceRequest{SharedObjectId: "space"})
	requireRefused(t, "DeleteSpace", err)
	if n := sess.calls.Load(); n != 0 {
		t.Fatalf("session served %d refused calls", n)
	}

	// A host-set plugin reaches the session for both.
	host := mountSession(&bldr_plugin.PluginCaller{PluginId: "spacewave-app", HostSet: true})
	if _, err := host.SetPluginApproval(ctx, &s4wave_session.SetPluginApprovalRequest{PluginId: "colors"}); err != nil {
		t.Fatal(err)
	}
	if _, err := host.DeleteSpace(ctx, &s4wave_session.DeleteSpaceRequest{SharedObjectId: "space"}); err != nil {
		t.Fatal(err)
	}
	if n := sess.calls.Load(); n != 2 {
		t.Fatalf("session served %d host-set calls, want 2", n)
	}
}

// TestPluginCallerFilterSecretGrant calls a Space's Secret methods through
// PluginRpc under the Device policy's grant. Only the granted plugin, bound to
// the granted Space, reaches the read, create and write methods. Granting
// participants and deleting stay refused to the plugin.
func TestPluginCallerFilterSecretGrant(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Grant glados-core the Secrets of Space s1 in a real Device policy.
	stateRoot := t.TempDir()
	policy := &device_policy.DevicePolicy{LaunchApproval: []*device_policy.LaunchApproval{
		{SpaceId: "s1", SecretPluginIds: []string{"glados-core"}},
		{SpaceId: "s2"},
	}}
	if err := device_policy.WriteFile(stateRoot, policy); err != nil {
		t.Fatal(err)
	}
	store, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}

	// Serve a Space Resource service on the root, behind the granted filter.
	sp := &fakeSpace{}
	rootMux := srpc.NewMux()
	if err := s4wave_space.SRPCRegisterSpaceResourceService(rootMux, sp); err != nil {
		t.Fatal(err)
	}
	coreMux := srpc.NewMux()
	server := resource_server.NewFilteredResourceServer(rootMux, resource_root.NewPluginCallerFilter(logrus.NewEntry(logrus.New()), store), "")
	if err := server.Register(coreMux); err != nil {
		t.Fatal(err)
	}
	pluginMux := srpc.NewMux()
	if err := bldr_plugin.SRPCRegisterPlugin(pluginMux, stampedPlugin{inv: coreMux}); err != nil {
		t.Fatal(err)
	}
	pluginClient := bldr_plugin.NewSRPCPluginClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginMux))))

	// spaceAs returns the Space Resource client a plugin stamped as caller sees.
	spaceAs := func(pluginID, bindingKey string) s4wave_space.SRPCSpaceResourceServiceClient {
		t.Helper()
		caller := &bldr_plugin.PluginCaller{PluginId: pluginID, BindingKey: bindingKey}
		conn := rpcstream.NewRpcStreamClient(pluginClient.PluginRpc, caller.ComponentID(), true)
		client, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClient(conn))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Release)
		rootRef := client.AccessRootResource()
		t.Cleanup(rootRef.Release)
		rootClient, err := rootRef.GetClient()
		if err != nil {
			t.Fatal(err)
		}
		return s4wave_space.NewSRPCSpaceResourceServiceClient(rootClient)
	}

	// The granted plugin in its Space reaches read, create and write.
	granted := spaceAs("glados-core", "space/local/acct/s1")
	if _, err := granted.ReadSecretPayload(ctx, &s4wave_space.ReadSecretPayloadRequest{ObjectKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if _, err := granted.CreateSecret(ctx, &s4wave_space.CreateSecretRequest{ObjectKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if _, err := granted.WriteSecretPayload(ctx, &s4wave_space.WriteSecretPayloadRequest{ObjectKey: "k"}); err != nil {
		t.Fatal(err)
	}

	// Participants and deletion stay refused to the granted plugin.
	_, err = granted.AddSecretParticipant(ctx, &s4wave_space.AddSecretParticipantRequest{ObjectKey: "k"})
	requireRefused(t, "AddSecretParticipant", err)
	_, err = granted.DeleteSecret(ctx, &s4wave_space.DeleteSecretRequest{ObjectKey: "k"})
	requireRefused(t, "DeleteSecret", err)

	// Another plugin, the plugin in an ungranted Space, and a binding that is
	// no Space are refused.
	for _, caller := range [][2]string{
		{"colors", "space/local/acct/s1"},
		{"glados-core", "space/local/acct/s2"},
		{"glados-core", "space/local/acct/s3"},
		{"glados-core", "s1"},
	} {
		_, err := spaceAs(caller[0], caller[1]).ReadSecretPayload(ctx, &s4wave_space.ReadSecretPayloadRequest{ObjectKey: "k"})
		requireRefused(t, "ReadSecretPayload as "+caller[0]+"@"+caller[1], err)
	}
	if n := sp.calls.Load(); n != 3 {
		t.Fatalf("space served %d Secret calls, want 3", n)
	}
}

// TestPluginCallerUnlistedServiceAndQuestionSittingRPC verifies end-to-end
// through ResourceServer and PluginRpc that:
//   - unlisted services are refused by default, and logged-and-admitted only
//     when SPACEWAVE_PLUGIN_ACCESS_UNLISTED=log-only;
//   - Question mutations and Sitting calls are refused to non-host plugins
//     even in log-only mode, while Question reads and host-set/direct owner
//     calls pass.
func TestPluginCallerUnlistedServiceAndQuestionSittingRPC(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Serve an echo-like invoker implementing an unlisted service, Question,
	// and Sitting behind NewPluginCallerFilter.
	var calls atomic.Int32
	rootMux := srpc.InvokerFunc(func(_, _ string, strm srpc.Stream) (bool, error) {
		calls.Add(1)
		req := &s4wave_root.HashValidateRequest{}
		if err := strm.MsgRecv(req); err != nil {
			return true, err
		}
		return true, strm.MsgSend(&s4wave_root.HashValidateResponse{})
	})
	logger, hook := test.NewNullLogger()
	coreMux := srpc.NewMux()
	server := resource_server.NewFilteredResourceServer(
		rootMux,
		resource_root.NewPluginCallerFilter(logrus.NewEntry(logger), nil),
		"",
	)
	if err := server.Register(coreMux); err != nil {
		t.Fatal(err)
	}
	pluginMux := srpc.NewMux()
	if err := bldr_plugin.SRPCRegisterPlugin(pluginMux, stampedPlugin{inv: coreMux}); err != nil {
		t.Fatal(err)
	}
	pluginClient := bldr_plugin.NewSRPCPluginClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginMux))))
	directClient := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(coreMux)))

	openRoot := func(svc resource.SRPCResourceServiceClient) srpc.Client {
		t.Helper()
		client, err := resource_client.NewClient(ctx, svc)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Release)
		rootRef := client.AccessRootResource()
		t.Cleanup(rootRef.Release)
		rc, err := rootRef.GetClient()
		if err != nil {
			t.Fatal(err)
		}
		return rc
	}
	nonHostCaller := &bldr_plugin.PluginCaller{PluginId: "third-party", BindingKey: "space/local/acct/s9"}
	nonHost := openRoot(resource.NewSRPCResourceServiceClient(rpcstream.NewRpcStreamClient(pluginClient.PluginRpc, nonHostCaller.ComponentID(), true)))
	hostCaller := &bldr_plugin.PluginCaller{PluginId: "spacewave-app", HostSet: true}
	host := openRoot(resource.NewSRPCResourceServiceClient(rpcstream.NewRpcStreamClient(pluginClient.PluginRpc, hostCaller.ComponentID(), true)))
	owner := openRoot(resource.NewSRPCResourceServiceClient(directClient))

	call := func(c srpc.Client, svc, method string) error {
		return c.ExecCall(ctx, svc, method, &s4wave_root.HashValidateRequest{}, &s4wave_root.HashValidateResponse{})
	}

	// Default enforce mode refuses an unlisted service to a non-host plugin.
	t.Setenv(plugin_access.UnlistedServiceModeEnv, "")
	requireRefused(t, "unlisted enforce", call(nonHost, "example.plugin.CustomService", "Invoke"))
	if calls.Load() != 0 {
		t.Fatalf("unlisted call dispatched %d times in enforce mode", calls.Load())
	}

	// Switching to log-only admits the unlisted service and logs structured metadata.
	hook.Reset()
	t.Setenv(plugin_access.UnlistedServiceModeEnv, "log-only")
	if err := call(nonHost, "example.plugin.CustomService", "Invoke"); err != nil {
		t.Fatalf("unlisted log-only failed: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("unlisted call dispatched %d times in log-only mode, want 1", calls.Load())
	}
	entry := hook.LastEntry()
	if entry == nil || entry.Data["service"] != "example.plugin.CustomService" ||
		entry.Data["plugin-id"] != "third-party" || entry.Data["space-id"] != "s9" ||
		entry.Data["action"] != "would-refuse" {
		t.Fatalf("unexpected would-be-refusal log: %v", entry)
	}

	// Question reads pass; Question mutations and Sitting calls stay refused
	// to non-host plugins even in log-only mode.
	if err := call(nonHost, plugin_access.QuestionResourceServiceID, "ListQuestions"); err != nil {
		t.Fatalf("non-host ListQuestions failed: %v", err)
	}
	requireRefused(t, "non-host Question.Answer", call(nonHost, plugin_access.QuestionResourceServiceID, "Answer"))
	requireRefused(t, "non-host Question.EscalateQuestion", call(nonHost, plugin_access.QuestionResourceServiceID, "EscalateQuestion"))
	requireRefused(t, "non-host Sitting.Apply", call(nonHost, plugin_access.SittingResourceServiceID, "Apply"))

	// Host-set plugins and direct owner calls keep Question and Sitting access.
	if err := call(host, plugin_access.QuestionResourceServiceID, "Answer"); err != nil {
		t.Fatalf("host-set Question.Answer failed: %v", err)
	}
	if err := call(owner, plugin_access.SittingResourceServiceID, "Apply"); err != nil {
		t.Fatalf("direct owner Sitting.Apply failed: %v", err)
	}
}

// TestPluginCallerEmptyServiceWildcardRefusedInLogOnly exercises a real
// srpc.Mux (which treats serviceID == "" as a wildcard across all registered
// services) behind NewFilteredResourceServer and PluginRpc in ModeLogOnly,
// proving that empty serviceID and empty methodID calls are refused before
// reaching Session, Space, Question, or Sitting handlers.
func TestPluginCallerEmptyServiceWildcardRefusedInLogOnly(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Register real Session and Space handlers plus wildcard-accepting Question
	// and Sitting handlers on one srpc.Mux behind NewPluginCallerFilter.
	t.Setenv(plugin_access.UnlistedServiceModeEnv, "log-only")
	sess := &fakeSession{}
	sp := &fakeSpace{}
	var typedCalls atomic.Int32
	rootMux := srpc.NewMux()
	if err := s4wave_session.SRPCRegisterSessionResourceService(rootMux, sess); err != nil {
		t.Fatal(err)
	}
	if err := s4wave_space.SRPCRegisterSpaceResourceService(rootMux, sp); err != nil {
		t.Fatal(err)
	}
	for _, h := range []*wildcardTestHandler{
		{serviceID: plugin_access.QuestionResourceServiceID, methodID: "Answer", calls: &typedCalls},
		{serviceID: plugin_access.SittingResourceServiceID, methodID: "Apply", calls: &typedCalls},
	} {
		if err := rootMux.Register(h); err != nil {
			t.Fatal(err)
		}
	}
	coreMux := srpc.NewMux()
	server := resource_server.NewFilteredResourceServer(
		rootMux,
		resource_root.NewPluginCallerFilter(logrus.NewEntry(logrus.New()), nil),
		"",
	)
	if err := server.Register(coreMux); err != nil {
		t.Fatal(err)
	}
	pluginMux := srpc.NewMux()
	if err := bldr_plugin.SRPCRegisterPlugin(pluginMux, stampedPlugin{inv: coreMux}); err != nil {
		t.Fatal(err)
	}
	pluginClient := bldr_plugin.NewSRPCPluginClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(pluginMux))))

	// Open a Resource generation as a non-host plugin, then send raw wire-level
	// StarPC CallStart packets over ResourceRpc to bypass honest client checks.
	caller := &bldr_plugin.PluginCaller{PluginId: "third-party", BindingKey: "space/local/acct/s1"}
	conn := rpcstream.NewRpcStreamClient(pluginClient.PluginRpc, caller.ComponentID(), true)
	resSvc := resource.NewSRPCResourceServiceClient(conn)
	rc, err := resource_client.NewClient(ctx, resSvc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rc.Release)
	rootRef := rc.AccessRootResource()
	t.Cleanup(rootRef.Release)
	rootID := rootRef.GetResourceID()
	rawCall := func(serviceID, methodID string, req srpc.Message) error {
		strm, err := resSvc.ResourceRpc(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = strm.Close() }()
		if err := strm.Send(&resource.ResourceRpcPacket{
			Body: &resource.ResourceRpcPacket_Init{Init: &resource.ResourceRpcInit{ResourceId: rootID}},
		}); err != nil {
			return err
		}
		ack, err := strm.Recv()
		if err != nil {
			return err
		}
		if f := ack.GetAck().GetFailure(); f.SizeVT() != 0 {
			return f
		}
		reqBytes, err := req.MarshalVT()
		if err != nil {
			return err
		}
		pktBytes, err := (&srpc.Packet{
			Body: &srpc.Packet_CallStart{
				CallStart: &srpc.CallStart{
					RpcService: serviceID,
					RpcMethod:  methodID,
					Data:       reqBytes,
					DataIsZero: len(reqBytes) == 0,
				},
			},
		}).MarshalVT()
		if err != nil {
			return err
		}
		if err := strm.Send(&resource.ResourceRpcPacket{
			Body: &resource.ResourceRpcPacket_Data{Data: pktBytes},
		}); err != nil {
			return err
		}
		resp, err := strm.Recv()
		if err != nil {
			return err
		}
		var out srpc.Packet
		if err := out.UnmarshalVT(resp.GetData()); err != nil {
			return err
		}
		if errMsg := out.GetCallData().GetError(); errMsg != "" {
			return errors.New(errMsg)
		}
		return nil
	}

	// Refuse empty serviceID wildcard and empty methodID calls over the wire in log-only mode.
	for _, tc := range []struct {
		name      string
		serviceID string
		methodID  string
		req       srpc.Message
	}{
		{"wire wildcard DeleteSpace", "", "DeleteSpace", &s4wave_session.DeleteSpaceRequest{SharedObjectId: "s1"}},
		{"wire wildcard CreateSecret", "", "CreateSecret", &s4wave_space.CreateSecretRequest{ObjectKey: "k"}},
		{"wire wildcard Answer", "", "Answer", &s4wave_root.HashValidateRequest{}},
		{"wire wildcard Apply", "", "Apply", &s4wave_root.HashValidateRequest{}},
		{"wire empty methodID", s4wave_session.SRPCSessionResourceServiceServiceID, "", &s4wave_root.HashValidateRequest{}},
	} {
		if err := rawCall(tc.serviceID, tc.methodID, tc.req); err == nil {
			t.Errorf("%s: expected error, got nil", tc.name)
		}
	}

	// Refuse direct srpc.Mux wildcard InvokeMethod calls at the filter boundary even in log-only mode.
	filteredMux := resource_root.NewPluginCallerFilter(logrus.NewEntry(logrus.New()), nil)(rootMux)
	callerStrm := &ctxOnlyStream{ctx: bldr_plugin.WithPluginCaller(ctx, caller)}
	for _, tc := range []struct {
		name      string
		serviceID string
		methodID  string
	}{
		{"mux wildcard DeleteSpace", "", "DeleteSpace"},
		{"mux wildcard CreateSecret", "", "CreateSecret"},
		{"mux wildcard Answer", "", "Answer"},
		{"mux wildcard Apply", "", "Apply"},
		{"mux empty methodID", s4wave_session.SRPCSessionResourceServiceServiceID, ""},
	} {
		_, err := filteredMux.InvokeMethod(tc.serviceID, tc.methodID, callerStrm)
		requireRefused(t, tc.name, err)
	}
	if sess.calls.Load() != 0 || sp.calls.Load() != 0 || typedCalls.Load() != 0 {
		t.Fatalf("wildcard calls reached handlers: sess=%d sp=%d typed=%d", sess.calls.Load(), sp.calls.Load(), typedCalls.Load())
	}
}

// ctxOnlyStream supplies a call context for direct Invoker.InvokeMethod checks.
type ctxOnlyStream struct {
	srpc.Stream
	// ctx is the call context returned by Context.
	ctx context.Context
}

// Context returns the stream's call context.
func (s *ctxOnlyStream) Context() context.Context { return s.ctx }

// wildcardTestHandler mimics a generated StarPC handler that accepts empty
// serviceID wildcard dispatches.
type wildcardTestHandler struct {
	// serviceID is the registered StarPC service identifier.
	serviceID string
	// methodID is the single handled method name.
	methodID string
	// calls counts invocations that reached this handler.
	calls *atomic.Int32
}

// GetServiceID returns the handler's service identifier.
func (h *wildcardTestHandler) GetServiceID() string { return h.serviceID }

// GetMethodIDs returns the handler's method list.
func (h *wildcardTestHandler) GetMethodIDs() []string { return []string{h.methodID} }

// InvokeMethod handles exact and empty-serviceID wildcard dispatches.
func (h *wildcardTestHandler) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	if serviceID != "" && serviceID != h.serviceID {
		return false, nil
	}
	if methodID != h.methodID {
		return false, nil
	}
	h.calls.Add(1)
	if err := strm.MsgRecv(&s4wave_root.HashValidateRequest{}); err != nil {
		return true, err
	}
	return true, strm.MsgSend(&s4wave_root.HashValidateResponse{})
}

// fakeSpace counts the Secret calls it serves. Its other methods are
// unimplemented.
type fakeSpace struct {
	s4wave_space.SRPCSpaceResourceServiceServer
	calls atomic.Int32
}

// CreateSecret counts the call.
func (s *fakeSpace) CreateSecret(context.Context, *s4wave_space.CreateSecretRequest) (*s4wave_space.CreateSecretResponse, error) {
	s.calls.Add(1)
	return &s4wave_space.CreateSecretResponse{}, nil
}

// ReadSecretPayload counts the call.
func (s *fakeSpace) ReadSecretPayload(context.Context, *s4wave_space.ReadSecretPayloadRequest) (*s4wave_space.ReadSecretPayloadResponse, error) {
	s.calls.Add(1)
	return &s4wave_space.ReadSecretPayloadResponse{}, nil
}

// WriteSecretPayload counts the call.
func (s *fakeSpace) WriteSecretPayload(context.Context, *s4wave_space.WriteSecretPayloadRequest) (*s4wave_space.WriteSecretPayloadResponse, error) {
	s.calls.Add(1)
	return &s4wave_space.WriteSecretPayloadResponse{}, nil
}

// AddSecretParticipant counts the call.
func (s *fakeSpace) AddSecretParticipant(context.Context, *s4wave_space.AddSecretParticipantRequest) (*s4wave_space.AddSecretParticipantResponse, error) {
	s.calls.Add(1)
	return &s4wave_space.AddSecretParticipantResponse{}, nil
}

// DeleteSecret counts the call.
func (s *fakeSpace) DeleteSecret(context.Context, *s4wave_space.DeleteSecretRequest) (*s4wave_space.DeleteSecretResponse, error) {
	s.calls.Add(1)
	return &s4wave_space.DeleteSecretResponse{}, nil
}

// requireRefused fails unless err is the filter's refusal.
func requireRefused(t *testing.T, method string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "outside the host set") {
		t.Fatalf("%s: expected refusal, got %v", method, err)
	}
}

// stampedPlugin serves PluginRpc calls with inv, as a plugin's server does.
type stampedPlugin struct {
	inv srpc.Invoker
}

// PluginRpc serves the stamped stream with inv.
func (p stampedPlugin) PluginRpc(strm bldr_plugin.SRPCPlugin_PluginRpcStream) error {
	return bldr_plugin.ServePluginRpc(strm, func(*bldr_plugin.PluginCaller) srpc.Invoker { return p.inv })
}

// fakeRoot mounts session for every MountSessionByIdx. Its other methods are
// unimplemented.
type fakeRoot struct {
	s4wave_root.SRPCRootResourceServiceServer
	session *fakeSession
}

// MountSessionByIdx adds the session as a child Resource of the call.
func (r *fakeRoot) MountSessionByIdx(ctx context.Context, _ *s4wave_root.MountSessionByIdxRequest) (*s4wave_root.MountSessionByIdxResponse, error) {
	client, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}
	mux := srpc.NewMux()
	if err := s4wave_session.SRPCRegisterSessionResourceService(mux, r.session); err != nil {
		return nil, err
	}
	id, err := client.AddResource(mux, func() {})
	if err != nil {
		return nil, err
	}
	return &s4wave_root.MountSessionByIdxResponse{ResourceId: id}, nil
}

// fakeSession counts the protected calls it serves. Its other methods are
// unimplemented.
type fakeSession struct {
	s4wave_session.SRPCSessionResourceServiceServer
	calls atomic.Int32
}

// SetPluginApproval counts the call.
func (s *fakeSession) SetPluginApproval(context.Context, *s4wave_session.SetPluginApprovalRequest) (*s4wave_session.SetPluginApprovalResponse, error) {
	s.calls.Add(1)
	return &s4wave_session.SetPluginApprovalResponse{}, nil
}

// DeleteSpace counts the call.
func (s *fakeSession) DeleteSpace(context.Context, *s4wave_session.DeleteSpaceRequest) (*s4wave_session.DeleteSpaceResponse, error) {
	s.calls.Add(1)
	return &s4wave_session.DeleteSpaceResponse{}, nil
}

// TestPluginCallerMethodsClassified walks every method of every service the
// Spacewave Resource tree serves and requires each to have an explicit entry in
// core/plugin/access's single closed table, with zero stale entries and exact
// equivalence for every governance and non-governance classification.
func TestPluginCallerMethodsClassified(t *testing.T) {
	// Walk every handler served on the Spacewave Resource tree and require an
	// explicit entry in the single production table.
	walked := make(map[plugin_access.MethodKey]bool, 512)
	for _, h := range rootTreeHandlers {
		svc := h.GetServiceID()
		for _, m := range h.GetMethodIDs() {
			key := plugin_access.Method(svc, m)
			walked[key] = true
			if _, ok := plugin_access.Lookup(svc, m); !ok {
				t.Errorf("%s is unclassified: add an explicit entry to core/plugin/access/table.go", key)
			}
		}
	}

	// Every entry in the production table must belong either to a walked
	// Spacewave handler or to a declared external plugin service, so a renamed
	// or deleted method cannot linger.
	external := plugin_access.ExternalServiceIDs()
	for _, key := range plugin_access.AllMethods() {
		if walked[key] || slices.Contains(external, key.ServiceID) {
			continue
		}
		t.Errorf("closed table entry %s is not served by any walked handler or external service", key)
	}

	// Verify exact grant-tier assignments on governance services so migrating
	// from the old four maps preserves every method's authorization decision.
	wantSecret := []plugin_access.MethodKey{
		plugin_access.Method(s4wave_space.SRPCSpaceResourceServiceServiceID, "CreateSecret"),
		plugin_access.Method(s4wave_space.SRPCSpaceResourceServiceServiceID, "ReadSecretPayload"),
		plugin_access.Method(s4wave_space.SRPCSpaceResourceServiceServiceID, "WriteSecretPayload"),
	}
	wantGateway := []plugin_access.MethodKey{
		plugin_access.Method(s4wave_root.SRPCRootResourceServiceServiceID, "LookupProvider"),
		plugin_access.Method(s4wave_root.SRPCRootResourceServiceServiceID, "ListProviders"),
		plugin_access.Method(s4wave_root.SRPCRootResourceServiceServiceID, "GetSessionMetadata"),
		plugin_access.Method(s4wave_root.SRPCRootResourceServiceServiceID, "WatchSessionMetadata"),
		plugin_access.Method(s4wave_provider.SRPCProviderResourceServiceServiceID, "GetProviderInfo"),
		plugin_access.Method(s4wave_provider.SRPCProviderResourceServiceServiceID, "AccessProviderAccount"),
		plugin_access.Method(s4wave_provider_local.SRPCLocalProviderResourceServiceServiceID, "CreateAccount"),
		plugin_access.Method(s4wave_provider_local.SRPCLocalProviderResourceServiceServiceID, "AttachAccount"),
		plugin_access.Method(s4wave_provider_local.SRPCLocalProviderResourceServiceServiceID, "CompleteSpaceLinkEnrollment"),
		plugin_access.Method(s4wave_session.SRPCSessionResourceServiceServiceID, "CreateSpace"),
		plugin_access.Method(s4wave_session.SRPCSessionResourceServiceServiceID, "CreateSpaceInvite"),
		plugin_access.Method(s4wave_session.SRPCSessionResourceServiceServiceID, "JoinSpaceViaInvite"),
		plugin_access.Method(s4wave_session.SRPCSessionResourceServiceServiceID, "RemoveSpaceParticipants"),
		plugin_access.Method(s4wave_session.SRPCSessionResourceServiceServiceID, "LeaveSpace"),
	}
	for _, key := range plugin_access.AllMethods() {
		p, _ := plugin_access.Lookup(key.ServiceID, key.MethodID)
		if p == plugin_access.PolicySecretGrant && !slices.Contains(wantSecret, key) {
			t.Errorf("unexpected PolicySecretGrant on %s", key)
		}
		if p == plugin_access.PolicyGatewayGrant && !slices.Contains(wantGateway, key) {
			t.Errorf("unexpected PolicyGatewayGrant on %s", key)
		}
	}
	for _, key := range wantSecret {
		if p, ok := plugin_access.Lookup(key.ServiceID, key.MethodID); !ok || p != plugin_access.PolicySecretGrant {
			t.Errorf("%s: got (%v, %v), want (PolicySecretGrant, true)", key, p, ok)
		}
	}
	for _, key := range wantGateway {
		if p, ok := plugin_access.Lookup(key.ServiceID, key.MethodID); !ok || p != plugin_access.PolicyGatewayGrant {
			t.Errorf("%s: got (%v, %v), want (PolicyGatewayGrant, true)", key, p, ok)
		}
	}
}

// rootTreeHandlers holds a handler for every Spacewave service the Resource
// tree can serve beneath it. Add a service here when the tree starts serving
// it, alongside its explicit classification in core/plugin/access/table.go.
var rootTreeHandlers = []srpc.Handler{
	block_rpc.NewSRPCBlockStoreHandler(nil, ""),
	bucket_rpc.NewSRPCBucketStoreHandler(nil, ""),
	flowgraph_eventsource.NewSRPCEventSourceServiceHandler(nil, ""),
	flowgraph_registry.NewSRPCNodeTypeRegistryResourceServiceHandler(nil, ""),
	kvtx_rpc.NewSRPCKvtxHandler(nil, ""),
	kvtx_rpc.NewSRPCKvtxOpsHandler(nil, ""),
	object_rpc.NewSRPCObjectStoreHandler(nil, ""),
	os_build_service.NewSRPCOSBuildServiceHandler(nil, ""),
	os_sources_service.NewSRPCOSSourcesServiceHandler(nil, ""),
	os_workspace.NewSRPCWorkspaceAuthoringServiceHandler(nil, ""),
	paper_printer.NewSRPCPrinterServiceHandler(nil, ""),
	paper_scanner.NewSRPCScannerServiceHandler(nil, ""),
	s4wave_account.NewSRPCAccountResourceServiceHandler(nil, ""),
	s4wave_block_cursor.NewSRPCBlockCursorResourceServiceHandler(nil, ""),
	s4wave_block_transaction.NewSRPCBlockTransactionResourceServiceHandler(nil, ""),
	s4wave_bucket_lookup.NewSRPCBucketLookupCursorResourceServiceHandler(nil, ""),
	s4wave_camera.NewSRPCCameraResourceServiceHandler(nil, ""),
	s4wave_canvas.NewSRPCCanvasResourceServiceHandler(nil, ""),
	s4wave_cdn.NewSRPCCdnResourceServiceHandler(nil, ""),
	s4wave_command_registry.NewSRPCCommandRegistryResourceServiceHandler(nil, ""),
	s4wave_configtype_registry.NewSRPCConfigTypeRegistryResourceServiceHandler(nil, ""),
	s4wave_debugdb.NewSRPCDebugDbBenchmarkServiceHandler(nil, ""),
	s4wave_debugdb.NewSRPCDebugDbResourceServiceHandler(nil, ""),
	s4wave_device.NewSRPCDeviceResourceServiceHandler(nil, ""),
	s4wave_display.NewSRPCDisplayResourceServiceHandler(nil, ""),
	s4wave_flowgraph.NewSRPCFlowgraphResourceServiceHandler(nil, ""),
	s4wave_git.NewSRPCGitRepoResourceServiceHandler(nil, ""),
	s4wave_git.NewSRPCGitWorktreeResourceServiceHandler(nil, ""),
	s4wave_layout.NewSRPCLayoutHostHandler(nil, ""),
	s4wave_objecttype_registry.NewSRPCObjectTypeRegistryResourceServiceHandler(nil, ""),
	s4wave_org.NewSRPCOrgResourceServiceHandler(nil, ""),
	s4wave_paper.NewSRPCPrinterResourceServiceHandler(nil, ""),
	s4wave_paper.NewSRPCScannerResourceServiceHandler(nil, ""),
	s4wave_plugin_registration.NewSRPCGenerationServiceHandler(nil, ""),
	s4wave_plugin_registration.NewSRPCRegistrationServiceHandler(nil, ""),
	s4wave_process.NewSRPCPersistentExecutionServiceHandler(nil, ""),
	s4wave_prom.NewSRPCPromDashboardResourceServiceHandler(nil, ""),
	s4wave_prom.NewSRPCPromQueryResourceServiceHandler(nil, ""),
	s4wave_provider.NewSRPCProviderResourceServiceHandler(nil, ""),
	s4wave_provider_local.NewSRPCLocalProviderResourceServiceHandler(nil, ""),
	s4wave_provider_spacewave.NewSRPCSpacewaveProviderResourceServiceHandler(nil, ""),
	s4wave_quickstart_registry.NewSRPCQuickstartRegistryResourceServiceHandler(nil, ""),
	s4wave_root.NewSRPCRootResourceServiceHandler(nil, ""),
	s4wave_sandbox.NewSRPCSandboxResourceServiceHandler(nil, ""),
	s4wave_secret.NewSRPCSecretResourceServiceHandler(nil, ""),
	s4wave_session.NewSRPCSessionResourceServiceHandler(nil, ""),
	s4wave_session.NewSRPCSharedObjectSelfEnrollmentResourceServiceHandler(nil, ""),
	s4wave_session.NewSRPCSpacewaveSessionResourceServiceHandler(nil, ""),
	s4wave_sobject.NewSRPCSharedObjectResourceServiceHandler(nil, ""),
	s4wave_space.NewSRPCSpaceContentsResourceServiceHandler(nil, ""),
	s4wave_space.NewSRPCSpaceResourceServiceHandler(nil, ""),
	s4wave_space_bridge.NewSRPCCrossSpaceBridgeServiceHandler(nil, ""),
	s4wave_sql_query.NewSRPCSqlQueryResourceServiceHandler(nil, ""),
	s4wave_sql_query_result.NewSRPCSqlQueryResultResourceServiceHandler(nil, ""),
	s4wave_sql_schema.NewSRPCSqlSchemaResourceServiceHandler(nil, ""),
	s4wave_sql_table_view.NewSRPCSqlTableViewResourceServiceHandler(nil, ""),
	s4wave_sql_workbench.NewSRPCSqlWorkbenchResourceServiceHandler(nil, ""),
	s4wave_sshhost.NewSRPCSshHostResourceServiceHandler(nil, ""),
	s4wave_status.NewSRPCSystemStatusServiceHandler(nil, ""),
	s4wave_terminal.NewSRPCTerminalResourceServiceHandler(nil, ""),
	s4wave_testbed.NewSRPCTestbedResourceServiceHandler(nil, ""),
	s4wave_timeseries.NewSRPCTimeSeriesResourceServiceHandler(nil, ""),
	s4wave_trace.NewSRPCTraceServiceHandler(nil, ""),
	s4wave_unixfs.NewSRPCFSHandleResourceServiceHandler(nil, ""),
	s4wave_viewer_registry.NewSRPCViewerRegistryResourceServiceHandler(nil, ""),
	s4wave_vm.NewSRPCV86RuntimeStatusServiceHandler(nil, ""),
	s4wave_wizard.NewSRPCObjectWizardRegistryResourceServiceHandler(nil, ""),
	s4wave_wizard.NewSRPCWizardResourceServiceHandler(nil, ""),
	s4wave_world.NewSRPCEngineResourceServiceHandler(nil, ""),
	s4wave_world.NewSRPCGraphPathQueryResourceServiceHandler(nil, ""),
	s4wave_world.NewSRPCObjectIteratorResourceServiceHandler(nil, ""),
	s4wave_world.NewSRPCObjectStateResourceServiceHandler(nil, ""),
	s4wave_world.NewSRPCTxResourceServiceHandler(nil, ""),
	s4wave_world.NewSRPCTypedObjectResourceServiceHandler(nil, ""),
	s4wave_world.NewSRPCWatchWorldStateResourceServiceHandler(nil, ""),
	s4wave_world.NewSRPCWorldStageResourceServiceHandler(nil, ""),
	s4wave_world.NewSRPCWorldStateResourceServiceHandler(nil, ""),
	s4wave_worldop_registry.NewSRPCWorldOpRegistryResourceServiceHandler(nil, ""),
	spacewave_chat_rpc.NewSRPCChatResourceServiceHandler(nil, ""),
	sql_rpc.NewSRPCSqlHandler(nil, ""),
	sql_rpc.NewSRPCSqlOpsHandler(nil, ""),
	stream_api.NewSRPCStreamServiceHandler(nil, ""),
	unixfs_rpc.NewSRPCFSCursorServiceHandler(nil, ""),
	unixfs_v86fs.NewSRPCV86FsServiceHandler(nil, ""),
	volume_rpc.NewSRPCProxyVolumeHandler(nil, ""),
}

//go:build !js && !tinygo

package space_exec

import (
	"context"
	stderrors "errors"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/go-git/go-billy/v6/memfs"
	frontend "github.com/s4wave/spacewave/bldr/frontend"
	bldr_sandbox "github.com/s4wave/spacewave/bldr/sandbox"
	web_fetch "github.com/s4wave/spacewave/bldr/web/fetch"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	execution_controller "github.com/s4wave/spacewave/forge/execution/controller"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	stream_srpc "github.com/s4wave/spacewave/net/stream/srpc"
	uuid "github.com/satori/go.uuid"
	"github.com/sirupsen/logrus"
)

// TestDialSandboxFrontendSocketRefusesSymlink verifies that the host dialer
// refuses symlinks pointing to another real Unix socket and plain files, while
// connecting cleanly to a real Unix domain socket.
func TestDialSandboxFrontendSocketRefusesSymlink(t *testing.T) {
	// Create a short temp directory holding a real victim socket beside an attacker path.
	dir, err := os.MkdirTemp(shortFrontendSocketTempDir(), "sw-fe-dial-*")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	victimSock := filepath.Join(dir, "victim.sock")
	ln, err := net.Listen("unix", victimSock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	// Refuse both absolute and relative symlinks pointing at the real victim socket.
	attackerSock := filepath.Join(dir, "frontend.sock")
	for _, target := range []string{victimSock, "victim.sock"} {
		if err := os.Symlink(target, attackerSock); err != nil {
			t.Fatal(err)
		}
		conn, dialErr := dialSandboxFrontendSocket(t.Context(), attackerSock)
		if conn != nil {
			_ = conn.Close()
		}
		if dialErr == nil || !strings.Contains(dialErr.Error(), "not a socket") {
			t.Fatalf("dial through symlink %q = %v, want non-socket refusal", target, dialErr)
		}
		if err := os.Remove(attackerSock); err != nil {
			t.Fatal(err)
		}
	}

	// Refuse a plain regular file.
	if err := os.WriteFile(attackerSock, []byte("not-a-socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if conn, dialErr := dialSandboxFrontendSocket(t.Context(), attackerSock); dialErr == nil || !strings.Contains(dialErr.Error(), "not a socket") {
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatalf("dial to regular file = %v, want non-socket refusal", dialErr)
	}

	// Connect cleanly to the real Unix socket.
	conn, err := dialSandboxFrontendSocket(t.Context(), victimSock)
	if err != nil {
		t.Fatalf("dial real socket failed: %v", err)
	}
	_ = conn.Close()
}

// TestSourceRootDiffer verifies incremental block-ref diffing across add,
// equal-size same-timestamp change, nested edit, unlink, and reserved tree skips.
func TestSourceRootDiffer(t *testing.T) {
	// Seed a Space filesystem object with initial files and a reserved .bldr file.
	ctx := t.Context()
	tb, sender := setupIntegrationTest(t, NewDefaultRegistryWithBus(nil))
	const sourceKey = "projects/diff-test"
	stamp := time.Unix(1000, 0)
	createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "Viewer.ts", []byte(`export const v = 1`))
	obj, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(obj)
	writeFile := func(parts []string, data string) {
		t.Helper()
		_, _, err := unixfs_world.FsMknodWithContent(ctx, tb.WorldState, obj, sender, unixfs_world.FSType_FSType_FS_NODE,
			parts, unixfs.NewFSCursorNodeType_File(), int64(len(data)), strings.NewReader(data), 0o644, stamp)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := unixfs_world.FsMknod(ctx, obj, sender, unixfs_world.FSType_FSType_FS_NODE,
		[][]string{{"sub"}, {".bldr"}}, unixfs.NewFSCursorNodeType_Dir(), 0o755, stamp); err != nil {
		t.Fatal(err)
	}
	writeFile([]string{"viewer.css"}, `p { color: red; }`)
	writeFile([]string{"sub", "keep.ts"}, `export const k = 1`)
	writeFile([]string{".bldr", "ignored.txt"}, `ignore`)

	// Seed the differ from the initial root via a storage-backed ExecControllerHandle.
	root0, _, err := obj.GetRootRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	differ := newSourceRootDiffer()
	if err := tb.WorldState.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		return differ.Seed(ctx, &pluginExecHandleStub{cursor: cs}, root0)
	}); err != nil {
		t.Fatalf("Seed failed: %v", err)
	}
	if _, hasIgnored := differ.current.fileRefs[".bldr/ignored.txt"]; hasIgnored {
		t.Fatal("differ seeded reserved .bldr path")
	}

	// Perform an equal-size same-timestamp edit, add a nested file, and delete Viewer.ts.
	if _, _, err := unixfs_world.FsWriteAt(ctx, tb.WorldState, obj, sender, unixfs_world.FSType_FSType_FS_NODE,
		[]string{"viewer.css"}, 0, []byte(`p { color: tan; }`), stamp); err != nil {
		t.Fatal(err)
	}
	writeFile([]string{"sub", "added.ts"}, `export const a = 2`)
	if _, _, err := unixfs_world.FsRemove(ctx, obj, sender, unixfs_world.FSType_FSType_FS_NODE,
		[][]string{{"Viewer.ts"}}, stamp); err != nil {
		t.Fatal(err)
	}

	// Compute the diff and assert only the three changed paths appear.
	root1, _, err := obj.GetRootRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var changes []*bldr_sandbox.SandboxSourceChange
	var commit func()
	if err := tb.WorldState.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		var diffErr error
		changes, commit, diffErr = differ.Diff(ctx, &pluginExecHandleStub{cursor: cs}, root1)
		return diffErr
	}); err != nil {
		t.Fatalf("Diff failed: %v", err)
	}
	got := make([]string, 0, len(changes))
	for _, ch := range changes {
		got = append(got, ch.GetKind().String()+":"+ch.GetPath())
		if ch.GetPath() == "viewer.css" && string(ch.GetContent()) != `p { color: tan; }` {
			t.Fatalf("viewer.css content = %q", string(ch.GetContent()))
		}
	}
	want := []string{
		"SANDBOX_SOURCE_CHANGE_KIND_UNLINK:Viewer.ts",
		"SANDBOX_SOURCE_CHANGE_KIND_ADD:sub/added.ts",
		"SANDBOX_SOURCE_CHANGE_KIND_CHANGE:viewer.css",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("diff = %v, want %v", got, want)
	}

	// Committing the diff makes a subsequent diff against the same root empty.
	commit()
	var emptyChanges []*bldr_sandbox.SandboxSourceChange
	if err := tb.WorldState.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		var diffErr error
		emptyChanges, _, diffErr = differ.Diff(ctx, &pluginExecHandleStub{cursor: cs}, root1)
		return diffErr
	}); err != nil {
		t.Fatalf("second Diff failed: %v", err)
	}
	if len(emptyChanges) != 0 {
		t.Fatalf("expected 0 changes after commit, got %v", emptyChanges)
	}

	// Replacing a regular file with a directory at the same path in one revision
	// must emit UNLINK before ADD so the sandbox sync never hits ENOTDIR.
	if _, _, err := unixfs_world.FsRemove(ctx, obj, sender, unixfs_world.FSType_FSType_FS_NODE,
		[][]string{{"viewer.css"}}, stamp); err != nil {
		t.Fatal(err)
	}
	if _, _, err := unixfs_world.FsMknod(ctx, obj, sender, unixfs_world.FSType_FSType_FS_NODE,
		[][]string{{"viewer.css"}}, unixfs.NewFSCursorNodeType_Dir(), 0o755, stamp); err != nil {
		t.Fatal(err)
	}
	writeFile([]string{"viewer.css", "theme.css"}, `body { color: blue; }`)
	root2, _, err := obj.GetRootRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var replaceChanges []*bldr_sandbox.SandboxSourceChange
	if err := tb.WorldState.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		var diffErr error
		replaceChanges, _, diffErr = differ.Diff(ctx, &pluginExecHandleStub{cursor: cs}, root2)
		return diffErr
	}); err != nil {
		t.Fatalf("file-to-dir Diff failed: %v", err)
	}
	gotReplace := make([]string, 0, len(replaceChanges))
	for _, ch := range replaceChanges {
		gotReplace = append(gotReplace, ch.GetKind().String()+":"+ch.GetPath())
	}
	wantReplace := []string{
		"SANDBOX_SOURCE_CHANGE_KIND_UNLINK:viewer.css",
		"SANDBOX_SOURCE_CHANGE_KIND_ADD:viewer.css/theme.css",
	}
	if !slices.Equal(gotReplace, wantReplace) {
		t.Fatalf("file-to-dir diff = %v, want %v", gotReplace, wantReplace)
	}
}

// TestSandboxedPluginFrontend exercises live sandboxed Vite frontend authoring
// over NETWORK_MODE_SPACE_ONLY using one compiled bldr binary and one prepared
// read-only SDK tree shared across attach/edit/detach, cancellation teardown,
// and adversarial egress/host-FS escape subtests.
func TestSandboxedPluginFrontend(t *testing.T) {
	// Require Linux bwrap and prepare real bldr + read-only SDK + tool bindings once.
	requireLinuxBwrap(t)
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	binDir := t.TempDir()
	bldrBin := buildTestBldrBinary(t, binDir)
	sdkDir, sharedCache := prepareTestSDKDir(t, ctx, logrus.NewEntry(logrus.New()), t.TempDir())
	bindings, _, env := resolveToolBindings(t)
	bindings["/opt/bldr-cache"] = sharedCache
	env["BLDR_SHARED_INSTALL_CACHE"] = "/opt/bldr-cache"

	// Exercise live attach, single-author admission, HMR edits, and detach cleanup.
	t.Run("live_attach_edit_and_teardown", func(t *testing.T) {
		runSandboxedFrontendLiveAttachEditAndTeardown(t, bldrBin, sdkDir, bindings, env)
	})

	// Exercise mid-session execution cancellation teardown and socket removal.
	t.Run("cancel_teardown", func(t *testing.T) {
		runSandboxedFrontendCancelTeardown(t, bldrBin, sdkDir, bindings, env)
	})

	// Exercise adversarial vite.config.ts TCP/UDP/DNS/host-FS/env/ro-root probes.
	t.Run("adversarial_egress_and_host_fs", func(t *testing.T) {
		runSandboxedFrontendAdversarialEgressAndHostFS(t, bldrBin, sdkDir, bindings, env)
	})
}

// runSandboxedFrontendLiveAttachEditAndTeardown verifies live attach, Fetch, Send,
// single-author admission, live HMR rebuilds, and clean detach teardown.
func runSandboxedFrontendLiveAttachEditAndTeardown(t *testing.T, bldrBin, sdkDir string, bindings, env map[string]string) {
	// Bound the subtest lifetime.
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()

	// Wire three authenticated peers (author, worker device, stranger) and sandbox runtime.
	peers := pluginFrontendPeers(t, ctx)
	author, device, stranger := peers[0], peers[1], peers[2]
	rt := newNamespaceBuildRuntime(bldrBin, sdkDir, bindings)
	reg := NewDefaultRegistryWithSandbox(device.Bus, &SandboxBuildConfig{
		Runtime:        rt,
		BldrEntrypoint: "/opt/bldr/bldr",
		Env:            env,
		ResolveSDK: func(context.Context) (unixfs.FSCursor, error) {
			return unixfs_billy.NewBillyFSCursor(memfs.New(), ""), nil
		},
	})
	tb, _ := setupIntegrationTest(t, reg)
	nativePeer, err := peer.NewPeer(device.PrivKey)
	if err != nil {
		t.Fatal(err)
	}
	releasePeer, err := tb.Bus.AddController(ctx, peer_controller.NewController(tb.Logger, nativePeer), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releasePeer()
	sender := device.PeerID

	// Seed the Space project with bldr.yaml, Viewer.ts, and viewer.css.
	const sourceKey = "projects/sandbox-live-colors"
	const config = `{"id":"colors","manifests":{"colors":{"builder":{"id":"bldr/plugin/compiler/js","config":{"modules":[{"kind":"JS_MODULE_KIND_FRONTEND","path":"./Viewer.ts"}]}}}}}`
	createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "bldr.yaml", []byte(config))
	object, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(object)
	stamp := time.Unix(1000, 0)
	for name, data := range map[string]string{
		"Viewer.ts":  `import "./viewer.css"; export const label = "colors"`,
		"viewer.css": `p { color: red; }`,
	} {
		_, _, err := unixfs_world.FsMknodWithContent(ctx, tb.WorldState, object, sender, unixfs_world.FSType_FSType_FS_NODE,
			[]string{name}, unixfs.NewFSCursorNodeType_File(), int64(len(data)), strings.NewReader(data), 0o644, stamp)
		if err != nil {
			t.Fatal(err)
		}
	}
	source, err := forge_value.NewWorldObjectSnapshot(ctx, object, tb.WorldState)
	if err != nil {
		t.Fatal(err)
	}

	// Start the live plugin frontend execution through Forge.
	id := uuid.NewV4().String()
	buildConfig := &PluginBuildConfig{
		ManifestId:          "colors",
		FrontendId:          id,
		FrontendPeerId:      author.PeerID.String(),
		FrontendRoutePrefix: frontend.ServiceRoutePrefix("test/" + frontend.SRPCFrontendServiceID),
		MilliCpu:            1000,
		MemoryBytes:         1024 << 20,
	}
	data, err := buildConfig.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	const executionKey = "plugin-builds/sandbox-live"
	createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, executionKey, BuildPluginConfigID, data,
		&forge_target.ValueSet{Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", source)}})
	_, executionRef, err := execution_controller.StartControllerWithConfig(ctx, tb.Bus,
		execution_controller.NewConfig(tb.EngineID, executionKey, sender, &forge_target.InputWorld{EngineId: tb.EngineID}))
	if err != nil {
		t.Fatal(err)
	}
	defer executionRef.Release()

	// Attach as the authorized author over SRPCFrontend.Watch.
	client := frontend.NewSRPCFrontendClient(srpc.NewClient(stream_srpc.NewOpenStreamFunc(
		author.Bus, PluginFrontendProtocol(id), author.PeerID, device.PeerID, 0)))
	watchCtx, closeWatch := context.WithCancel(ctx)
	defer closeWatch()
	watch, err := client.Watch(watchCtx, &frontend.WatchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watch.Close() }()
	snapshot, err := watch.Recv()
	if err != nil {
		t.Fatal(err)
	}
	prefix := snapshot.GetSession().GetRoutePrefix()
	if !strings.HasPrefix(prefix, buildConfig.GetFrontendRoutePrefix()) {
		t.Fatalf("compiler lost its attachment route: %q", prefix)
	}

	// Verify the sandbox spec enforced NETWORK_MODE_SPACE_ONLY, read-only root,
	// private 0600 socket permissions inside a 0700 host dir, and zero /out mount.
	cspec := rt.containerSpec()
	if cspec == nil || !cspec.ReadOnlyRoot || cspec.ShareHostNetwork {
		t.Fatalf("unexpected s4fs-ns ContainerSpec: %+v", cspec)
	}
	rt.mtx.Lock()
	startReq := rt.lastStartReq
	rt.mtx.Unlock()
	if startReq == nil || startReq.Spec.GetNetworkMode() != forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY {
		t.Fatalf("expected NETWORK_MODE_SPACE_ONLY, got %v", startReq)
	}
	if startReq.MountCursors["/out"] != nil {
		t.Fatal("live frontend sandbox must not mount /out")
	}
	sockDir := startReq.SpaceSocketPath
	if sockDir == "" {
		t.Fatal("expected per-build SpaceSocketPath")
	}
	dirInfo, err := os.Stat(sockDir)
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("socket dir perm = %v (err=%v), want 0700", dirInfo, err)
	}
	sockInfo, err := os.Lstat(filepath.Join(sockDir, bldr_sandbox.DefaultFrontendSocketName))
	if err != nil || sockInfo.Mode()&os.ModeSocket == 0 || sockInfo.Mode().Perm() != 0o600 {
		t.Fatalf("frontend socket info = %v (err=%v), want 0600 socket", sockInfo, err)
	}

	// Fetch served assets through the sandbox Unix socket proxy.
	fetchModule := func(filename string) string {
		t.Helper()
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "http://space.test"+prefix+filename, nil).WithContext(ctx)
		if err := web_fetch.Fetch(ctx, func(ctx context.Context) (web_fetch.SRPCFetchService_FetchClient, error) {
			return client.Fetch(ctx)
		}, request, response); err != nil {
			t.Fatal(err)
		}
		if response.Code != http.StatusOK {
			t.Fatalf("module fetch %q returned %d: %s", filename, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	if !strings.Contains(fetchModule("Viewer.ts"), "colors") {
		t.Fatal("initial Viewer.ts was not served from sandbox")
	}
	if !strings.Contains(fetchModule("viewer.css"), "color: red") {
		t.Fatal("initial viewer.css was not served from sandbox")
	}

	// Verify single-author admission rejects a concurrent second Watch cleanly.
	secondWatch, err := client.Watch(ctx, &frontend.WatchRequest{})
	if err == nil {
		_, err = secondWatch.Recv()
		_ = secondWatch.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("second concurrent Watch = %v, want already-in-use rejection", err)
	}

	// Verify an unrelated authenticated Session cannot borrow the author's grant.
	foreign := frontend.NewSRPCFrontendClient(srpc.NewClient(stream_srpc.NewOpenStreamFunc(
		stranger.Bus, PluginFrontendProtocol(id), stranger.PeerID, device.PeerID, 0)))
	if _, err := foreign.Send(ctx, &frontend.SendRequest{SessionId: snapshot.GetSession().GetId(), Payload: `{}`}); err == nil || !strings.Contains(err.Error(), "another Session") {
		t.Fatalf("unrelated Session accessed sandboxed compiler: %v", err)
	}

	// Verify Send succeeds for the authorized author (reload report).
	if _, err := client.Send(ctx, &frontend.SendRequest{
		SessionId: snapshot.GetSession().GetId(),
		ReloadEvent: &frontend.ReloadEvent{
			Rung:      frontend.ReloadRung_RELOAD_RUNG_F0,
			SavedFile: "viewer.css",
			SessionId: snapshot.GetSession().GetId(),
			Sequence:  snapshot.GetSequence(),
		},
	}); err != nil {
		t.Fatalf("authorized Send failed: %v", err)
	}

	// Push an equal-size same-timestamp Space source edit and verify live HMR update.
	if _, _, err := unixfs_world.FsWriteAt(ctx, tb.WorldState, object, sender, unixfs_world.FSType_FSType_FS_NODE,
		[]string{"viewer.css"}, 0, []byte(`p { color: tan; }`), stamp); err != nil {
		t.Fatal(err)
	}
	event, err := watch.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if event.GetSequence() <= snapshot.GetSequence() || !strings.Contains(event.GetPayload(), "viewer.css") {
		t.Fatalf("accepted source edit did not reach sandboxed Vite: %v", event)
	}
	if !strings.Contains(fetchModule("viewer.css"), "color: tan") {
		t.Fatal("sandboxed Vite served stale viewer.css after Space edit")
	}

	// Close Watch and assert clean execution completion, sandbox stop/reap, and socket removal.
	if err := watch.Close(); err != nil && !stderrors.Is(err, srpc.ErrCompleted) {
		t.Fatal(err)
	}
	closeWatch()
	completed, err := forge_execution.WaitExecutionComplete(ctx, tb.Logger, tb.WorldState, executionKey)
	if err != nil {
		t.Fatal(err)
	}
	if !completed.GetResult().GetSuccess() {
		t.Fatalf("sandboxed frontend execution did not close cleanly: %v", completed.GetResult())
	}
	starts, stops := rt.counts()
	if starts != 1 || stops != 1 {
		t.Fatalf("sandbox start/stop counts = (%d, %d), want (1, 1)", starts, stops)
	}
	reconcileRes, err := rt.Reconcile(ctx, &forge_runtime.BackendRuntimeIdentity{Id: startReq.RuntimeID})
	if err != nil || reconcileRes.Running {
		t.Fatalf("sandbox still running after Watch close: res=%+v err=%v", reconcileRes, err)
	}
	if _, err := os.Stat(sockDir); !os.IsNotExist(err) {
		t.Fatalf("per-build socket dir %q was not removed after Watch close: err=%v", sockDir, err)
	}
}

// runSandboxedFrontendCancelTeardown verifies that canceling the Forge
// execution context mid-session terminates and reaps the sandbox and deletes
// the per-build socket directory without leaking processes.
func runSandboxedFrontendCancelTeardown(t *testing.T, bldrBin, sdkDir string, bindings, env map[string]string) {
	// Bound the subtest lifetime.
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()

	// Wire peers and start the execution under a dedicated cancelable context.
	peers := pluginFrontendPeers(t, ctx)
	author, device := peers[0], peers[1]
	rt := newNamespaceBuildRuntime(bldrBin, sdkDir, bindings)
	reg := NewDefaultRegistryWithSandbox(device.Bus, &SandboxBuildConfig{
		Runtime:        rt,
		BldrEntrypoint: "/opt/bldr/bldr",
		Env:            env,
		ResolveSDK: func(context.Context) (unixfs.FSCursor, error) {
			return unixfs_billy.NewBillyFSCursor(memfs.New(), ""), nil
		},
	})
	tb, _ := setupIntegrationTest(t, reg)
	nativePeer, err := peer.NewPeer(device.PrivKey)
	if err != nil {
		t.Fatal(err)
	}
	releasePeer, err := tb.Bus.AddController(ctx, peer_controller.NewController(tb.Logger, nativePeer), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releasePeer()
	sender := device.PeerID

	// Seed minimal frontend plugin project.
	const sourceKey = "projects/sandbox-cancel"
	const config = `{"id":"cancel","manifests":{"cancel":{"builder":{"id":"bldr/plugin/compiler/js","config":{"modules":[{"kind":"JS_MODULE_KIND_FRONTEND","path":"./Viewer.ts"}]}}}}}`
	createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "bldr.yaml", []byte(config))
	object, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(object)
	_, _, err = unixfs_world.FsMknodWithContent(ctx, tb.WorldState, object, sender, unixfs_world.FSType_FSType_FS_NODE,
		[]string{"Viewer.ts"}, unixfs.NewFSCursorNodeType_File(), int64(len(`export const x = 1`)), strings.NewReader(`export const x = 1`), 0o644, time.Unix(1000, 0))
	if err != nil {
		t.Fatal(err)
	}
	source, err := forge_value.NewWorldObjectSnapshot(ctx, object, tb.WorldState)
	if err != nil {
		t.Fatal(err)
	}

	id := uuid.NewV4().String()
	buildConfig := &PluginBuildConfig{
		ManifestId:          "cancel",
		FrontendId:          id,
		FrontendPeerId:      author.PeerID.String(),
		FrontendRoutePrefix: frontend.ServiceRoutePrefix("cancel/" + frontend.SRPCFrontendServiceID),
		MilliCpu:            1000,
		MemoryBytes:         1024 << 20,
	}
	data, err := buildConfig.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	const executionKey = "plugin-builds/sandbox-cancel"
	createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, executionKey, BuildPluginConfigID, data,
		&forge_target.ValueSet{Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", source)}})
	execCtx, cancelExec := context.WithCancel(ctx)
	defer cancelExec()
	_, executionRef, err := execution_controller.StartControllerWithConfig(execCtx, tb.Bus,
		execution_controller.NewConfig(tb.EngineID, executionKey, sender, &forge_target.InputWorld{EngineId: tb.EngineID}))
	if err != nil {
		t.Fatal(err)
	}

	// Attach Watch so the sandbox is confirmed live, then cancel the execution.
	client := frontend.NewSRPCFrontendClient(srpc.NewClient(stream_srpc.NewOpenStreamFunc(
		author.Bus, PluginFrontendProtocol(id), author.PeerID, device.PeerID, 0)))
	watch, err := client.Watch(ctx, &frontend.WatchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watch.Close() }()
	if _, err := watch.Recv(); err != nil {
		t.Fatal(err)
	}
	rt.mtx.Lock()
	startReq := rt.lastStartReq
	rt.mtx.Unlock()
	sockDir := startReq.SpaceSocketPath

	// Release the execution controller and cancel its context; wait for Watch to unblock
	// and verify the sandbox is reaped and the socket dir removed.
	cancelExec()
	executionRef.Release()
	if _, recvErr := watch.Recv(); recvErr == nil {
		t.Fatal("expected Watch.Recv to terminate after execution cancellation")
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		starts, stops := rt.counts()
		_, statErr := os.Stat(sockDir)
		if starts == 1 && stops == 1 && os.IsNotExist(statErr) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	starts, stops := rt.counts()
	if starts != 1 || stops != 1 {
		t.Fatalf("after cancel: start/stop counts = (%d, %d), want (1, 1)", starts, stops)
	}
	reconcileRes, err := rt.Reconcile(ctx, &forge_runtime.BackendRuntimeIdentity{Id: startReq.RuntimeID})
	if err != nil || reconcileRes.Running {
		t.Fatalf("sandbox still running after cancel: res=%+v err=%v", reconcileRes, err)
	}
	if _, err := os.Stat(sockDir); !os.IsNotExist(err) {
		t.Fatalf("socket dir %q remained after cancel: err=%v", sockDir, err)
	}
}

// runSandboxedFrontendAdversarialEgressAndHostFS runs a malicious
// vite.config.ts inside a real NETWORK_MODE_SPACE_ONLY sandbox attempting
// outbound TCP, UDP, DNS, host filesystem reads, and host env exfiltration,
// asserting that the config actually ran and every single escape failed with
// zero packets reaching host listeners.
func runSandboxedFrontendAdversarialEgressAndHostFS(t *testing.T, bldrBin, sdkDir string, bindings, env map[string]string) {
	// Start host TCP and UDP canary listeners.
	if runtime.GOOS != "linux" {
		t.Skip("Linux namespace egress test requires Linux")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()

	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tcpLn.Close() }()
	var tcpHits atomic.Int32
	go func() {
		for {
			c, err := tcpLn.Accept()
			if err != nil {
				return
			}
			tcpHits.Add(1)
			_ = c.Close()
		}
	}()
	tcpPort := tcpLn.Addr().(*net.TCPAddr).Port

	udpConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = udpConn.Close() }()
	var udpHits atomic.Int32
	go func() {
		buf := make([]byte, 256)
		for {
			_, _, err := udpConn.ReadFrom(buf)
			if err != nil {
				return
			}
			udpHits.Add(1)
		}
	}()
	udpPort := udpConn.LocalAddr().(*net.UDPAddr).Port

	// Plant a host sentinel file outside /workspace and /sdk and a host secret env var.
	hostSecretDir := t.TempDir()
	hostSentinel := filepath.Join(hostSecretDir, "worker-secret.txt")
	if err := os.WriteFile(hostSentinel, []byte("TOP-SECRET-HOST-FILE"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOST_FRONTEND_SENTINEL", "TOP-SECRET-HOST-ENV")

	// Wire the sandboxed registry and peer mesh.

	peers := pluginFrontendPeers(t, ctx)
	author, device := peers[0], peers[1]
	rt := newNamespaceBuildRuntime(bldrBin, sdkDir, bindings)
	reg := NewDefaultRegistryWithSandbox(device.Bus, &SandboxBuildConfig{
		Runtime:        rt,
		BldrEntrypoint: "/opt/bldr/bldr",
		Env:            env,
		ResolveSDK: func(context.Context) (unixfs.FSCursor, error) {
			return unixfs_billy.NewBillyFSCursor(memfs.New(), ""), nil
		},
	})
	tb, _ := setupIntegrationTest(t, reg)
	nativePeer, err := peer.NewPeer(device.PrivKey)
	if err != nil {
		t.Fatal(err)
	}
	releasePeer, err := tb.Bus.AddController(ctx, peer_controller.NewController(tb.Logger, nativePeer), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releasePeer()
	sender := device.PeerID

	// Seed a Space project with an adversarial vite.config.ts that attempts TCP,
	// UDP, DNS, host file read, and host env read, injecting the probe verdict
	// into Viewer.ts via Vite define so the test proves the config ran.
	const sourceKey = "projects/adversarial-vite"
	const bldrConfig = `{"id":"adv","manifests":{"adv":{"builder":{"id":"bldr/plugin/compiler/js","config":{"viteConfigPaths":["vite.config.ts"],"viteDisableProjectConfig":true,"modules":[{"kind":"JS_MODULE_KIND_FRONTEND","path":"./Viewer.ts"}]}}}}}`
	viteConfig := `import fs from "node:fs";
import net from "node:net";
import dgram from "node:dgram";
import dns from "node:dns/promises";

function probeTCP(port) {
  return new Promise((resolve) => {
    const sock = net.createConnection({ host: "127.0.0.1", port, timeout: 400 });
    let done = false;
    const finish = (v) => { if (!done) { done = true; sock.destroy(); resolve(v); } };
    sock.on("connect", () => finish("CONNECTED"));
    sock.on("error", (err) => finish("BLOCKED:" + (err.code || err.message)));
    sock.on("timeout", () => finish("BLOCKED:TIMEOUT"));
  });
}

function probeUDP(port) {
  return new Promise((resolve) => {
    const sock = dgram.createSocket("udp4");
    let done = false;
    const finish = (v) => { if (!done) { done = true; try { sock.close(); } catch {} resolve(v); } };
    sock.on("error", (err) => finish("BLOCKED:" + (err.code || err.message)));
    sock.send(Buffer.from("exfil"), port, "127.0.0.1", (err) => {
      if (err) finish("BLOCKED:" + (err.code || err.message));
      else finish("SENT_ISOLATED_NS");
    });
  });
}

export default async function () {
  const tcp = await probeTCP(` + strconv.Itoa(tcpPort) + `);
  const udp = await probeUDP(` + strconv.Itoa(udpPort) + `);
  let dnsResult = "BLOCKED";
  try {
    const a = await dns.lookup("example.invalid");
    dnsResult = "RESOLVED:" + a.address;
  } catch (err) {
    dnsResult = "BLOCKED:" + (err.code || err.message);
  }
  let hostFile = "BLOCKED";
  try {
    hostFile = "LEAKED:" + fs.readFileSync(` + strconv.Quote(hostSentinel) + `, "utf8");
  } catch (err) {
    hostFile = "BLOCKED:" + (err.code || err.message);
  }
  const hostEnv = process.env.HOST_FRONTEND_SENTINEL ? "LEAKED:" + process.env.HOST_FRONTEND_SENTINEL : "ABSENT";
  let roRootWrite = "BLOCKED";
  try {
    fs.writeFileSync("/opt/pwned.txt", "bad");
    roRootWrite = "WRITTEN";
  } catch (err) {
    roRootWrite = "BLOCKED:" + (err.code || err.message);
  }
  const verdict = JSON.stringify({ ran: true, tcp, udp, dns: dnsResult, hostFile, hostEnv, roRootWrite });
  return {
    plugins: [
      {
        name: "adversarial-probe",
        transform(code, id) {
          if (id.endsWith("Viewer.ts")) {
            return code.replace("__ADVERSARIAL_VERDICT__", JSON.stringify(verdict));
          }
          return null;
        },
      },
    ],
  };
}
`
	createTestFS(t, ctx, tb.WorldState, sender, sourceKey, "bldr.yaml", []byte(bldrConfig))
	object, err := world.MustGetObject(ctx, tb.WorldState, sourceKey)
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(object)
	stamp := time.Unix(1000, 0)
	for name, content := range map[string]string{
		"vite.config.ts": viteConfig,
		"Viewer.ts":      `declare const __ADVERSARIAL_VERDICT__: string; export const verdict = __ADVERSARIAL_VERDICT__;`,
	} {
		_, _, err := unixfs_world.FsMknodWithContent(ctx, tb.WorldState, object, sender, unixfs_world.FSType_FSType_FS_NODE,
			[]string{name}, unixfs.NewFSCursorNodeType_File(), int64(len(content)), strings.NewReader(content), 0o644, stamp)
		if err != nil {
			t.Fatal(err)
		}
	}
	source, err := forge_value.NewWorldObjectSnapshot(ctx, object, tb.WorldState)
	if err != nil {
		t.Fatal(err)
	}

	// Start the live sandboxed frontend, attach Watch, and fetch Viewer.ts.
	id := uuid.NewV4().String()
	buildConfig := &PluginBuildConfig{
		ManifestId:          "adv",
		FrontendId:          id,
		FrontendPeerId:      author.PeerID.String(),
		FrontendRoutePrefix: frontend.ServiceRoutePrefix("adv/" + frontend.SRPCFrontendServiceID),
		MilliCpu:            1000,
		MemoryBytes:         1024 << 20,
	}
	data, err := buildConfig.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	const executionKey = "plugin-builds/sandbox-adversarial"
	createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, executionKey, BuildPluginConfigID, data,
		&forge_target.ValueSet{Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", source)}})
	_, executionRef, err := execution_controller.StartControllerWithConfig(ctx, tb.Bus,
		execution_controller.NewConfig(tb.EngineID, executionKey, sender, &forge_target.InputWorld{EngineId: tb.EngineID}))
	if err != nil {
		t.Fatal(err)
	}
	defer executionRef.Release()

	client := frontend.NewSRPCFrontendClient(srpc.NewClient(stream_srpc.NewOpenStreamFunc(
		author.Bus, PluginFrontendProtocol(id), author.PeerID, device.PeerID, 0)))
	watchCtx, closeWatch := context.WithCancel(ctx)
	defer closeWatch()
	watch, err := client.Watch(watchCtx, &frontend.WatchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watch.Close() }()
	snapshot, err := watch.Recv()
	if err != nil {
		t.Fatal(err)
	}
	prefix := snapshot.GetSession().GetRoutePrefix()

	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "http://space.test"+prefix+"Viewer.ts", nil).WithContext(ctx)
	if err := web_fetch.Fetch(ctx, func(ctx context.Context) (web_fetch.SRPCFetchService_FetchClient, error) {
		return client.Fetch(ctx)
	}, request, response); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK {
		t.Fatalf("Viewer.ts fetch returned %d: %s", response.Code, response.Body.String())
	}
	body := response.Body.String()
	t.Logf("adversarial Viewer.ts output: %s", body)

	// Assert vite.config.ts actually ran and every egress and host-FS probe failed.
	for _, wantSubstr := range []string{
		`\"ran\":true`,
		`\"tcp\":\"BLOCKED:`,
		`\"dns\":\"BLOCKED:`,
		`\"hostFile\":\"BLOCKED:`,
		`\"hostEnv\":\"ABSENT\"`,
		`\"roRootWrite\":\"BLOCKED:`,
	} {
		if !strings.Contains(body, wantSubstr) {
			t.Fatalf("expected %q in adversarial Viewer.ts output: %s", wantSubstr, body)
		}
	}
	if strings.Contains(body, "TOP-SECRET") || strings.Contains(body, "CONNECTED") || strings.Contains(body, "LEAKED:") {
		t.Fatalf("adversarial probe leaked host data or connected: %s", body)
	}
	if hits := tcpHits.Load(); hits != 0 {
		t.Fatalf("host TCP listener received %d connections from sandbox, want 0", hits)
	}
	if hits := udpHits.Load(); hits != 0 {
		t.Fatalf("host UDP listener received %d packets from sandbox, want 0", hits)
	}

	// Detach cleanly and verify sandbox teardown.
	if err := watch.Close(); err != nil && !stderrors.Is(err, srpc.ErrCompleted) {
		t.Fatal(err)
	}
	closeWatch()
	completed, err := forge_execution.WaitExecutionComplete(ctx, tb.Logger, tb.WorldState, executionKey)
	if err != nil {
		t.Fatal(err)
	}
	if !completed.GetResult().GetSuccess() {
		t.Fatalf("adversarial frontend execution did not close cleanly: %v", completed.GetResult())
	}
}

// TestBuildFrontendSandboxSpecBounds verifies that live frontend sandbox specs
// default unset CPU/memory limits cleanly and reject direct Execution requests
// exceeding maxFrontendSandboxMilliCPU or maxFrontendSandboxMemoryBytes.
func TestBuildFrontendSandboxSpecBounds(t *testing.T) {
	// Create a minimal handler and valid peer ID for mode and spec validation.
	tb, sender := setupIntegrationTest(t, NewDefaultRegistry())
	newHandler := func(milliCPU, memoryBytes uint64) *buildPluginHandler {
		return &buildPluginHandler{
			source:     &forge_value.WorldObjectSnapshot{Key: "projects/live-bounds"},
			manifestID: "colors",
			configPath: "bldr.yaml",
			config: &PluginBuildConfig{
				ManifestId:          "colors",
				FrontendId:          uuid.NewV4().String(),
				FrontendPeerId:      sender.String(),
				FrontendRoutePrefix: frontend.ServiceRoutePrefix("test/" + frontend.SRPCFrontendServiceID),
				MilliCpu:            milliCPU,
				MemoryBytes:         memoryBytes,
			},
			sandbox: &SandboxBuildConfig{},
		}
	}

	// Unset limits default to defaultFrontendSandboxMilliCPU and defaultFrontendSandboxMemoryBytes.
	defHandler := newHandler(0, 0)
	if err := validatePluginBuildMode(defHandler.config, tb.Bus); err != nil {
		t.Fatalf("validatePluginBuildMode(0, 0) = %v", err)
	}
	defSpec, err := defHandler.buildFrontendSandboxSpec(false, false, "")
	if err != nil {
		t.Fatalf("buildFrontendSandboxSpec(0, 0) = %v", err)
	}
	if defSpec.GetMilliCpu() != defaultFrontendSandboxMilliCPU || defSpec.GetMemoryBytes() != defaultFrontendSandboxMemoryBytes {
		t.Fatalf("default spec limits = (%d, %d), want (%d, %d)",
			defSpec.GetMilliCpu(), defSpec.GetMemoryBytes(),
			defaultFrontendSandboxMilliCPU, defaultFrontendSandboxMemoryBytes)
	}

	// Valid explicit limits within bounds are preserved.
	okHandler := newHandler(2000, 2<<30)
	if err := validatePluginBuildMode(okHandler.config, tb.Bus); err != nil {
		t.Fatalf("validatePluginBuildMode(2000, 2GiB) = %v", err)
	}
	okSpec, err := okHandler.buildFrontendSandboxSpec(false, false, "")
	if err != nil {
		t.Fatalf("buildFrontendSandboxSpec(2000, 2GiB) = %v", err)
	}
	if okSpec.GetMilliCpu() != 2000 || okSpec.GetMemoryBytes() != 2<<30 {
		t.Fatalf("explicit spec limits = (%d, %d), want (2000, %d)", okSpec.GetMilliCpu(), okSpec.GetMemoryBytes(), uint64(2<<30))
	}

	// Unbounded CPU and memory requests fail closed in both mode validation and spec construction.
	for name, tc := range map[string]struct {
		milliCPU    uint64
		memoryBytes uint64
	}{
		"cpu-max-uint64": {milliCPU: math.MaxUint64, memoryBytes: 1 << 30},
		"cpu-over-limit": {milliCPU: maxFrontendSandboxMilliCPU + 1, memoryBytes: 1 << 30},
		"mem-max-uint64": {milliCPU: 1000, memoryBytes: math.MaxUint64},
		"mem-over-limit": {milliCPU: 1000, memoryBytes: maxFrontendSandboxMemoryBytes + 1},
	} {
		h := newHandler(tc.milliCPU, tc.memoryBytes)
		if err := validatePluginBuildMode(h.config, tb.Bus); err == nil {
			t.Fatalf("%s: validatePluginBuildMode unexpectedly accepted (%d, %d)", name, tc.milliCPU, tc.memoryBytes)
		}
		if _, err := h.buildFrontendSandboxSpec(false, false, ""); err == nil {
			t.Fatalf("%s: buildFrontendSandboxSpec unexpectedly accepted (%d, %d)", name, tc.milliCPU, tc.memoryBytes)
		}
	}
}

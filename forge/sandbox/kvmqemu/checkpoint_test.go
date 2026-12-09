package sandbox_kvmqemu

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/fastjson"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_tar "github.com/s4wave/spacewave/db/unixfs/tar"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	checkpoint "github.com/s4wave/spacewave/forge/sandbox/checkpoint"
)

const testMockRAMSize = 192 * 1024

// TestKvmQemuCheckpointSnapshotAndRestore exercises live QMP stop -> chunked
// RAM stream -> QMP cont -> World SandboxCheckpoint persistence -> full ABI
// restore, ABI mismatch fail-closed rejection, disk-only cold boot, zero
// base-checkpoint mutation, and QMP cont recovery when migration fails.
func TestKvmQemuCheckpointSnapshotAndRestore(t *testing.T) {
	// Start a real Hydra/World testbed and build a read-only base root cursor.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	bucketTemplate, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatalf("build bucket cursor: %v", err)
	}
	defer bucketTemplate.Release()
	baseCursor := mustBuildTarRootCursor(t, map[string]string{
		"base.txt": "immutable-base-root",
	})
	defer baseCursor.Release()

	// Prepare a short baseDir for Unix sockets and a mock QEMU executable.
	baseDir, err := os.MkdirTemp("/tmp", "sw-kvm-cp-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(baseDir) })
	mockQemu := writeCheckpointQMPMockScript(t, t.TempDir(), false)
	probe := func() HostCapabilities {
		return HostCapabilities{
			GOOS:         "linux",
			KVMAvailable: true,
			QemuPath:     mockQemu,
		}
	}

	// Verify Capabilities reflects unconfigured vs configured CheckpointStore.
	unconfigured := NewRuntime(baseDir, nil, probe)
	unconfCaps, err := unconfigured.Capabilities(ctx)
	if err != nil || unconfCaps.GetSupportsSnapshotRestore() {
		t.Fatalf("unconfigured Capabilities SupportsSnapshotRestore=%v err=%v, want false", unconfCaps.GetSupportsSnapshotRestore(), err)
	}
	if _, err := unconfigured.Snapshot(ctx, "missing"); !errors.Is(err, forge_sandbox.ErrRuntimeNotFound) {
		t.Fatalf("Snapshot(missing) err=%v, want ErrRuntimeNotFound", err)
	}
	if _, err := unconfigured.Restore(ctx, &forge_sandbox.RestoreRequest{
		ExpectedAbiVersion: "kvm-qemu-v999",
	}); !errors.Is(err, forge_sandbox.ErrAbiMismatch) {
		t.Fatalf("unconfigured Restore(mismatch) err=%v, want ErrAbiMismatch", err)
	}
	if _, err := unconfigured.Restore(ctx, &forge_sandbox.RestoreRequest{
		ExpectedAbiVersion: abiVersion,
	}); !errors.Is(err, forge_sandbox.ErrUnsupportedOperation) {
		t.Fatalf("unconfigured Restore(matching) err=%v, want ErrUnsupportedOperation", err)
	}

	// Construct a Runtime wired to the real Hydra BlockStore and World engine.
	rt := NewRuntimeWithConfig(Config{
		BaseDir:   baseDir,
		ProbeHost: probe,
		CheckpointStore: &checkpoint.Store{
			WorldEngine:    tb.Engine,
			BlockStore:     bucketTemplate.GetBlockStore(),
			BucketTemplate: bucketTemplate,
			RAMChunkSize:   64 * 1024,
		},
	})
	caps, err := rt.Capabilities(ctx)
	if err != nil || !caps.GetSupportsSnapshotRestore() {
		t.Fatalf("configured Capabilities SupportsSnapshotRestore=%v err=%v, want true", caps.GetSupportsSnapshotRestore(), err)
	}

	// Start a VM, write dirty guest files into its CoW overlay, and wait for QMP.
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor:     forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:        forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:         []string{"/init"},
		MilliCpu:           1000,
		MemoryBytes:        256 << 20,
		StopTimeoutSeconds: 4,
		Backend: &forge_sandbox.SandboxSpec_KvmQemu{
			KvmQemu: &forge_sandbox.KvmQemuBackendConfig{
				QemuPath: mockQemu,
			},
		},
	}
	if _, err := rt.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID:  "vm-snap-src",
		RootCursor: baseCursor,
		Spec:       spec,
	}); err != nil {
		t.Fatalf("Start(src): %v", err)
	}
	t.Cleanup(func() { _, _ = rt.Stop(context.Background(), "vm-snap-src") })
	waitForSocket(t, filepath.Join(baseDir, "vm-snap-src", "qmp.sock"))

	// Write dirty files to the running VM's CoW overlay and take a live Snapshot.
	srcInst := rt.mustLookupInstance(t, "vm-snap-src")
	mustWriteOverlayFile(t, ctx, srcInst.overlay.Cursor(), "state.txt", "snap-v1-state")
	mustWriteOverlayFile(t, ctx, srcInst.overlay.Cursor(), "base.txt", "overridden-in-v1")

	snap, err := rt.Snapshot(ctx, "vm-snap-src")
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if snap.BackendID != forge_sandbox.BackendKvmQemu || snap.AbiVersion != abiVersion {
		t.Fatalf("unexpected SnapshotResult backend/abi: %+v", snap)
	}
	if snap.OverlayRootRef == "" || snap.VmStateRef == "" || snap.CheckpointKey == "" {
		t.Fatalf("expected non-empty OverlayRootRef, VmStateRef, CheckpointKey: %+v", snap)
	}

	// Confirm QMP stop -> migrate -> cont executed in order on the source VM.
	srcSerial, err := rt.CrashLog("vm-snap-src")
	if err != nil {
		t.Fatalf("CrashLog(src): %v", err)
	}
	srcLog := string(srcSerial)
	stopIdx := strings.Index(srcLog, "QMP_STOP")
	migIdx := strings.Index(srcLog, "QMP_MIGRATE_SENT:")
	contIdx := strings.Index(srcLog, "QMP_CONT")
	if stopIdx < 0 || migIdx < stopIdx || contIdx < migIdx {
		t.Fatalf("expected QMP_STOP -> QMP_MIGRATE_SENT -> QMP_CONT in serial log, got:\n%s", srcLog)
	}
	wantRAMHash := extractMarkerValue(t, srcLog, "QMP_MIGRATE_SENT:")

	// Mutate the source VM overlay after snapshot to verify post-freeze isolation.
	mustWriteOverlayFile(t, ctx, srcInst.overlay.Cursor(), "state.txt", "mutated-after-snap")
	mustWriteOverlayFile(t, ctx, srcInst.overlay.Cursor(), "after.txt", "post-snapshot-only")

	// Verify Restore fails closed with ErrAbiMismatch on mismatched ExpectedAbiVersion
	// and on a World checkpoint whose recorded ABI version differs.
	if _, err := rt.Restore(ctx, &forge_sandbox.RestoreRequest{
		CheckpointKey:      snap.CheckpointKey,
		ExpectedAbiVersion: "kvm-qemu-v999",
		Start: &forge_sandbox.StartRequest{
			RuntimeID:  "vm-abi-bad-req",
			RootCursor: baseCursor,
			Spec:       spec,
		},
	}); !errors.Is(err, forge_sandbox.ErrAbiMismatch) {
		t.Fatalf("Restore(bad ExpectedAbiVersion) err=%v, want ErrAbiMismatch", err)
	}
	loadedCP, err := checkpoint.LoadCheckpoint(ctx, tb.Engine, snap.CheckpointKey)
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	mismatchedKey := checkpoint.BuildObjectKey("kvm-mismatch-abi")
	mismatchedCP := &checkpoint.SandboxCheckpoint{
		BackendId:          forge_sandbox.BackendKvmQemu,
		BackendAbiVersion:  "kvm-qemu-v0-old",
		OverlayRootRef:     loadedCP.GetOverlayRootRef().Clone(),
		VmStateManifestRef: loadedCP.GetVmStateManifestRef().Clone(),
		VmStateManifest:    loadedCP.GetVmStateManifest(),
		CreatedAt:          timestamp.New(time.Now().UTC()),
	}
	if err := checkpoint.SaveCheckpoint(ctx, tb.Engine, mismatchedKey, mismatchedCP); err != nil {
		t.Fatalf("SaveCheckpoint(mismatched): %v", err)
	}
	if _, err := rt.Restore(ctx, &forge_sandbox.RestoreRequest{
		CheckpointKey: mismatchedKey,
		Start: &forge_sandbox.StartRequest{
			RuntimeID:  "vm-abi-bad-cp",
			RootCursor: baseCursor,
			Spec:       spec,
		},
	}); !errors.Is(err, forge_sandbox.ErrAbiMismatch) {
		t.Fatalf("Restore(mismatched stored ABI) err=%v, want ErrAbiMismatch", err)
	}

	// Restore with matching ABI and verify -incoming defer, byte-identical RAM
	// stream delivery, QMP cont, and snapshotted overlay contents.
	if _, err := rt.Restore(ctx, &forge_sandbox.RestoreRequest{
		CheckpointKey:      snap.CheckpointKey,
		ExpectedAbiVersion: abiVersion,
		Start: &forge_sandbox.StartRequest{
			RuntimeID:  "vm-restore-full",
			RootCursor: baseCursor,
			Spec:       spec,
		},
	}); err != nil {
		t.Fatalf("Restore(full): %v", err)
	}
	t.Cleanup(func() { _, _ = rt.Stop(context.Background(), "vm-restore-full") })

	fullSerial, err := rt.CrashLog("vm-restore-full")
	if err != nil {
		t.Fatalf("CrashLog(full): %v", err)
	}
	fullLog := string(fullSerial)
	if !strings.Contains(fullLog, "MOCK_QEMU_INCOMING_DEFER") {
		t.Fatalf("expected -incoming defer on full restore, got:\n%s", fullLog)
	}
	gotRAMHash := extractMarkerValue(t, fullLog, "QMP_MIGRATE_INCOMING_RECV:")
	if gotRAMHash != wantRAMHash {
		t.Fatalf("restored RAM SHA-256 = %q, want %q", gotRAMHash, wantRAMHash)
	}
	if !strings.Contains(fullLog, "QMP_CONT") {
		t.Fatalf("expected QMP_CONT after incoming RAM restore, got:\n%s", fullLog)
	}

	// Confirm the restored VM sees snapshotted files and mutate its overlay to
	// prove zero mutation of the immutable base checkpoint.
	fullInst := rt.mustLookupInstance(t, "vm-restore-full")
	if got := mustReadOverlayFile(t, ctx, fullInst.overlay.Cursor(), "state.txt"); got != "snap-v1-state" {
		t.Fatalf("restored state.txt = %q, want %q", got, "snap-v1-state")
	}
	if got := mustReadOverlayFile(t, ctx, fullInst.overlay.Cursor(), "base.txt"); got != "overridden-in-v1" {
		t.Fatalf("restored base.txt = %q, want %q", got, "overridden-in-v1")
	}
	if _, err := readOverlayFile(ctx, fullInst.overlay.Cursor(), "after.txt"); err == nil {
		t.Fatal("restored overlay unexpectedly saw post-snapshot after.txt")
	}
	mustWriteOverlayFile(t, ctx, fullInst.overlay.Cursor(), "state.txt", "mutated-in-restored-branch")
	mustWriteOverlayFile(t, ctx, fullInst.overlay.Cursor(), "branch-only.txt", "branch-data")

	// Restore in DiskOnlyColdBoot mode across the mismatched ABI checkpoint and
	// verify cold boot (no -incoming defer, no RAM stream) and zero base mutation.
	if _, err := rt.Restore(ctx, &forge_sandbox.RestoreRequest{
		CheckpointKey:      mismatchedKey,
		ExpectedAbiVersion: "kvm-qemu-v0-old",
		DiskOnlyColdBoot:   true,
		Start: &forge_sandbox.StartRequest{
			RuntimeID:  "vm-restore-cold",
			RootCursor: baseCursor,
			Spec:       spec,
		},
	}); err != nil {
		t.Fatalf("Restore(DiskOnlyColdBoot): %v", err)
	}
	t.Cleanup(func() { _, _ = rt.Stop(context.Background(), "vm-restore-cold") })
	waitForSocket(t, filepath.Join(baseDir, "vm-restore-cold", "qmp.sock"))

	coldSerial, err := rt.CrashLog("vm-restore-cold")
	if err != nil {
		t.Fatalf("CrashLog(cold): %v", err)
	}
	coldLog := string(coldSerial)
	if strings.Contains(coldLog, "MOCK_QEMU_INCOMING_DEFER") || strings.Contains(coldLog, "QMP_MIGRATE_INCOMING_RECV:") {
		t.Fatalf("DiskOnlyColdBoot must not stream RAM or pass -incoming defer:\n%s", coldLog)
	}
	coldInst := rt.mustLookupInstance(t, "vm-restore-cold")
	if got := mustReadOverlayFile(t, ctx, coldInst.overlay.Cursor(), "state.txt"); got != "snap-v1-state" {
		t.Fatalf("cold-boot state.txt = %q, want %q (base checkpoint mutated)", got, "snap-v1-state")
	}
	if _, err := readOverlayFile(ctx, coldInst.overlay.Cursor(), "branch-only.txt"); err == nil {
		t.Fatal("base checkpoint polluted by sibling restored branch")
	}

	// Verify QMP cont is still sent via defer when QMP migrate fails mid-snapshot.
	failMockQemu := writeCheckpointQMPMockScript(t, t.TempDir(), true)
	failSpec := spec.CloneVT()
	failSpec.GetKvmQemu().QemuPath = failMockQemu
	if _, err := rt.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID:  "vm-snap-fail",
		RootCursor: baseCursor,
		Spec:       failSpec,
	}); err != nil {
		t.Fatalf("Start(fail): %v", err)
	}
	t.Cleanup(func() { _, _ = rt.Stop(context.Background(), "vm-snap-fail") })
	waitForSocket(t, filepath.Join(baseDir, "vm-snap-fail", "qmp.sock"))

	if _, err := rt.Snapshot(ctx, "vm-snap-fail"); err == nil {
		t.Fatal("expected Snapshot to fail when QMP migrate returns an error")
	}
	failSerial, err := rt.CrashLog("vm-snap-fail")
	if err != nil {
		t.Fatalf("CrashLog(fail): %v", err)
	}
	if !strings.Contains(string(failSerial), "QMP_CONT") {
		t.Fatalf("expected QMP_CONT recovery after failed migrate, got:\n%s", string(failSerial))
	}
}

// TestHelperCheckpointQMPMock runs as a mock QEMU subprocess when
// SPACEWAVE_MOCK_QEMU_CP=1, implementing QMP stop, cont, migrate,
// migrate-incoming, and -incoming defer over Unix domain sockets.
func TestHelperCheckpointQMPMock(t *testing.T) {
	// Return immediately during normal go test execution.
	if os.Getenv("SPACEWAVE_MOCK_QEMU_CP") != "1" {
		return
	}

	// Parse QEMU -qmp, -pidfile, -serial, and -incoming flags after "--".
	args := os.Args
	if idx := slices.Index(args, "--"); idx >= 0 {
		args = args[idx+1:]
	}
	var qmpPath, pidPath, serialPath, incoming string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-qmp":
			if i+1 < len(args) {
				i++
				if rest, ok := strings.CutPrefix(args[i], "unix:"); ok {
					qmpPath, _, _ = strings.Cut(rest, ",")
				}
			}
		case "-pidfile":
			if i+1 < len(args) {
				i++
				pidPath = args[i]
			}
		case "-serial":
			if i+1 < len(args) {
				i++
				if rest, ok := strings.CutPrefix(args[i], "file:"); ok {
					serialPath = rest
				}
			}
		case "-incoming":
			if i+1 < len(args) {
				i++
				incoming = args[i]
			}
		}
	}

	// Write pidfile and boot markers to serial.log.
	if pidPath != "" {
		_ = os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	}
	appendSerial := func(line string) {
		if serialPath == "" {
			return
		}
		f, err := os.OpenFile(serialPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			_, _ = f.WriteString(line + "\n")
			_ = f.Close()
		}
	}
	appendSerial("MOCK_QEMU_BOOTED")
	if incoming == "defer" {
		appendSerial("MOCK_QEMU_INCOMING_DEFER")
	}

	// Serve QMP commands on qmp.sock until system_powerdown or quit.
	failMigrate := os.Getenv("SPACEWAVE_MOCK_QEMU_FAIL_MIGRATE") == "1"
	_ = os.Remove(qmpPath)
	ln, err := net.Listen("unix", qmpPath)
	if err != nil {
		os.Exit(2)
	}
	defer ln.Close()
	for {
		conn, err := ln.Accept()
		if err != nil {
			os.Exit(0)
		}
		_, _ = conn.Write([]byte(`{"QMP":{"version":{"qemu":{"major":9,"minor":0,"micro":0}}}}` + "\n"))
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			val, err := fastjson.ParseBytes(sc.Bytes())
			if err != nil {
				continue
			}
			cmd := string(val.GetStringBytes("execute"))
			switch cmd {
			case "stop":
				appendSerial("QMP_STOP")
				_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
			case "cont":
				appendSerial("QMP_CONT")
				_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
			case "migrate":
				if failMigrate {
					appendSerial("QMP_MIGRATE_FAILED")
					_, _ = conn.Write([]byte(`{"error":{"class":"GenericError","desc":"simulated migrate failure"}}` + "\n"))
					continue
				}
				uri := string(val.GetStringBytes("arguments", "uri"))
				sockPath := strings.TrimPrefix(uri, "unix:")
				ramHash, migErr := sendSyntheticRAM(sockPath)
				if migErr != nil {
					_, _ = conn.Write([]byte(`{"error":{"class":"GenericError","desc":"migrate dial failed"}}` + "\n"))
					continue
				}
				appendSerial("QMP_MIGRATE_SENT:" + ramHash)
				_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
			case "migrate-incoming":
				uri := string(val.GetStringBytes("arguments", "uri"))
				sockPath := strings.TrimPrefix(uri, "unix:")
				ramHash, recvErr := recvSyntheticRAM(sockPath)
				if recvErr != nil {
					_, _ = conn.Write([]byte(`{"error":{"class":"GenericError","desc":"migrate-incoming failed"}}` + "\n"))
					continue
				}
				appendSerial("QMP_MIGRATE_INCOMING_RECV:" + ramHash)
				_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
			case "query-status":
				_, _ = conn.Write([]byte(`{"return":{"running":true,"status":"running"}}` + "\n"))
			case "system_powerdown", "quit":
				appendSerial("QMP_POWERDOWN_RECEIVED")
				_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
				_ = conn.Close()
				os.Exit(0)
			default:
				_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
			}
		}
		_ = conn.Close()
	}
}

// sendSyntheticRAM connects to sockPath and streams deterministic RAM bytes,
// returning their hex-encoded SHA-256 digest.
func sendSyntheticRAM(sockPath string) (string, error) {
	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	payload := make([]byte, testMockRAMSize)
	for i := range payload {
		payload[i] = byte((i*31 + 17) & 0xff)
	}
	sum := sha256.Sum256(payload)
	if _, err := conn.Write(payload); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum[:]), nil
}

// recvSyntheticRAM connects to sockPath, reads the entire incoming RAM stream,
// and returns its hex-encoded SHA-256 digest.
func recvSyntheticRAM(sockPath string) (string, error) {
	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	h := sha256.New()
	if _, err := io.Copy(h, conn); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeCheckpointQMPMockScript writes an executable sh wrapper invoking
// TestHelperCheckpointQMPMock in the current Go test binary.
func writeCheckpointQMPMockScript(t *testing.T, dir string, failMigrate bool) string {
	// Resolve the running test binary and emit the launcher script.
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	scriptPath := filepath.Join(dir, "mock-qemu-cp")
	var b strings.Builder
	b.WriteString("#!/bin/sh\nexport SPACEWAVE_MOCK_QEMU_CP=1\n")
	if failMigrate {
		b.WriteString("export SPACEWAVE_MOCK_QEMU_FAIL_MIGRATE=1\n")
	}
	b.WriteString("exec " + strconv.Quote(exe) + " -test.run=^TestHelperCheckpointQMPMock$ -- \"$@\"\n")
	if err := os.WriteFile(scriptPath, []byte(b.String()), 0o755); err != nil {
		t.Fatalf("write mock-qemu-cp: %v", err)
	}
	return scriptPath
}

// mustLookupInstance fetches a tracked runtime instance for white-box overlay assertions.
func (r *Runtime) mustLookupInstance(t *testing.T, runtimeID string) *instance {
	t.Helper()
	r.mtx.Lock()
	inst, ok := r.instances[runtimeID]
	r.mtx.Unlock()
	if !ok {
		t.Fatalf("instance %q not found", runtimeID)
	}
	return inst
}

// mustBuildTarRootCursor constructs an immutable tar-backed UnixFS cursor from files.
func mustBuildTarRootCursor(t *testing.T, files map[string]string) unixfs.FSCursor {
	// Write each file into an in-memory tar archive.
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		hdr := &tar.Header{
			Name:    name,
			Mode:    0o644,
			Size:    int64(len(body)),
			ModTime: time.Unix(1700000000, 0),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}

	// Open the tar archive as an immutable UnixFS cursor.
	raw := buf.Bytes()
	cur, err := unixfs_tar.NewTarFSCursor(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("NewTarFSCursor: %v", err)
	}
	return cur
}

// mustWriteOverlayFile creates or overwrites a top-level file through cursor.
func mustWriteOverlayFile(t *testing.T, ctx context.Context, cursor unixfs.FSCursor, name, content string) {
	// Resolve root ops and replace any existing file at name.
	t.Helper()
	ops, err := resolveRootOps(ctx, cursor)
	if err != nil {
		t.Fatalf("resolveRootOps(%s): %v", name, err)
	}
	_ = ops.Remove(ctx, []string{name}, time.Unix(1700000000, 0))
	ops, err = resolveRootOps(ctx, cursor)
	if err != nil {
		t.Fatalf("resolveRootOps after remove(%s): %v", name, err)
	}
	data := []byte(content)
	if err := ops.MknodWithContent(
		ctx,
		name,
		unixfs.NewFSCursorNodeType_File(),
		int64(len(data)),
		bytes.NewReader(data),
		0o644,
		time.Unix(1700000000, 0),
	); err != nil {
		t.Fatalf("MknodWithContent(%s): %v", name, err)
	}
}

// readOverlayFile reads a top-level file through cursor.
func readOverlayFile(ctx context.Context, cursor unixfs.FSCursor, name string) (string, error) {
	// Look up the child node and stream its bytes out of ReadAt.
	ops, err := resolveRootOps(ctx, cursor)
	if err != nil {
		return "", err
	}
	child, err := ops.Lookup(ctx, name)
	if err != nil {
		return "", err
	}
	defer child.Release()
	childOps, err := resolveRootOps(ctx, child)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	buf := make([]byte, 4096)
	var offset int64
	for {
		n, readErr := childOps.ReadAt(ctx, offset, buf)
		if n > 0 {
			out.Write(buf[:n])
			offset += n
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", readErr
		}
	}
	return out.String(), nil
}

// mustReadOverlayFile fails t if readOverlayFile returns an error.
func mustReadOverlayFile(t *testing.T, ctx context.Context, cursor unixfs.FSCursor, name string) string {
	t.Helper()
	got, err := readOverlayFile(ctx, cursor, name)
	if err != nil {
		t.Fatalf("readOverlayFile(%s): %v", name, err)
	}
	return got
}

// resolveRootOps follows proxy cursors until reaching concrete FSCursorOps.
func resolveRootOps(ctx context.Context, cursor unixfs.FSCursor) (unixfs.FSCursorOps, error) {
	for {
		proxy, err := cursor.GetProxyCursor(ctx)
		if err != nil {
			return nil, err
		}
		if proxy == nil {
			return cursor.GetCursorOps(ctx)
		}
		cursor = proxy
	}
}

// extractMarkerValue returns the first line suffix following prefix in text.
func extractMarkerValue(t *testing.T, text, prefix string) string {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		if val, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			return val
		}
	}
	t.Fatalf("marker %q not found in:\n%s", prefix, text)
	return ""
}

// waitForSocket waits briefly for a subprocess-created Unix socket to appear.
func waitForSocket(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

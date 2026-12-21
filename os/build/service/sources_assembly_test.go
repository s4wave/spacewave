package os_build_service_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_debian "github.com/s4wave/spacewave/os/sources/debian"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// TestSpacewaveOSWorkspaceAssembleForBuildRunEndToEnd proves that a saved
// SYSTEM_SOURCE_MODE_SPACEWAVE_OS workspace selecting an independent Debian
// base_root alongside a SkiffOS board adapter:
//  1. verifies pinned Space snapshot + keyring inputs during PlanBuild and
//     folds ProviderPinsDigest into PlanDigest + ChildSpacePolicy.ReadInputs;
//  2. refuses StartBuild with RUN_PHASE_STALE when a Debian pin drifts;
//  3. executes both the board Forge Job and os/sources/service.AssembleForBuildRun
//     inside the same disposable child Space, Cluster, and official Forge Worker
//     admission with a dedicated .spacewave-toolroot marker guard;
//  4. exposes verified role:base_root for InspectArtifactTree and PromoteArtifact;
//  5. fails closed into RUN_PHASE_FAILED (never SUCCEEDED) when signature
//     verification fails.
func TestSpacewaveOSWorkspaceAssembleForBuildRunEndToEnd(t *testing.T) {
	// macOS normally places test directories under /var, which the tool root guard rejects.
	if runtime.GOOS == "darwin" {
		t.Setenv("TMPDIR", "/tmp")
	}

	// Boot the real Spacewave harness with a combined real-artifact board + Debian sandbox handler.
	var debianStageJobs atomic.Int32
	rt := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
		// Dispatch Debian ForgeSandboxExecutor staging jobs vs os/build board steps.
		if debsDir, ok := inMounts["/tmp/in/debs"]; ok {
			debianStageJobs.Add(1)
			return stageDebianDebsInSandbox(debsDir, outDir)
		}
		return boardArtifactScriptedHandler(boardArtifactSpec{
			kernelRelease: "6.12.7-spacewave",
			moduleRelease: "6.12.7-spacewave",
			moduleArch:    elf.EM_X86_64,
			includeS4FS:   true,
			includeVirtio: true,
			includeExt4:   true,
		})(ctx, req, inMounts, outDir)
	})
	h := newServiceHarness(t, rt, nil, false)
	if err := os_sources.WriteToolRootMarker(h.toolRoot.HostPath); err != nil {
		t.Fatalf("WriteToolRootMarker: %v", err)
	}
	markedDigest, err := os_build.ComputeToolRootDigest(h.toolRoot.HostPath)
	if err != nil {
		t.Fatalf("ComputeToolRootDigest: %v", err)
	}
	h.toolRoot.Digest = markedDigest
	h.client = newGuardedSourcesClient(t, h, nil)

	// Seed pinned Buildroot board source, approved Device, and signed Debian snapshot + keyring.
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("sw-os-board"))
	h.seedDevice("device/sw-os-builder", h.approvedTestDevice("worker/sw-os-builder"))
	goodPub, goodSnapFS := buildTestDebianSnapshotFS(t, true)
	badPub, _ := buildTestDebianSnapshotFS(t, true)
	snapRef := h.seedUnixFSObject("os/sources/debian-snapshot", goodSnapFS)
	snapRefV2 := h.seedUnixFSObject("os/sources/debian-snapshot-v2", goodSnapFS)
	keyRef := h.seedUnixFSObject("os/sources/debian-keyring", withTestMapFSDirs(fstest.MapFS{
		"debian.pub": {Data: goodPub, Mode: 0o644},
	}))
	badKeyRef := h.seedUnixFSObject("os/sources/debian-keyring-wrong", withTestMapFSDirs(fstest.MapFS{
		"debian.pub": {Data: badPub, Mode: 0o644},
	}))

	// 1. Seed a SPACEWAVE_OS workspace selecting Debian base_root + SkiffOS board/kernel.
	ws := buildSpacewaveOSDebianWorkspace(brRef, "os/sources/debian-snapshot", snapRef, "os/sources/debian-keyring", keyRef, 1)
	h.seedWorkspace("os/workspace/sw-os-debian", ws)

	// PlanBuild verifies Debian snapshot + keyring pins and freezes ProviderPinsDigest.
	plan1, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/sw-os-debian",
		Mode:            os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:       "device/sw-os-builder",
		RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
		PromoteTargets:  []string{"os/artifacts/sw-os-debian-root"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(SPACEWAVE_OS Debian) failed: %v", err)
	}
	if plan1.GetSnapshot().GetPhase() != os_build_service.RunPhase_RUN_PHASE_PLANNED {
		t.Fatalf("expected RUN_PHASE_PLANNED, got %s", plan1.GetSnapshot().GetPhase())
	}

	// 2. Mutating ONLY the Debian snapshot pin must invalidate the plan as RUN_PHASE_STALE.
	wsDrifted := buildSpacewaveOSDebianWorkspace(brRef, "os/sources/debian-snapshot-v2", snapRefV2, "os/sources/debian-keyring", keyRef, 1)
	h.seedWorkspace("os/workspace/sw-os-debian", wsDrifted)
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      plan1.GetSnapshot().GetRunId(),
		PlanDigest: plan1.GetSnapshot().GetPlanDigest(),
	}); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("expected RUN_PHASE_STALE when Debian snapshot pin drifted, got %v", err)
	}

	// 3. Re-plan on the drifted snapshot, run to terminal SUCCEEDED, inspect and promote role:base_root.
	plan2, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/sw-os-debian",
		Mode:            os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:       "device/sw-os-builder",
		RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
		PromoteTargets:  []string{"os/artifacts/sw-os-debian-root"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(v2) failed: %v", err)
	}
	if plan2.GetSnapshot().GetPlanDigest() == plan1.GetSnapshot().GetPlanDigest() {
		t.Fatal("expected PlanDigest to change when Debian snapshot pin changed")
	}
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      plan2.GetSnapshot().GetRunId(),
		PlanDigest: plan2.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild(v2) failed: %v", err)
	}
	watchCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancel()
	done := drainWatchToTerminal(t, watchCtx, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: plan2.GetSnapshot().GetRunId(),
	})
	if done.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !done.GetOutputsVerified() {
		t.Fatalf("SPACEWAVE_OS Debian build failed: phase=%s verified=%v reason=%q", done.GetPhase(), done.GetOutputsVerified(), done.GetFailureReason())
	}
	if debianStageJobs.Load() == 0 {
		t.Fatal("expected AssembleForBuildRun to execute a real Debian ForgeSandboxExecutor job in the child Space")
	}

	// Verify role:base_root is inspectable and promotable strictly into authorized promote_targets.
	insp, err := h.client.InspectArtifactTree(h.ctx, &os_build_service.InspectArtifactTreeRequest{
		RunId:        done.GetRunId(),
		ArtifactName: "role:base_root",
	})
	if err != nil {
		t.Fatalf("InspectArtifactTree(role:base_root) failed: %v", err)
	}
	if !insp.GetVerified() || insp.GetManifest().GetEntryCount() == 0 {
		t.Fatalf("expected verified non-empty role:base_root manifest, got verified=%v count=%d", insp.GetVerified(), insp.GetManifest().GetEntryCount())
	}
	prom, err := h.client.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
		RunId:           done.GetRunId(),
		ArtifactName:    "role:base_root",
		TargetObjectKey: "os/artifacts/sw-os-debian-root",
	})
	if err != nil {
		t.Fatalf("PromoteArtifact(role:base_root) failed: %v", err)
	}
	if prom.GetRootRef() == "" || prom.GetManifestDigest() == "" {
		t.Fatalf("expected non-empty promoted RootRef and ManifestDigest, got %+v", prom)
	}

	// 4. Verify signature mismatch fails closed into RUN_PHASE_FAILED (never SUCCEEDED).
	wsBadKey := buildSpacewaveOSDebianWorkspace(brRef, "os/sources/debian-snapshot", snapRef, "os/sources/debian-keyring-wrong", badKeyRef, 2)
	h.seedWorkspace("os/workspace/sw-os-debian-badkey", wsBadKey)
	planBad, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/sw-os-debian-badkey",
		Mode:            os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:       "device/sw-os-builder",
		RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
		PromoteTargets:  []string{"os/artifacts/sw-os-bad"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(bad key) failed: %v", err)
	}
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      planBad.GetSnapshot().GetRunId(),
		PlanDigest: planBad.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild(bad key) failed: %v", err)
	}
	badDone := drainWatchToTerminal(t, watchCtx, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: planBad.GetSnapshot().GetRunId(),
	})
	if badDone.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED || badDone.GetOutputsVerified() {
		t.Fatalf("expected fail-closed RUN_PHASE_FAILED on bad Debian signature, got phase=%s verified=%v", badDone.GetPhase(), badDone.GetOutputsVerified())
	}
	if !strings.Contains(badDone.GetFailureReason(), "system sources assembly failed") {
		t.Fatalf("expected system sources assembly failure detail, got %q", badDone.GetFailureReason())
	}
	if _, err := h.client.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
		RunId:           badDone.GetRunId(),
		ArtifactName:    "role:base_root",
		TargetObjectKey: "os/artifacts/sw-os-bad",
	}); err == nil {
		t.Fatal("expected PromoteArtifact to refuse failed assembly run")
	}
}

// buildSpacewaveOSDebianWorkspace constructs a saved SPACEWAVE_OS workspace
// with SkiffOS owning board/kernel and Debian owning base_root.
func buildSpacewaveOSDebianWorkspace(
	brRef, snapKey, snapRef, keyKey, keyRef string,
	draftRev uint64,
) *os_workspace.SkiffOSWorkspace {
	return &os_workspace.SkiffOSWorkspace{
		Name:                  "Spacewave OS Debian Root",
		Board:                 "intel/x64",
		SourceMode:            os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS,
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         draftRev,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: "BR2_x86_64=y\n"},
		},
		SystemSources: &os_workspace.SystemSourcesConfig{
			BoardAdapterProvider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS,
			BaseRoot: &os_workspace.ProviderSourceSelection{
				Provider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
				SnapshotInput: &os_workspace.PinnedSpaceInput{
					ObjectKey: snapKey,
					Pin:       snapRef,
				},
				KeyringInput: &os_workspace.PinnedSpaceInput{
					ObjectKey: keyKey,
					Pin:       keyRef,
				},
				Suite:             "bookworm",
				Component:         "main",
				RequestedPackages: []string{"dash"},
			},
			Kernel: &os_workspace.ProviderSourceSelection{
				Provider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS,
			},
			TargetArch:      "amd64",
			TargetAbi:       "glibc",
			BootProtocol:    "bios_bzimage",
			RequireS4Fs:     true,
			RequiredDrivers: []string{"virtio_blk", "ext4"},
		},
	}
}

// buildTestDebianSnapshotFS builds a real Ed25519-signed Debian APT snapshot
// UnixFS tree containing Release, Release.sig, Packages, libc6, and dash.
func buildTestDebianSnapshotFS(t *testing.T, validSig bool) (ed25519.PublicKey, fstest.MapFS) {
	// Generate signing key and construct minimal amd64 ELF64 binary + .deb archives.
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	amd64Bin := makeTestELF64(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	libcDeb, err := os_sources_debian.BuildDebArchive(
		"Package: libc6\nVersion: 2.36-9+deb12u8\nArchitecture: amd64\nMaintainer: Debian <dev@debian.org>\nDescription: GNU C Library\n",
		nil,
		map[string][]byte{
			"lib/x86_64-linux-gnu/libc.so.6": amd64Bin,
			"usr/share/doc/libc6/copyright":  []byte("LGPL-2.1+\n"),
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	dashDeb, err := os_sources_debian.BuildDebArchive(
		"Package: dash\nVersion: 0.5.12-2\nArchitecture: amd64\nPre-Depends: libc6 (>= 2.36)\nMaintainer: Debian <dev@debian.org>\nDescription: POSIX shell\n",
		nil,
		map[string][]byte{
			"usr/bin/dash":                 amd64Bin,
			"usr/share/doc/dash/copyright": []byte("BSD-3-Clause\n"),
		},
		map[string]string{"bin/sh": "/usr/bin/dash"},
	)
	if err != nil {
		t.Fatal(err)
	}

	// Build Packages index, Release metadata, and detached Ed25519 signature.
	libcSum := sha256HexBytes(libcDeb)
	dashSum := sha256HexBytes(dashDeb)
	packagesRaw := []byte(
		"Package: libc6\nVersion: 2.36-9+deb12u8\nArchitecture: amd64\n" +
			"Filename: pool/main/g/glibc/libc6_2.36-9+deb12u8_amd64.deb\n" +
			"Size: " + strconv.Itoa(len(libcDeb)) + "\nSHA256: " + libcSum + "\n\n" +
			"Package: dash\nVersion: 0.5.12-2\nArchitecture: amd64\nPre-Depends: libc6 (>= 2.36)\n" +
			"Filename: pool/main/d/dash/dash_0.5.12-2_amd64.deb\n" +
			"Size: " + strconv.Itoa(len(dashDeb)) + "\nSHA256: " + dashSum + "\n",
	)
	pkgSum := sha256HexBytes(packagesRaw)
	releaseRaw := []byte(
		"Suite: bookworm\nCodename: bookworm\nArchitectures: amd64\nComponents: main\nSHA256:\n " +
			pkgSum + " " + strconv.Itoa(len(packagesRaw)) + " main/binary-amd64/Packages\n",
	)
	sig := ed25519.Sign(priv, releaseRaw)
	if !validSig {
		sig[0] ^= 0xff
	}

	// Return the signed Debian snapshot tree with explicit directory entries.
	return pub, withTestMapFSDirs(fstest.MapFS{
		"Release":                    {Data: releaseRaw, Mode: 0o644},
		"Release.sig":                {Data: sig, Mode: 0o644},
		"main/binary-amd64/Packages": {Data: packagesRaw, Mode: 0o644},
		"pool/main/g/glibc/libc6_2.36-9+deb12u8_amd64.deb": {Data: libcDeb, Mode: 0o644},
		"pool/main/d/dash/dash_0.5.12-2_amd64.deb":         {Data: dashDeb, Mode: 0o644},
	})
}

// stageDebianDebsInSandbox unpacks verified .deb archives mounted at debsDir
// into outDir/staged/rootfs.tar identically to os/sources/debian's sandbox script.
func stageDebianDebsInSandbox(debsDir, outDir string) (int, string, error) {
	// Parse install.order and extract every .deb in deterministic package order.
	orderBytes, err := os.ReadFile(filepath.Join(debsDir, "install.order"))
	if err != nil {
		return 1, "", err
	}
	var statusBuf bytes.Buffer
	files := make(map[string][]byte)
	symlinks := make(map[string]string)
	for line := range strings.SplitSeq(strings.TrimSpace(string(orderBytes)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		rawDeb, rerr := os.ReadFile(filepath.Join(debsDir, fields[1]))
		if rerr != nil {
			return 1, "", rerr
		}
		parsed, perr := os_sources_debian.ParseDebArchive(rawDeb)
		if perr != nil {
			return 1, "", perr
		}
		statusBuf.WriteString(strings.TrimSpace(parsed.ControlRaw))
		statusBuf.WriteString("\nStatus: install ok installed\n\n")
		tr := tar.NewReader(bytes.NewReader(parsed.DataTarRaw))
		for {
			hdr, nerr := tr.Next()
			if nerr == io.EOF {
				break
			}
			if nerr != nil {
				return 1, "", nerr
			}
			clean := strings.TrimPrefix(strings.TrimPrefix(hdr.Name, "./"), "/")
			if clean == "" || clean == "." {
				continue
			}
			switch hdr.Typeflag {
			case tar.TypeReg:
				raw, rerr := io.ReadAll(tr)
				if rerr != nil {
					return 1, "", rerr
				}
				files[clean] = raw
			case tar.TypeSymlink:
				symlinks[clean] = hdr.Linkname
			}
		}
	}
	files["var/lib/dpkg/status"] = statusBuf.Bytes()

	// Write the deterministic staged/rootfs.tar archive for os/sources/debian ImportTarFromUnixFS.
	if err := os.MkdirAll(filepath.Join(outDir, "staged"), 0o755); err != nil {
		return 1, "", err
	}
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	fileKeys := make([]string, 0, len(files))
	for k := range files {
		fileKeys = append(fileKeys, k)
	}
	slices.Sort(fileKeys)
	for _, k := range fileKeys {
		data := files[k]
		if err := tw.WriteHeader(&tar.Header{
			Name:     k,
			Mode:     0o755,
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
			ModTime:  time.Unix(1700000000, 0).UTC(),
		}); err != nil {
			return 1, "", err
		}
		if _, err := tw.Write(data); err != nil {
			return 1, "", err
		}
	}
	linkKeys := make([]string, 0, len(symlinks))
	for k := range symlinks {
		linkKeys = append(linkKeys, k)
	}
	slices.Sort(linkKeys)
	for _, k := range linkKeys {
		if err := tw.WriteHeader(&tar.Header{
			Name:     k,
			Mode:     0o777,
			Typeflag: tar.TypeSymlink,
			Linkname: symlinks[k],
			ModTime:  time.Unix(1700000000, 0).UTC(),
		}); err != nil {
			return 1, "", err
		}
	}
	if err := tw.Close(); err != nil {
		return 1, "", err
	}
	if err := os.WriteFile(filepath.Join(outDir, "staged", "rootfs.tar"), tarBuf.Bytes(), 0o644); err != nil {
		return 1, "", err
	}
	return 0, "debian stage ok", nil
}

// makeTestELF64 constructs a minimal valid ELF64 executable with PT_INTERP.
func makeTestELF64(machine elf.Machine, interp string) []byte {
	// Populate the ELF64 header and PT_INTERP program header for arch/ABI detection.
	const ehdr = 64
	const phdr = 56
	ib := append([]byte(interp), 0)
	buf := make([]byte, ehdr+phdr+len(ib))
	copy(buf[0:4], []byte{0x7f, 'E', 'L', 'F'})
	buf[4] = byte(elf.ELFCLASS64)
	buf[5] = byte(elf.ELFDATA2LSB)
	buf[6] = byte(elf.EV_CURRENT)
	binary.LittleEndian.PutUint16(buf[16:18], uint16(elf.ET_EXEC))
	binary.LittleEndian.PutUint16(buf[18:20], uint16(machine))
	binary.LittleEndian.PutUint32(buf[20:24], uint32(elf.EV_CURRENT))

	// Wire program header offsets and copy the dynamic interpreter path.
	binary.LittleEndian.PutUint64(buf[32:40], ehdr)
	binary.LittleEndian.PutUint16(buf[52:54], ehdr)
	binary.LittleEndian.PutUint16(buf[54:56], phdr)
	binary.LittleEndian.PutUint16(buf[56:58], 1)
	ph := buf[ehdr : ehdr+phdr]
	binary.LittleEndian.PutUint32(ph[0:4], uint32(elf.PT_INTERP))
	binary.LittleEndian.PutUint32(ph[4:8], uint32(elf.PF_R))
	binary.LittleEndian.PutUint64(ph[8:16], ehdr+phdr)
	binary.LittleEndian.PutUint64(ph[32:40], uint64(len(ib)))
	binary.LittleEndian.PutUint64(ph[40:48], uint64(len(ib)))
	copy(buf[ehdr+phdr:], ib)
	return buf
}

// sha256HexBytes returns the lowercase hex SHA-256 digest of b.
func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// withTestMapFSDirs adds explicit directory entries for every parent path in mfs.
func withTestMapFSDirs(mfs fstest.MapFS) fstest.MapFS {
	// Ensure unixfs_block.CreateFromFS sees explicit ModeDir entries for every ancestor.
	for name := range mfs {
		for dir := path.Dir(name); dir != "." && dir != "/"; dir = path.Dir(dir) {
			if _, ok := mfs[dir]; !ok {
				mfs[dir] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
			}
		}
	}
	return mfs
}

// boardArtifactSpec controls which real board artifacts are emitted inside
// /tmp/out/images during scripted board assemble steps for F2 testing.
type boardArtifactSpec struct {
	bareOnly      bool
	kernelRelease string
	moduleRelease string
	moduleArch    elf.Machine
	includeS4FS   bool
	includeVirtio bool
	includeExt4   bool
	firmwarePath  string
}

// boardArtifactScriptedHandler wraps defaultWholeScriptedHandler and writes real
// verifiable board kernel/config/module/firmware artifacts into /tmp/out/images.
func boardArtifactScriptedHandler(spec boardArtifactSpec) scriptedHandler {
	return func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
		// Run the base scripted step first.
		code, logs, err := defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
		if err != nil || code != 0 || spec.bareOnly {
			return code, logs, err
		}

		// Augment only the assemble step (/tmp/out/images) with real board artifacts.
		imagesDir := filepath.Join(outDir, "images")
		if _, statErr := os.Stat(imagesDir); statErr != nil {
			return code, logs, nil
		}
		if spec.kernelRelease != "" {
			var cfg strings.Builder
			cfg.WriteString("# Linux/x86_64 " + spec.kernelRelease + " Kernel Configuration\n")
			if spec.includeS4FS {
				cfg.WriteString("CONFIG_S4FS=y\n")
			}
			if spec.includeVirtio {
				cfg.WriteString("CONFIG_VIRTIO_BLK=y\n")
			}
			if spec.includeExt4 {
				cfg.WriteString("CONFIG_EXT4_FS=y\n")
			}
			bootDir := filepath.Join(imagesDir, "boot")
			if mkErr := os.MkdirAll(bootDir, 0o755); mkErr != nil {
				return 1, "", mkErr
			}
			if wErr := os.WriteFile(filepath.Join(bootDir, "config-"+spec.kernelRelease), []byte(cfg.String()), 0o644); wErr != nil {
				return 1, "", wErr
			}
		}
		if spec.moduleRelease != "" {
			modDir := filepath.Join(imagesDir, "lib", "modules", spec.moduleRelease, "kernel", "fs")
			if mkErr := os.MkdirAll(modDir, 0o755); mkErr != nil {
				return 1, "", mkErr
			}
			arch := spec.moduleArch
			if arch == 0 {
				arch = elf.EM_X86_64
			}
			koBytes := makeTestKernelModuleELF64(arch, spec.moduleRelease)
			koName := "dummy.ko"
			if spec.includeS4FS {
				koName = "s4fs.ko"
			}
			if wErr := os.WriteFile(filepath.Join(modDir, koName), koBytes, 0o644); wErr != nil {
				return 1, "", wErr
			}
		}
		if spec.firmwarePath != "" {
			fullFW := filepath.Join(imagesDir, filepath.FromSlash(spec.firmwarePath))
			if mkErr := os.MkdirAll(filepath.Dir(fullFW), 0o755); mkErr != nil {
				return 1, "", mkErr
			}
			if wErr := os.WriteFile(fullFW, []byte("firmware-blob"), 0o644); wErr != nil {
				return 1, "", wErr
			}
		}
		return code, logs, nil
	}
}

// makeTestKernelModuleELF64 builds a minimal valid ELF64 relocatable .ko object
// with a .modinfo section carrying vermagic=<vermagic> for real ELF inspection.
func makeTestKernelModuleELF64(machine elf.Machine, vermagic string) []byte {
	// Layout: ELF64 header (64B) + .shstrtab + .modinfo + 3 section headers (3*64B).
	const ehdrSize = 64
	const shdrSize = 64
	shstrtab := []byte("\x00.shstrtab\x00.modinfo\x00")
	modinfo := []byte("vermagic=" + vermagic + " SMP preempt mod_unload\x00")
	shstrOff := uint64(ehdrSize)
	modOff := shstrOff + uint64(len(shstrtab))
	shOff := modOff + uint64(len(modinfo))
	buf := make([]byte, shOff+3*shdrSize)

	// Populate ELF64 relocatable header pointing to the 3 section headers.
	copy(buf[0:4], []byte{0x7f, 'E', 'L', 'F'})
	buf[4] = byte(elf.ELFCLASS64)
	buf[5] = byte(elf.ELFDATA2LSB)
	buf[6] = byte(elf.EV_CURRENT)
	binary.LittleEndian.PutUint16(buf[16:18], uint16(elf.ET_REL))
	binary.LittleEndian.PutUint16(buf[18:20], uint16(machine))
	binary.LittleEndian.PutUint32(buf[20:24], uint32(elf.EV_CURRENT))

	// Write section header table offset and counts.
	binary.LittleEndian.PutUint64(buf[40:48], shOff)
	binary.LittleEndian.PutUint16(buf[52:54], ehdrSize)
	binary.LittleEndian.PutUint16(buf[58:60], shdrSize)
	binary.LittleEndian.PutUint16(buf[60:62], 3)
	binary.LittleEndian.PutUint16(buf[62:64], 1)

	// Copy section payloads and populate .shstrtab (index 1) and .modinfo (index 2).
	copy(buf[shstrOff:], shstrtab)
	copy(buf[modOff:], modinfo)
	sh1 := buf[shOff+shdrSize : shOff+2*shdrSize]
	binary.LittleEndian.PutUint32(sh1[0:4], 1)
	binary.LittleEndian.PutUint32(sh1[4:8], uint32(elf.SHT_STRTAB))
	binary.LittleEndian.PutUint64(sh1[24:32], shstrOff)
	binary.LittleEndian.PutUint64(sh1[32:40], uint64(len(shstrtab)))
	sh2 := buf[shOff+2*shdrSize : shOff+3*shdrSize]
	binary.LittleEndian.PutUint32(sh2[0:4], 11)
	binary.LittleEndian.PutUint32(sh2[4:8], uint32(elf.SHT_PROGBITS))
	binary.LittleEndian.PutUint64(sh2[24:32], modOff)
	binary.LittleEndian.PutUint64(sh2[32:40], uint64(len(modinfo)))
	return buf
}

// newGuardedSourcesClient registers an OSBuildService on h's parent Space with
// an explicit TrustedToolRootGuard and optional custom board role outputs hook.
func newGuardedSourcesClient(
	t *testing.T,
	h *serviceHarness,
	boardRoleFn func(ctx context.Context, rawSnap *os_build.RunSnapshot, profile *os_sources.TargetProfile) ([]*os_sources.StagedOutput, error),
) os_build_service.SRPCOSBuildServiceClient {
	// Register a dedicated SpaceResource mux with an explicit SourcesToolRootGuard.
	t.Helper()
	guard := os_sources.NewTrustedToolRootGuard(filepath.Dir(h.toolRoot.HostPath))
	unreg := resource_space.RegisterSpaceServiceRegistrar(
		os_build_service.NewSpaceServiceRegistrar(os_build_service.SpaceRegistrarConfig{
			Runtime:                   h.runtime,
			Consent:                   h.consent,
			DefaultBuildEnvDigest:     "env-digest-test-v1",
			ToolRoot:                  h.toolRoot,
			SourcesToolRootGuard:      guard,
			SourcesBoardRoleOutputsFn: boardRoleFn,
			Now:                       func() time.Time { return time.Unix(1700000100, 0).UTC() },
		}),
	)
	t.Cleanup(unreg)
	res := resource_space.NewSpaceResourceWithSessionPeerID(
		h.tb.Logger,
		h.tb.Bus,
		h.parentSpace,
		h.tb.Volume.GetPeerID().String(),
	)
	return os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(res.GetMux()))))
}

// TestBoardAdapterF2RejectsMissingAndMismatchedArtifacts verifies F2:
// buildBoardRoleOutputs inspects actual board Forge Job output trees and never
// fabricates kernel release, arch, drivers, s4fs, firmware, or reconciliation.
func TestBoardAdapterF2RejectsMissingAndMismatchedArtifacts(t *testing.T) {
	// macOS normally places test directories under /var, which the tool root guard rejects.
	if runtime.GOOS == "darwin" {
		t.Setenv("TMPDIR", "/tmp")
	}

	cases := []struct {
		name         string
		spec         boardArtifactSpec
		reqFirmware  []string
		wantContains string
	}{
		{
			name:         "bare_output_missing_kernel_release_and_modules",
			spec:         boardArtifactSpec{bareOnly: true},
			wantContains: "lacks verifiable kernel release",
		},
		{
			name: "missing_s4fs_driver",
			spec: boardArtifactSpec{
				kernelRelease: "6.12.7-spacewave",
				moduleRelease: "6.12.7-spacewave",
				moduleArch:    elf.EM_X86_64,
				includeS4FS:   false,
				includeVirtio: true,
				includeExt4:   true,
			},
			wantContains: "s4fs",
		},
		{
			name: "missing_required_driver",
			spec: boardArtifactSpec{
				kernelRelease: "6.12.7-spacewave",
				moduleRelease: "6.12.7-spacewave",
				moduleArch:    elf.EM_X86_64,
				includeS4FS:   true,
				includeVirtio: false,
				includeExt4:   true,
			},
			wantContains: "virtio_blk",
		},
		{
			name: "kernel_module_release_mismatch",
			spec: boardArtifactSpec{
				kernelRelease: "6.12.7-spacewave",
				moduleRelease: "6.11.0-other",
				moduleArch:    elf.EM_X86_64,
				includeS4FS:   true,
				includeVirtio: true,
				includeExt4:   true,
			},
			wantContains: "release",
		},
		{
			name: "arm64_module_on_amd64_target",
			spec: boardArtifactSpec{
				kernelRelease: "6.12.7-spacewave",
				moduleRelease: "6.12.7-spacewave",
				moduleArch:    elf.EM_AARCH64,
				includeS4FS:   true,
				includeVirtio: true,
				includeExt4:   true,
			},
			wantContains: "architecture mismatch",
		},
		{
			name: "missing_required_firmware",
			spec: boardArtifactSpec{
				kernelRelease: "6.12.7-spacewave",
				moduleRelease: "6.12.7-spacewave",
				moduleArch:    elf.EM_X86_64,
				includeS4FS:   true,
				includeVirtio: true,
				includeExt4:   true,
			},
			reqFirmware:  []string{"iwlwifi.ucode"},
			wantContains: "firmware",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Boot harness with the case's scripted board artifact output and real Debian staging.
			rt := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
				if debsDir, ok := inMounts["/tmp/in/debs"]; ok {
					return stageDebianDebsInSandbox(debsDir, outDir)
				}
				return boardArtifactScriptedHandler(tc.spec)(ctx, req, inMounts, outDir)
			})
			h := newServiceHarness(t, rt, nil, false)
			if err := os_sources.WriteToolRootMarker(h.toolRoot.HostPath); err != nil {
				t.Fatalf("WriteToolRootMarker: %v", err)
			}
			markedDigest, err := os_build.ComputeToolRootDigest(h.toolRoot.HostPath)
			if err != nil {
				t.Fatalf("ComputeToolRootDigest: %v", err)
			}
			h.toolRoot.Digest = markedDigest
			client := newGuardedSourcesClient(t, h, nil)

			// Seed pinned board + Debian workspace with optional required firmware.
			brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("f2-board"))
			h.seedDevice("device/f2-builder", h.approvedTestDevice("worker/f2-builder"))
			pub, snapFS := buildTestDebianSnapshotFS(t, true)
			snapRef := h.seedUnixFSObject("os/sources/debian-snapshot", snapFS)
			keyRef := h.seedUnixFSObject("os/sources/debian-keyring", withTestMapFSDirs(fstest.MapFS{
				"debian.pub": {Data: pub, Mode: 0o644},
			}))
			ws := buildSpacewaveOSDebianWorkspace(brRef, "os/sources/debian-snapshot", snapRef, "os/sources/debian-keyring", keyRef, 1)
			ws.SystemSources.RequiredFirmware = tc.reqFirmware
			h.seedWorkspace("os/workspace/f2-case", ws)

			// Plan, start, and confirm the build fails closed with the expected compatibility error.
			planResp, err := client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
				WorkspaceKey:    "os/workspace/f2-case",
				Mode:            os_build_service.BuildMode_BUILD_MODE_WHOLE,
				DeviceKey:       "device/f2-builder",
				RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
			})
			if err != nil {
				t.Fatalf("PlanBuild failed: %v", err)
			}
			if _, err := client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
				RunId:      planResp.GetSnapshot().GetRunId(),
				PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
			}); err != nil {
				t.Fatalf("StartBuild failed: %v", err)
			}
			wCtx, cancelW := context.WithTimeout(h.ctx, 30*time.Second)
			defer cancelW()
			finalSnap := drainWatchToTerminal(t, wCtx, client, &os_build_service.WatchBuildRunRequest{
				RunId: planResp.GetSnapshot().GetRunId(),
			})
			if finalSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED {
				t.Fatalf("expected RUN_PHASE_FAILED for %s, got phase=%s reason=%q", tc.name, finalSnap.GetPhase(), finalSnap.GetFailureReason())
			}
			if !strings.Contains(strings.ToLower(finalSnap.GetFailureReason()), strings.ToLower(tc.wantContains)) {
				t.Fatalf("expected failure reason containing %q, got %q", tc.wantContains, finalSnap.GetFailureReason())
			}
		})
	}
}

// TestF10SourcesToolRootGuardAndMissingHandoffObjectFailClosed verifies F10:
//  1. ValidateSourcesToolRoot and resolveSourcesToolRoot fail closed when a host
//     sources toolroot lacks an explicit TrustedToolRootGuard.
//  2. resolveVerifiedHandoffRootRef fails closed when a StagedOutput carries a
//     non-empty UnixFSObjectKey whose anchored child Space object is absent.
func TestF10SourcesToolRootGuardAndMissingHandoffObjectFailClosed(t *testing.T) {
	// macOS normally places test directories under /var, which the tool root guard rejects.
	if runtime.GOOS == "darwin" {
		t.Setenv("TMPDIR", "/tmp")
	}

	t.Run("unguarded_host_sources_toolroot_fails_closed", func(t *testing.T) {
		// ValidateSourcesToolRoot must reject a host SandboxRoot with nil guard.
		dir := filepath.Join(t.TempDir(), "guarded-tr")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os_sources.WriteToolRootMarker(dir); err != nil {
			t.Fatal(err)
		}
		hostRoot := &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Host{
				Host: &forge_sandbox.HostRoot{HostPath: dir},
			},
		}
		if _, _, err := os_build_service.ValidateSourcesToolRoot(hostRoot, nil); err == nil {
			t.Fatal("expected ValidateSourcesToolRoot(hostRoot, nil) to fail closed")
		}

		// Explicit guard must accept the marked isolated toolroot and reject unmarked ones.
		guard := os_sources.NewTrustedToolRootGuard(filepath.Dir(dir))
		validRoot, validGuard, err := os_build_service.ValidateSourcesToolRoot(hostRoot, guard)
		if err != nil || validRoot == nil || validGuard != guard {
			t.Fatalf("expected guarded marked toolroot to validate, got root=%v err=%v", validRoot, err)
		}
		unmarkedDir := filepath.Join(t.TempDir(), "unmarked-tr")
		if err := os.MkdirAll(unmarkedDir, 0o755); err != nil {
			t.Fatal(err)
		}
		unmarkedRoot := &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Host{
				Host: &forge_sandbox.HostRoot{HostPath: unmarkedDir},
			},
		}
		if _, _, err := os_build_service.ValidateSourcesToolRoot(unmarkedRoot, os_sources.NewTrustedToolRootGuard(filepath.Dir(unmarkedDir))); err == nil {
			t.Fatal("expected unmarked host toolroot to fail ValidateSourcesToolRoot")
		}
	})

	t.Run("missing_anchored_handoff_object_fails_closed", func(t *testing.T) {
		// Boot harness where boardRoleFn injects a StagedOutput pointing to a missing child World object.
		rt := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
			if debsDir, ok := inMounts["/tmp/in/debs"]; ok {
				return stageDebianDebsInSandbox(debsDir, outDir)
			}
			return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
		})
		h := newServiceHarness(t, rt, nil, false)
		if err := os_sources.WriteToolRootMarker(h.toolRoot.HostPath); err != nil {
			t.Fatalf("WriteToolRootMarker: %v", err)
		}
		markedDigest, err := os_build.ComputeToolRootDigest(h.toolRoot.HostPath)
		if err != nil {
			t.Fatalf("ComputeToolRootDigest: %v", err)
		}
		h.toolRoot.Digest = markedDigest

		missingObjFn := func(_ context.Context, rawSnap *os_build.RunSnapshot, profile *os_sources.TargetProfile) ([]*os_sources.StagedOutput, error) {
			// Return valid-looking board outputs for every board role whose UnixFSObjectKey is absent in childWS.
			imgRef := rawSnap.Tasks["assemble"].OutputRefs["images"]
			now := time.Unix(1700000100, 0).UTC()
			trust := os_sources.TrustEvidence{Provider: os_sources.ProviderSkiffOS, Scheme: "digest-pin", VerifiedAt: now, Verified: true}
			var out []*os_sources.StagedOutput
			for _, role := range profile.RequiredOutputs {
				if profile.OutputOwners[role] != os_sources.ProviderSkiffOS {
					continue
				}
				st := &os_sources.StagedOutput{
					Provider:              os_sources.ProviderSkiffOS,
					Role:                  role,
					CanSupplyBoardAdapter: true,
					PlanDigest:            "plan",
					UnixFSObjectKey:       "os/build/handoff/missing-" + string(role),
					UnixFSRootRef:         imgRef.MarshalString(),
					ManifestDigest:        strings.Repeat("a", 64),
					DetectedArch:          os_sources.ArchAMD64,
					BootProtocol:          os_sources.BootProtocolBIOSBzImage,
					SandboxIsolated:       true,
					Trust:                 trust,
				}
				if role == os_sources.OutputRoleKernel || role == os_sources.OutputRoleModules {
					st.KernelRelease = "6.12.7-spacewave"
					st.DetectedDrivers = []string{"s4fs", "virtio_blk", "ext4"}
				}
				out = append(out, st)
			}
			return out, nil
		}
		client := newGuardedSourcesClient(t, h, missingObjFn)

		// Seed workspace, run build, and confirm missing anchored child object fails closed (no silent B58 fallback).
		brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("f10-board"))
		h.seedDevice("device/f10-builder", h.approvedTestDevice("worker/f10-builder"))
		pub, snapFS := buildTestDebianSnapshotFS(t, true)
		snapRef := h.seedUnixFSObject("os/sources/debian-snapshot", snapFS)
		keyRef := h.seedUnixFSObject("os/sources/debian-keyring", withTestMapFSDirs(fstest.MapFS{
			"debian.pub": {Data: pub, Mode: 0o644},
		}))
		ws := buildSpacewaveOSDebianWorkspace(brRef, "os/sources/debian-snapshot", snapRef, "os/sources/debian-keyring", keyRef, 1)
		h.seedWorkspace("os/workspace/f10-missing-obj", ws)

		planResp, err := client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:    "os/workspace/f10-missing-obj",
			Mode:            os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:       "device/f10-builder",
			RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
		})
		if err != nil {
			t.Fatalf("PlanBuild failed: %v", err)
		}
		if _, err := client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
			RunId:      planResp.GetSnapshot().GetRunId(),
			PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
		}); err != nil {
			t.Fatalf("StartBuild failed: %v", err)
		}
		wCtx, cancelW := context.WithTimeout(h.ctx, 30*time.Second)
		defer cancelW()
		finalSnap := drainWatchToTerminal(t, wCtx, client, &os_build_service.WatchBuildRunRequest{
			RunId: planResp.GetSnapshot().GetRunId(),
		})
		if finalSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED {
			t.Fatalf("expected RUN_PHASE_FAILED on missing anchored handoff object, got phase=%s reason=%q", finalSnap.GetPhase(), finalSnap.GetFailureReason())
		}
		if !strings.Contains(finalSnap.GetFailureReason(), "not found") {
			t.Fatalf("expected missing child handoff object error, got %q", finalSnap.GetFailureReason())
		}
	})
}

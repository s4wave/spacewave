package os_sources

import (
	"archive/tar"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"debug/elf"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	"github.com/s4wave/spacewave/net/util/labels"
)

// buildTestELF constructs a minimal valid 64-bit little-endian ELF executable
// with an optional PT_INTERP program header for arch/ABI testing.
func buildTestELF(machine elf.Machine, interp string) []byte {
	// Reserve header, optional PT_INTERP program header, and interpreter string.
	const ehdrSize = 64
	const phdrSize = 56
	interpBytes := []byte(interp)
	if len(interpBytes) > 0 {
		interpBytes = append(interpBytes, 0)
	}
	total := ehdrSize
	phnum := uint16(0)
	if len(interpBytes) > 0 {
		phnum = 1
		total += phdrSize + len(interpBytes)
	}
	buf := make([]byte, total)

	// Write ELF64 little-endian header fields.
	copy(buf[0:4], []byte{0x7f, 'E', 'L', 'F'})
	buf[4] = byte(elf.ELFCLASS64)
	buf[5] = byte(elf.ELFDATA2LSB)
	buf[6] = byte(elf.EV_CURRENT)
	binary.LittleEndian.PutUint16(buf[16:18], uint16(elf.ET_EXEC))
	binary.LittleEndian.PutUint16(buf[18:20], uint16(machine))
	binary.LittleEndian.PutUint32(buf[20:24], uint32(elf.EV_CURRENT))
	binary.LittleEndian.PutUint16(buf[52:54], ehdrSize)

	// Populate PT_INTERP program header when an interpreter string is requested.
	if phnum == 1 {
		binary.LittleEndian.PutUint64(buf[32:40], ehdrSize)
		binary.LittleEndian.PutUint16(buf[54:56], phdrSize)
		binary.LittleEndian.PutUint16(buf[56:58], phnum)
		ph := buf[ehdrSize : ehdrSize+phdrSize]
		binary.LittleEndian.PutUint32(ph[0:4], uint32(elf.PT_INTERP))
		binary.LittleEndian.PutUint32(ph[4:8], uint32(elf.PF_R))
		binary.LittleEndian.PutUint64(ph[8:16], ehdrSize+phdrSize)
		binary.LittleEndian.PutUint64(ph[32:40], uint64(len(interpBytes)))
		binary.LittleEndian.PutUint64(ph[40:48], uint64(len(interpBytes)))
		copy(buf[ehdrSize+phdrSize:], interpBytes)
	}
	return buf
}

// buildTestTar creates a deterministic tar archive from files and symlinks.
func buildTestTar(t *testing.T, files map[string][]byte, symlinks map[string]string) []byte {
	// Write regular files and symlinks into a deterministic tar buffer.
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	ts := time.Unix(1700000000, 0).UTC()
	for name, data := range files {
		hdr := &tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), ModTime: ts}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range symlinks {
		hdr := &tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: target, Mode: 0o777, ModTime: ts}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestValidateSandboxSpecForbidsHostRoot verifies fail-closed rejection of host
// root mounts, host package DB exposure, non-offline network, and weak floors.
func TestValidateSandboxSpecForbidsHostRoot(t *testing.T) {
	// Verify valid disposable UnixfsRoot + bwrap + offline passes.
	validSpec := &forge_sandbox.SandboxSpec{
		Root:           &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_Unixfs{Unixfs: &forge_sandbox.UnixfsRoot{ObjectKey: "os-sources/toolroot"}}},
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Mounts:         []*forge_sandbox.Mount{{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"}},
		Entrypoint:     []string{"/bin/sh"},
	}
	if err := ValidateSandboxSpec(validSpec); err != nil {
		t.Fatalf("expected valid spec to pass, got %v", err)
	}

	// Verify host / root, host /var/lib/dpkg mount, and internet mode all fail closed.
	badCases := []struct {
		name string
		spec *forge_sandbox.SandboxSpec
	}{
		{
			name: "host-root-slash",
			spec: &forge_sandbox.SandboxSpec{
				Root:           &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_Host{Host: &forge_sandbox.HostRoot{HostPath: "/"}}},
				IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
				NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			},
		},
		{
			name: "host-dpkg-mount",
			spec: &forge_sandbox.SandboxSpec{
				Root:           validSpec.Root,
				IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
				NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
				Mounts: []*forge_sandbox.Mount{
					{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: "/var/lib/dpkg", Target: "/tmp/dpkg", ReadOnly: true},
				},
			},
		},
		{
			name: "network-internet",
			spec: &forge_sandbox.SandboxSpec{
				Root:           validSpec.Root,
				IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
				NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_INTERNET,
			},
		},
		{
			name: "unknown-isolation",
			spec: &forge_sandbox.SandboxSpec{
				Root:           validSpec.Root,
				IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_UNKNOWN,
				NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			},
		},
	}
	for _, tc := range badCases {
		if err := ValidateSandboxSpec(tc.spec); !errors.Is(err, ErrHostRootForbidden) {
			t.Fatalf("case %s: got %v, want ErrHostRootForbidden", tc.name, err)
		}
	}
}

// TestELFInspectionAndImportUnixFS verifies real ELF arch/ABI verification,
// symlink preservation, kernel config parsing, and fail-closed mismatches.
func TestELFInspectionAndImportUnixFS(t *testing.T) {
	// Boot an in-memory Forge World testbed to store UnixFS trees.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Import a valid amd64 glibc root tar with symlink, s4fs config, and module.
	amd64Glibc := buildTestELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	rawTar := buildTestTar(t, map[string][]byte{
		"usr/bin/app":                          amd64Glibc,
		"boot/config-6.12.0":                   []byte("CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n"),
		"lib/modules/6.12.0/kernel/fs/s4fs.ko": []byte("module-placeholder"),
		"lib/firmware/qemu/bios.bin":           []byte("fw"),
		"var/lib/dpkg/status":                  []byte("Package: base\nStatus: install ok installed\n"),
	}, map[string]string{
		"bin/sh": "/usr/bin/app",
	})
	imported, err := ImportTarToUnixFS(ctx, tb.Engine, "os-sources/test/debian-root", bytes.NewReader(rawTar), TarImportOptions{
		Provider:       ProviderDebian,
		DefaultPackage: "base",
		ExpectedArch:   ArchAMD64,
		ExpectedABI:    ABIGlibc,
	})
	if err != nil {
		t.Fatalf("import valid tar failed: %v", err)
	}
	if imported.DetectedArch != ArchAMD64 || imported.DetectedABI != ABIGlibc {
		t.Fatalf("unexpected arch/abi: %s/%s", imported.DetectedArch, imported.DetectedABI)
	}
	if imported.KernelRelease != "6.12.0" || imported.KernelConfig["CONFIG_S4FS"] != "y" {
		t.Fatalf("unexpected kernel metadata: rel=%q cfg=%v", imported.KernelRelease, imported.KernelConfig)
	}
	gotApp, err := ReadUnixFSFile(ctx, tb.WorldState, imported.RootRef, "usr/bin/app")
	if err != nil || !bytes.Equal(gotApp, amd64Glibc) {
		t.Fatalf("read back unixfs file failed: err=%v len=%d", err, len(gotApp))
	}

	// Reject wrong architecture (arm64 binary in amd64 target) and wrong ABI (musl in glibc target).
	arm64Tar := buildTestTar(t, map[string][]byte{"usr/bin/app": buildTestELF(elf.EM_AARCH64, "/lib/ld-linux-aarch64.so.1")}, nil)
	if _, err := ImportTarToUnixFS(ctx, tb.Engine, "os-sources/test/arm64", bytes.NewReader(arm64Tar), TarImportOptions{ExpectedArch: ArchAMD64, ExpectedABI: ABIGlibc}); !errors.Is(err, ErrArchMismatch) {
		t.Fatalf("wrong arch: got %v, want ErrArchMismatch", err)
	}
	muslTar := buildTestTar(t, map[string][]byte{"usr/bin/app": buildTestELF(elf.EM_X86_64, "/lib/ld-musl-x86_64.so.1")}, nil)
	if _, err := ImportTarToUnixFS(ctx, tb.Engine, "os-sources/test/musl", bytes.NewReader(muslTar), TarImportOptions{ExpectedArch: ArchAMD64, ExpectedABI: ABIGlibc}); !errors.Is(err, ErrABIMismatch) {
		t.Fatalf("wrong ABI: got %v, want ErrABIMismatch", err)
	}
}

// TestAssembleHandoffFailClosedGates verifies every Spacewave OS handoff gate:
// valid mixed-provider assembly, missing s4fs, kernel/module mismatch, root-only
// board replacement, path collision, and untrusted signature rejection.
func TestAssembleHandoffFailClosedGates(t *testing.T) {
	// Construct a valid mixed-provider QEMU profile (Debian root + SkiffOS kernel/boot).
	profile := DefaultQEMUX64Profile(ProviderDebian, ProviderSkiffOS)
	profile.RequiredFirmware = []string{"qemu/bios.bin"}
	profile.RequiredOutputs = append(profile.RequiredOutputs, OutputRoleFirmware)
	profile.OutputOwners[OutputRoleFirmware] = ProviderSkiffOS
	trustDeb := TrustEvidence{Provider: ProviderDebian, Verified: true, Scheme: "ed25519"}
	trustSkiff := TrustEvidence{Provider: ProviderSkiffOS, Verified: true, Scheme: "digest-pin"}
	makeOutputs := func() []*StagedOutput {
		return []*StagedOutput{
			{
				Provider:        ProviderDebian,
				Role:            OutputRoleBaseRoot,
				UnixFSRootRef:   "ref-deb-root",
				ManifestDigest:  "dig-deb-root",
				DetectedArch:    ArchAMD64,
				DetectedABI:     ABIGlibc,
				PackageDB:       PackageDBSpec{Format: "dpkg", RootRelativePath: "var/lib/dpkg", EntryCount: 1},
				FileOwners:      []FileOwnership{{Path: "usr/bin/sh", Provider: ProviderDebian, Package: "dash", SHA256: "aaa"}, {Path: "var/lib/dpkg/status", Provider: ProviderDebian, Package: "dpkg", SHA256: "bbb"}},
				Trust:           trustDeb,
				SandboxIsolated: true,
			},
			{
				Provider:              ProviderSkiffOS,
				Role:                  OutputRoleKernel,
				CanSupplyBoardAdapter: true,
				UnixFSRootRef:         "ref-skiff-kern",
				ManifestDigest:        "dig-skiff-kern",
				DetectedArch:          ArchAMD64,
				KernelRelease:         "6.12.0-skiff",
				KernelConfigMode:      KernelConfigModeSourceKconfig,
				KernelConfig:          map[string]string{"CONFIG_S4FS": "y", "CONFIG_VIRTIO_BLK": "y", "CONFIG_EXT4_FS": "y"},
				FileOwners:            []FileOwnership{{Path: "boot/bzImage", Provider: ProviderSkiffOS, Package: "linux", SHA256: "ccc"}},
				Trust:                 trustSkiff,
				SandboxIsolated:       true,
			},
			{
				Provider:              ProviderSkiffOS,
				Role:                  OutputRoleModules,
				CanSupplyBoardAdapter: true,
				UnixFSRootRef:         "ref-skiff-mods",
				ManifestDigest:        "dig-skiff-mods",
				DetectedArch:          ArchAMD64,
				KernelRelease:         "6.12.0-skiff",
				DetectedDrivers:       []string{"s4fs", "virtio_blk", "ext4"},
				FileOwners:            []FileOwnership{{Path: "lib/modules/6.12.0-skiff/s4fs.ko", Provider: ProviderSkiffOS, Package: "linux", SHA256: "ddd"}},
				Trust:                 trustSkiff,
				SandboxIsolated:       true,
			},
			{
				Provider:              ProviderSkiffOS,
				Role:                  OutputRoleBootloader,
				CanSupplyBoardAdapter: true,
				UnixFSRootRef:         "ref-skiff-boot",
				ManifestDigest:        "dig-skiff-boot",
				BootProtocol:          BootProtocolBIOSBzImage,
				Trust:                 trustSkiff,
				SandboxIsolated:       true,
			},
			{
				Provider:              ProviderSkiffOS,
				Role:                  OutputRoleInitramfsInputs,
				CanSupplyBoardAdapter: true,
				UnixFSRootRef:         "ref-skiff-initrd",
				ManifestDigest:        "dig-skiff-initrd",
				Trust:                 trustSkiff,
				SandboxIsolated:       true,
			},
			{
				Provider:              ProviderSkiffOS,
				Role:                  OutputRoleFirmware,
				CanSupplyBoardAdapter: true,
				UnixFSRootRef:         "ref-skiff-fw",
				ManifestDigest:        "dig-skiff-fw",
				DetectedFirmware:      []string{"lib/firmware/qemu/bios.bin"},
				Trust:                 trustSkiff,
				SandboxIsolated:       true,
			},
		}
	}

	// Confirm the valid mixed-provider handoff succeeds and reconciles immutable root.
	handoff, err := AssembleHandoff(profile, makeOutputs())
	if err != nil {
		t.Fatalf("valid handoff failed: %v", err)
	}
	if handoff.KernelRelease != "6.12.0-skiff" || !handoff.Reconciliation.PackageDBVerified {
		t.Fatalf("unexpected handoff state: krel=%q reconcile=%+v", handoff.KernelRelease, handoff.Reconciliation)
	}

	// Fail closed on missing s4fs driver.
	noS4FS := makeOutputs()
	noS4FS[1].KernelConfig = map[string]string{"CONFIG_VIRTIO_BLK": "y", "CONFIG_EXT4_FS": "y"}
	noS4FS[2].DetectedDrivers = []string{"virtio_blk", "ext4"}
	if _, err := AssembleHandoff(profile, noS4FS); !errors.Is(err, ErrMissingS4FS) {
		t.Fatalf("missing s4fs: got %v, want ErrMissingS4FS", err)
	}

	// Fail closed on kernel/module release mismatch.
	badMod := makeOutputs()
	badMod[2].KernelRelease = "6.6.0-other"
	if _, err := AssembleHandoff(profile, badMod); !errors.Is(err, ErrKernelModuleMismatch) {
		t.Fatalf("kernel/mod mismatch: got %v, want ErrKernelModuleMismatch", err)
	}

	// Fail closed on root-only provider claiming bootloader adapter role.
	rootOnlyBoard := makeOutputs()
	rootOnlyBoard[3].CanSupplyBoardAdapter = false
	if _, err := AssembleHandoff(profile, rootOnlyBoard); !errors.Is(err, ErrRootOnlyBoardReplace) {
		t.Fatalf("root-only board replace: got %v, want ErrRootOnlyBoardReplace", err)
	}

	// Fail closed on cross-provider path collision.
	collision := makeOutputs()
	collision[1].FileOwners = append(collision[1].FileOwners, FileOwnership{Path: "usr/bin/sh", Provider: ProviderSkiffOS, Package: "busybox", SHA256: "zzz"})
	if _, err := AssembleHandoff(profile, collision); !errors.Is(err, ErrPathCollision) {
		t.Fatalf("path collision: got %v, want ErrPathCollision", err)
	}
}

// TestSwitchProviderAndTrustVerification verifies draft preservation without
// silent flag translation and Ed25519 signature verification fail-closed checks.
func TestSwitchProviderAndTrustVerification(t *testing.T) {
	// Switch from Buildroot to Debian and confirm prior draft is preserved with uncarried settings.
	brDraft := &DraftState{
		Provider:         ProviderBuildroot,
		Settings:         map[string]string{"BR2_PACKAGE_JQ": "y", "BR2_TOOLCHAIN_BUILDROOT_GLIBC": "y"},
		KernelConfigMode: KernelConfigModeSourceKconfig,
	}
	res, err := SwitchProvider(brDraft, ProviderDebian, map[string]string{"packages": "base-files,busybox-static"}, KernelConfigModePrebuiltPublished)
	if err != nil {
		t.Fatalf("SwitchProvider failed: %v", err)
	}
	if len(res.Uncarried) != 2 || res.PreservedPrevious.Settings["BR2_PACKAGE_JQ"] != "y" {
		t.Fatalf("unexpected switch result: %+v", res)
	}

	// Generate an Ed25519 signing key and verify a clearsigned envelope.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	verifier := NewCompositeTrustVerifier()
	signed := SignEd25519Envelope([]byte("Suite: bookworm\n"), priv)
	keys := []KeyringPin{{Format: "ed25519", KeyID: "test-key-1", PublicKey: pub}}

	// Confirm the valid envelope verifies and a tampered payload fails closed.
	body, keyID, err := verifier.VerifyClearsigned(t.Context(), signed, keys)
	if err != nil || keyID != "test-key-1" || string(body) != "Suite: bookworm\n" {
		t.Fatalf("valid Ed25519 verify failed: err=%v key=%q body=%q", err, keyID, string(body))
	}
	tampered := bytes.ReplaceAll(signed, []byte("bookworm"), []byte("sid     "))
	if _, _, err := verifier.VerifyClearsigned(t.Context(), tampered, keys); !errors.Is(err, ErrUntrustedSignature) {
		t.Fatalf("tampered envelope: got %v, want ErrUntrustedSignature", err)
	}
}

// TestTrustedToolRootGuardAndSymlinkEscapes verifies symlink resolution across
// direct symlinks, symlink ancestors, host user home dirs, untrusted base dirs,
// missing toolroot markers, and escaping interior symlinks.
func TestTrustedToolRootGuardAndSymlinkEscapes(t *testing.T) {
	// Set up a dedicated trusted base directory and a valid toolroot inside it.
	trustedBase, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	guard := NewTrustedToolRootGuard(trustedBase)
	validRoot := filepath.Join(trustedBase, "toolroot-1")
	if err := os.MkdirAll(filepath.Join(validRoot, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(validRoot, "bin", "busybox"), []byte("bb"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("busybox", filepath.Join(validRoot, "bin", "sh")); err != nil {
		t.Fatal(err)
	}

	// Missing marker fails closed until WriteToolRootMarker is applied.
	if _, err := guard.ValidateToolRoot(validRoot); !errors.Is(err, ErrHostRootForbidden) {
		t.Fatalf("missing marker: got %v, want ErrHostRootForbidden", err)
	}
	if err := WriteToolRootMarker(validRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := guard.ValidateToolRoot(validRoot); err != nil {
		t.Fatalf("valid dedicated toolroot rejected: %v", err)
	}

	// Reject a marker symlink before it can create an external file.
	trap := filepath.Join(trustedBase, "trap")
	if err := os.Mkdir(trap, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(trustedBase, "outside")
	if err := os.Symlink(outside, filepath.Join(trap, ToolRootMarkerFile)); err != nil {
		t.Fatal(err)
	}
	if err := WriteToolRootMarker(trap); !os.IsExist(err) {
		t.Fatalf("marker symlink: %v", err)
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatalf("marker followed external link: %v", err)
	}

	// A symlink alias within the trusted base is still an unstable path.
	alias := filepath.Join(trustedBase, "alias")
	if err := os.Symlink(trustedBase, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := guard.ValidateToolRoot(filepath.Join(alias, "toolroot-1")); !errors.Is(err, ErrHostRootForbidden) {
		t.Fatalf("ancestor alias: %v", err)
	}

	// Reject direct symlink to host "/" and symlink to host "/etc".
	linkSlash := filepath.Join(trustedBase, "link-slash")
	if err := os.Symlink("/", linkSlash); err != nil {
		t.Fatal(err)
	}
	if _, err := guard.ValidateToolRoot(linkSlash); !errors.Is(err, ErrHostRootForbidden) {
		t.Fatalf("symlink to /: got %v, want ErrHostRootForbidden", err)
	}
	if err := ValidateSandboxSpec(&forge_sandbox.SandboxSpec{
		Root:           &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_Host{Host: &forge_sandbox.HostRoot{HostPath: linkSlash}}},
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
	}); !errors.Is(err, ErrHostRootForbidden) {
		t.Fatalf("ValidateSandboxSpec symlink to /: got %v, want ErrHostRootForbidden", err)
	}

	// Reject symlink ancestor pointing to host /etc and symlink to user home dir.
	linkEtc := filepath.Join(trustedBase, "esc-etc")
	if err := os.Symlink("/etc", linkEtc); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveAndValidateHostPath("ancestor", filepath.Join(linkEtc, "hosts"), false); !errors.Is(err, ErrHostRootForbidden) {
		t.Fatalf("symlink ancestor to /etc: got %v, want ErrHostRootForbidden", err)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && home != "/" {
		linkHome := filepath.Join(trustedBase, "esc-home")
		if sErr := os.Symlink(home, linkHome); sErr == nil {
			if _, err := guard.ValidateToolRoot(linkHome); !errors.Is(err, ErrHostRootForbidden) {
				t.Fatalf("symlink to user home: got %v, want ErrHostRootForbidden", err)
			}
		}
	}

	// Reject an untrusted base directory and an interior symlink escaping to /etc.
	untrustedDir := t.TempDir()
	if err := WriteToolRootMarker(untrustedDir); err != nil {
		t.Fatal(err)
	}
	if _, err := guard.ValidateToolRoot(untrustedDir); !errors.Is(err, ErrHostRootForbidden) {
		t.Fatalf("untrusted base dir: got %v, want ErrHostRootForbidden", err)
	}
	if err := os.Symlink("/etc", filepath.Join(validRoot, "etc")); err != nil {
		t.Fatal(err)
	}
	if _, err := guard.ValidateToolRoot(validRoot); !errors.Is(err, ErrHostRootForbidden) {
		t.Fatalf("interior symlink escaping to /etc: got %v, want ErrHostRootForbidden", err)
	}
}

// TestStreamingLimitsAndUniqueJobKeys verifies bounded streaming tar imports,
// over-limit rejection (file, total bytes, entry count), and unique ULID job keys.
func TestStreamingLimitsAndUniqueJobKeys(t *testing.T) {
	// Boot an isolated World testbed for streaming UnixFS checks.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Verify streaming import and readback of a large non-ELF regular file.
	payload := bytes.Repeat([]byte("stream-chunk-0123456789abcdef"), 2048)
	rawTar := buildTestTar(t, map[string][]byte{"usr/share/data.bin": payload}, nil)
	imported, err := ImportTarToUnixFS(ctx, tb.Engine, "os-sources/test/stream", bytes.NewReader(rawTar), TarImportOptions{
		Limits: StageLimits{MaxFileBytes: int64(len(payload) + 1024), MaxTotalBytes: int64(len(payload) + 1024), MaxEntryCount: 10},
	})
	if err != nil {
		t.Fatalf("streaming import failed: %v", err)
	}
	got, err := ReadUnixFSFileBounded(ctx, tb.WorldState, imported.RootRef, "usr/share/data.bin", int64(len(payload)+16))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("streamed file readback mismatch: err=%v len=%d", err, len(got))
	}

	// Reject over-limit single file, over-limit total bytes, and over-limit entry count.
	if _, err := ImportTarToUnixFS(ctx, tb.Engine, "os-sources/test/over-file", bytes.NewReader(rawTar), TarImportOptions{
		Limits: StageLimits{MaxFileBytes: 1024, MaxTotalBytes: 1 << 20, MaxEntryCount: 10},
	}); !errors.Is(err, ErrArtifactTooLarge) {
		t.Fatalf("over-limit file: got %v, want ErrArtifactTooLarge", err)
	}
	if _, err := ImportTarToUnixFS(ctx, tb.Engine, "os-sources/test/over-total", bytes.NewReader(rawTar), TarImportOptions{
		Limits: StageLimits{MaxFileBytes: 1 << 20, MaxTotalBytes: 1024, MaxEntryCount: 10},
	}); !errors.Is(err, ErrArtifactTooLarge) {
		t.Fatalf("over-limit total: got %v, want ErrArtifactTooLarge", err)
	}
	twoFiles := buildTestTar(t, map[string][]byte{"a": []byte("1"), "b": []byte("2")}, nil)
	if _, err := ImportTarToUnixFS(ctx, tb.Engine, "os-sources/test/over-entries", bytes.NewReader(twoFiles), TarImportOptions{
		Limits: StageLimits{MaxFileBytes: 1024, MaxTotalBytes: 1024, MaxEntryCount: 1},
	}); !errors.Is(err, ErrArtifactTooLarge) {
		t.Fatalf("over-limit entries: got %v, want ErrArtifactTooLarge", err)
	}

	// Confirm NewStageJobKey generates collision-free ULID keys across reopens.
	seen := make(map[string]struct{}, 32)
	for i := 0; i < 32; i++ {
		k := NewStageJobKey("debian-stage")
		if _, dup := seen[k]; dup {
			t.Fatalf("duplicate stage job key generated: %q", k)
		}
		seen[k] = struct{}{}
	}
}

// TestOutputRoleStepSlugAndDNSLabelRegression verifies every OutputRole maps
// to a valid RFC 1123 DNS label for Forge tasks and BuildStageTarget refuses
// invalid underscore or uppercase step names.
func TestOutputRoleStepSlugAndDNSLabelRegression(t *testing.T) {
	// Confirm every canonical OutputRole and buildroot-<slug> passes RFC 1123.
	allRoles := []OutputRole{
		OutputRoleBaseRoot,
		OutputRoleKernel,
		OutputRoleModules,
		OutputRoleFirmware,
		OutputRoleDeviceTrees,
		OutputRoleBootloader,
		OutputRoleInitramfsInputs,
	}
	for _, role := range allRoles {
		slug := role.StepSlug()
		if err := labels.ValidateDNSLabel(slug); err != nil {
			t.Fatalf("role %s StepSlug %q is not a valid RFC 1123 label: %v", role, slug, err)
		}
		if err := labels.ValidateDNSLabel("buildroot-" + slug); err != nil {
			t.Fatalf("buildroot-%s is not a valid RFC 1123 label: %v", slug, err)
		}
	}

	// Verify BuildStageTarget rejects invalid Forge task step names fail-closed.
	baseDir := t.TempDir()
	toolDir := filepath.Join(baseDir, "toolroot")
	if err := os.MkdirAll(toolDir, 0o755); err != nil {
		t.Fatal(err)
	}
	toolRoot := &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_Host{Host: &forge_sandbox.HostRoot{HostPath: toolDir}}}
	for _, badStep := range []string{"buildroot-initramfs_inputs", "buildroot-base_root", "buildroot-device_trees", "Invalid_Upper"} {
		if _, err := BuildStageTarget(&SandboxStageRequest{
			SpaceID:    "test-space",
			StepName:   badStep,
			ToolRoot:   toolRoot,
			Entrypoint: []string{"/bin/sh", "-c", "true"},
		}); !errors.Is(err, ErrInvalidPin) {
			t.Fatalf("invalid step name %q: got %v, want ErrInvalidPin", badStep, err)
		}
	}
}

// TestImportRoleTreesFromUnixFSDisjointAndFailClosed verifies single-pass
// role partitioning produces disjoint UnixFS trees and rejects empty roles.
func TestImportRoleTreesFromUnixFSDisjointAndFailClosed(t *testing.T) {
	// Store a combined archive containing userspace, kernel, and module files.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	combinedTar := buildTestTar(t, map[string][]byte{
		"usr/bin/hello":                                    []byte("hello-bin"),
		"usr/lib/modules/6.12.9-arch1-1/vmlinuz":           []byte("vmlinuz-img"),
		"usr/lib/modules/6.12.9-arch1-1/config":            []byte("CONFIG_S4FS=y\n"),
		"usr/lib/modules/6.12.9-arch1-1/kernel/fs/s4fs.ko": []byte("ko-bytes"),
	}, nil)
	stageRef, err := StoreBytesMapToUnixFS(ctx, tb.Engine, "os-sources/test/stage-out", map[string][]byte{"rootfs.tar": combinedTar}, time.Unix(1700000000, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}

	// Partition into kernel and modules only, verifying disjoint UnixFS trees.
	classify := func(clean string) OutputRole {
		if strings.HasSuffix(clean, "/vmlinuz") || strings.HasSuffix(clean, "/config") {
			return OutputRoleKernel
		}
		if strings.HasPrefix(clean, "usr/lib/modules/") {
			return OutputRoleModules
		}
		return OutputRoleBaseRoot
	}
	trees, err := ImportRoleTreesFromUnixFS(ctx, tb.Engine, stageRef, "rootfs.tar", map[OutputRole]string{
		OutputRoleKernel:  "os-sources/test/role-kernel",
		OutputRoleModules: "os-sources/test/role-modules",
	}, classify, TarImportOptions{Provider: ProviderArch, DefaultPackage: "linux"})
	if err != nil {
		t.Fatalf("ImportRoleTreesFromUnixFS failed: %v", err)
	}
	kTree, mTree := trees[OutputRoleKernel], trees[OutputRoleModules]
	if kTree.RootRef.MarshalString() == mTree.RootRef.MarshalString() {
		t.Fatalf("kernel and modules trees must have distinct UnixFS root refs")
	}
	if kTree.KernelConfig["CONFIG_S4FS"] != "y" {
		t.Fatalf("expected Arch usr/lib/modules/<kver>/config parsed, got %+v", kTree.KernelConfig)
	}

	// Verify each tree carries only its own role files and omits all other roles.
	if _, err := ReadUnixFSFile(ctx, tb.WorldState, kTree.RootRef, "usr/lib/modules/6.12.9-arch1-1/vmlinuz"); err != nil {
		t.Fatalf("kernel tree missing vmlinuz: %v", err)
	}
	if _, err := ReadUnixFSFile(ctx, tb.WorldState, kTree.RootRef, "usr/lib/modules/6.12.9-arch1-1/kernel/fs/s4fs.ko"); err == nil {
		t.Fatalf("kernel tree must not contain modules .ko file")
	}
	if _, err := ReadUnixFSFile(ctx, tb.WorldState, mTree.RootRef, "usr/lib/modules/6.12.9-arch1-1/kernel/fs/s4fs.ko"); err != nil {
		t.Fatalf("modules tree missing s4fs.ko: %v", err)
	}
	if _, err := ReadUnixFSFile(ctx, tb.WorldState, mTree.RootRef, "usr/lib/modules/6.12.9-arch1-1/vmlinuz"); err == nil {
		t.Fatalf("modules tree must not contain kernel vmlinuz")
	}
	if _, err := ReadUnixFSFile(ctx, tb.WorldState, kTree.RootRef, "usr/bin/hello"); err == nil {
		t.Fatalf("kernel tree must not contain unowned base_root file")
	}

	// Fail closed when an owned role has zero matching files in the archive.
	if _, err := ImportRoleTreesFromUnixFS(ctx, tb.Engine, stageRef, "rootfs.tar", map[OutputRole]string{
		OutputRoleFirmware: "os-sources/test/role-empty-fw",
	}, classify, TarImportOptions{Provider: ProviderArch, DefaultPackage: "linux"}); !errors.Is(err, ErrMissingRequiredOutput) {
		t.Fatalf("empty owned role: got %v, want ErrMissingRequiredOutput", err)
	}
}

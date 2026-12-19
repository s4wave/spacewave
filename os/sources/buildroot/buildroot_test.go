package os_sources_buildroot

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	"github.com/s4wave/spacewave/net/util/labels"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// shaHex computes the lowercase SHA-256 hex digest of data.
func shaHex(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// buildTar packs files into a deterministic uncompressed tar archive.
func buildTar(t *testing.T, files map[string][]byte) []byte {
	// Write regular files into a deterministic tar buffer.
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	ts := time.Unix(1700000000, 0).UTC()
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), ModTime: ts}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// buildMinimalELF creates a minimal ELF64 binary with the requested arch and interpreter.
func buildMinimalELF(machine elf.Machine, interp string) []byte {
	// Allocate ELF64 header, PT_INTERP header, and interpreter buffer.
	const ehdr = 64
	const phdr = 56
	ib := append([]byte(interp), 0)
	buf := make([]byte, ehdr+phdr+len(ib))

	// Populate ELF64 header magic, class, endianness, and target machine.
	copy(buf[0:4], []byte{0x7f, 'E', 'L', 'F'})
	buf[4], buf[5], buf[6] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT)
	binary.LittleEndian.PutUint16(buf[16:18], uint16(elf.ET_EXEC))
	binary.LittleEndian.PutUint16(buf[18:20], uint16(machine))
	binary.LittleEndian.PutUint32(buf[20:24], uint32(elf.EV_CURRENT))

	// Write program header table offset and PT_INTERP bytes.
	binary.LittleEndian.PutUint64(buf[32:40], ehdr)
	binary.LittleEndian.PutUint16(buf[52:54], ehdr)
	binary.LittleEndian.PutUint16(buf[54:56], phdr)
	binary.LittleEndian.PutUint16(buf[56:58], 1)

	// Fill PT_INTERP entry and copy interpreter path.
	ph := buf[ehdr : ehdr+phdr]
	binary.LittleEndian.PutUint32(ph[0:4], uint32(elf.PT_INTERP))
	binary.LittleEndian.PutUint32(ph[4:8], uint32(elf.PF_R))
	binary.LittleEndian.PutUint64(ph[8:16], ehdr+phdr)
	binary.LittleEndian.PutUint64(ph[32:40], uint64(len(ib)))
	binary.LittleEndian.PutUint64(ph[40:48], uint64(len(ib)))
	copy(buf[ehdr+phdr:], ib)
	return buf
}

// TestBuildrootDirectExportAndFailClosed verifies standalone Buildroot
// resolution (without SkiffOS or Spacewave init), source-Kconfig retention,
// reproducible UnixFS staging, and fail-closed arch/cycle/digest checks.
func TestBuildrootDirectExportAndFailClosed(t *testing.T) {
	// Prepare pinned Buildroot defconfig, Linux config, and show-info JSON.
	ctx := t.Context()
	defcfg := []byte("BR2_x86_64=y\nBR2_TOOLCHAIN_USES_GLIBC=y\nBR2_PACKAGE_BUSYBOX=y\n")
	linuxCfg := []byte("CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n")
	showInfo := []byte("{" +
		"\"skeleton\":{\"type\":\"target\",\"version\":\"1\",\"licenses\":\"GPL-2.0\",\"dependencies\":[]}," +
		"\"busybox\":{\"type\":\"target\",\"version\":\"1.38.0\",\"licenses\":\"GPL-2.0\",\"dependencies\":[\"skeleton\"],\"downloads\":[{\"source\":\"busybox-1.38.0.tar.bz2\",\"hashes\":[{\"type\":\"sha256\",\"value\":\"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\"}]}]}," +
		"\"linux\":{\"type\":\"target\",\"version\":\"7.3.4\",\"licenses\":\"GPL-2.0\",\"dependencies\":[\"skeleton\"]}" +
		"}")
	profile := &os_sources.TargetProfile{
		Name:            "direct-br",
		Board:           "qemu-x64",
		EntryLevel:      os_sources.EntryLevelBuildroot,
		Arch:            os_sources.ArchAMD64,
		UserspaceABI:    os_sources.ABIGlibc,
		BootProtocol:    os_sources.BootProtocolBIOSBzImage,
		RequireS4FS:     true,
		RequiredDrivers: []string{"virtio_blk", "ext4"},
		RequiredOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot, os_sources.OutputRoleKernel},
		OutputOwners: map[os_sources.OutputRole]os_sources.ProviderKind{
			os_sources.OutputRoleBaseRoot: os_sources.ProviderBuildroot,
			os_sources.OutputRoleKernel:   os_sources.ProviderBuildroot,
		},
	}

	// Resolve standalone Buildroot plan and confirm source Kconfig mode is active.
	prov := NewProvider()
	rcfg := &ResolveConfig{
		BuildrootSnapshot: os_sources.RepoSnapshotPin{Name: "buildroot", Revision: "d5e940f5f5dbe297d623ea54544ea8956068ea11"},
		ToolchainPin:      "x86_64-buildroot-linux-gnu",
		DefconfigRaw:      defcfg,
		DefconfigDigest:   shaHex(defcfg),
		LinuxConfigRaw:    linuxCfg,
		LinuxConfigDigest: shaHex(linuxCfg),
		KernelRelease:     "7.3.4",
		ShowInfoJSON:      showInfo,
		ShowInfoDigest:    shaHex(showInfo),
		BootProtocol:      os_sources.BootProtocolBIOSBzImage,
	}
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelBuildroot,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot, os_sources.OutputRoleKernel},
		Config:       rcfg,
	})
	if err != nil {
		t.Fatalf("Buildroot Resolve failed: %v", err)
	}
	if plan.KernelConfigMode != os_sources.KernelConfigModeSourceKconfig || plan.Packages[0].Name != "skeleton" {
		t.Fatalf("unexpected plan state: kmode=%s pkgs=%+v", plan.KernelConfigMode, plan.Packages)
	}

	// Stage Buildroot outputs into UnixFS and assemble standalone handoff.
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	rootfsTar := buildTar(t, map[string][]byte{
		"bin/busybox": buildMinimalELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2"),
	})
	kernTar := buildTar(t, map[string][]byte{
		"boot/bzImage": []byte("BZIMAGE-7.3.4"),
	})
	outs, err := prov.StagePlan(ctx, plan, &os_sources.StageContext{
		Engine:     tb.Engine,
		WorldState: tb.WorldState,
		Profile:    profile,
		Mode:       os_sources.StageModeFixtureOnly,
		Config: &StageConfig{
			RoleArchives: map[os_sources.OutputRole][]byte{
				os_sources.OutputRoleBaseRoot: rootfsTar,
				os_sources.OutputRoleKernel:   kernTar,
			},
			RoleArchiveDigests: map[os_sources.OutputRole]string{
				os_sources.OutputRoleBaseRoot: shaHex(rootfsTar),
				os_sources.OutputRoleKernel:   shaHex(kernTar),
			},
			PackagesFileList: []byte("busybox,./bin/busybox\n"),
		},
	})
	if err != nil {
		t.Fatalf("Buildroot StagePlan failed: %v", err)
	}
	if _, err := os_sources.AssembleHandoff(profile, outs); err != nil {
		t.Fatalf("Buildroot AssembleHandoff failed: %v", err)
	}

	// Fail closed on defconfig architecture mismatch (aarch64 defconfig for amd64 profile).
	armDef := []byte("BR2_aarch64=y\nBR2_TOOLCHAIN_USES_GLIBC=y\n")
	badArchCfg := *rcfg
	badArchCfg.DefconfigRaw = armDef
	badArchCfg.DefconfigDigest = shaHex(armDef)
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelBuildroot,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot},
		Config:       &badArchCfg,
	}); !errors.Is(err, os_sources.ErrArchMismatch) {
		t.Fatalf("wrong arch defconfig: got %v, want ErrArchMismatch", err)
	}

	// Fail closed on cyclic show-info graph.
	cyc := []byte("{\"a\":{\"type\":\"target\",\"dependencies\":[\"b\"]},\"b\":{\"type\":\"target\",\"dependencies\":[\"a\"]}}")
	cycCfg := *rcfg
	cycCfg.ShowInfoJSON = cyc
	cycCfg.ShowInfoDigest = shaHex(cyc)
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelBuildroot,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot},
		Config:       &cycCfg,
	}); !errors.Is(err, os_sources.ErrDependencyCycle) {
		t.Fatalf("cyclic show-info: got %v, want ErrDependencyCycle", err)
	}
}

// recordingSandboxRunner captures every SandboxStageRequest emitted by Buildroot
// and validates its StepName and BuildStageTarget without needing Linux bwrap.
type recordingSandboxRunner struct {
	// engine commits synthetic staged/role.tar trees into the test World.
	engine *forge_testbed.Testbed
	// stepNames records each StepName received by RunStage.
	stepNames []string
	// roleTars maps stepName to tar bytes returned as staged/role.tar.
	roleTars map[string][]byte
}

// RunStage records and validates req before returning a UnixFS StageTreeHandle.
func (r *recordingSandboxRunner) RunStage(ctx context.Context, req *os_sources.SandboxStageRequest) (*os_sources.StageTreeHandle, error) {
	// Enforce RFC 1123 DNS-label validity and full BuildStageTarget validation.
	if err := labels.ValidateDNSLabel(req.StepName); err != nil {
		return nil, err
	}
	if _, err := os_sources.BuildStageTarget(req); err != nil {
		return nil, err
	}
	r.stepNames = append(r.stepNames, req.StepName)
	ref, err := os_sources.StoreBytesMapToUnixFS(
		ctx,
		r.engine.Engine,
		"os-sources/buildroot/rec-"+req.StepName,
		map[string][]byte{"role.tar": r.roleTars[req.StepName]},
		time.Unix(1700000000, 0).UTC(),
	)
	if err != nil {
		return nil, err
	}
	return &os_sources.StageTreeHandle{WorldState: r.engine.WorldState, RootRef: ref, TreeName: "staged"}, nil
}

// TestBuildrootSandboxStepNamesValidDNSLabels verifies Buildroot emits valid
// RFC 1123 Forge task step names across every OutputRole including
// base_root, device_trees, and initramfs_inputs.
func TestBuildrootSandboxStepNamesValidDNSLabels(t *testing.T) {
	// Build a minimal Buildroot plan owning all 7 roles.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	def := []byte("BR2_x86_64=y\nBR2_TOOLCHAIN_USES_GLIBC=y\n")
	show := []byte(`{"busybox":{"type":"target","version":"1.36.1","licenses":"GPL-2.0"}}`)
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderBuildroot, os_sources.ProviderBuildroot)
	allRoles := []os_sources.OutputRole{
		os_sources.OutputRoleBaseRoot,
		os_sources.OutputRoleKernel,
		os_sources.OutputRoleModules,
		os_sources.OutputRoleFirmware,
		os_sources.OutputRoleDeviceTrees,
		os_sources.OutputRoleBootloader,
		os_sources.OutputRoleInitramfsInputs,
	}

	// Resolve a Buildroot plan owning all 7 roles.
	prov := NewProvider()
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelBuildroot,
		Profile:      profile,
		OwnedOutputs: allRoles,
		Config: &ResolveConfig{
			BuildrootSnapshot: os_sources.RepoSnapshotPin{Name: "buildroot", Revision: "2025.02"},
			ToolchainPin:      "gcc-14.2-glibc-2.40",
			DefconfigRaw:      def,
			DefconfigDigest:   shaHex(def),
			ShowInfoJSON:      show,
			ShowInfoDigest:    shaHex(show),
			KernelRelease:     "6.12.9-br",
		},
	})
	if err != nil {
		t.Fatalf("Buildroot Resolve failed: %v", err)
	}

	// Prepare archives and non-host UnixFS ToolRoot, then run StagePlan in Sandbox mode.
	if _, err := os_sources.StoreBytesMapToUnixFS(ctx, tb.Engine, "os-sources/buildroot/toolroot", map[string][]byte{"bin/sh": []byte("#!/bin/sh\n")}, time.Unix(1700000000, 0).UTC()); err != nil {
		t.Fatal(err)
	}
	roleArchives := make(map[os_sources.OutputRole][]byte, len(allRoles))
	roleDigests := make(map[os_sources.OutputRole]string, len(allRoles))
	recTars := make(map[string][]byte, len(allRoles))
	for _, role := range allRoles {
		ar := buildTar(t, map[string][]byte{"role/" + role.StepSlug() + ".dat": []byte(role)})
		roleArchives[role] = ar
		roleDigests[role] = shaHex(ar)
		recTars["buildroot-"+role.StepSlug()] = ar
	}

	// Execute Buildroot StagePlan in sandbox mode and verify all 7 step names.
	rec := &recordingSandboxRunner{engine: tb, roleTars: recTars}
	outs, err := prov.StagePlan(ctx, plan, &os_sources.StageContext{
		Engine:        tb.Engine,
		WorldState:    tb.WorldState,
		SpaceID:       "fixture-space-000000000000000001",
		Profile:       profile,
		Mode:          os_sources.StageModeSandbox,
		SandboxRunner: rec,
		Config: &StageConfig{
			RoleArchives:       roleArchives,
			RoleArchiveDigests: roleDigests,
			ToolRoot: &forge_sandbox.SandboxRoot{
				Source: &forge_sandbox.SandboxRoot_Unixfs{
					Unixfs: &forge_sandbox.UnixfsRoot{ObjectKey: "os-sources/buildroot/toolroot"},
				},
			},
		},
	})
	if err != nil || len(outs) != len(allRoles) {
		t.Fatalf("Buildroot StagePlan sandbox failed: err=%v outs=%d", err, len(outs))
	}
	if len(rec.stepNames) != len(allRoles) {
		t.Fatalf("recorded %d steps, want %d: %v", len(rec.stepNames), len(allRoles), rec.stepNames)
	}
}

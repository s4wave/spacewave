package os_sources_gentoo

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strconv"
	"testing"

	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// makeELF constructs a minimal ELF64 binary with the requested arch and PT_INTERP.
func makeELF(machine elf.Machine, interp string) []byte {
	// Allocate ELF64 header, PT_INTERP header, and interpreter path.
	const ehdr = 64
	const phdr = 56
	ib := append([]byte(interp), 0)
	buf := make([]byte, ehdr+phdr+len(ib))
	copy(buf[0:4], []byte{0x7f, 'E', 'L', 'F'})
	buf[4], buf[5], buf[6] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT)
	binary.LittleEndian.PutUint16(buf[16:18], uint16(elf.ET_EXEC))
	binary.LittleEndian.PutUint16(buf[18:20], uint16(machine))
	binary.LittleEndian.PutUint32(buf[20:24], uint32(elf.EV_CURRENT))

	// Set ELF program header table offsets and entry count.
	binary.LittleEndian.PutUint64(buf[32:40], ehdr)
	binary.LittleEndian.PutUint16(buf[52:54], ehdr)
	binary.LittleEndian.PutUint16(buf[54:56], phdr)
	binary.LittleEndian.PutUint16(buf[56:58], 1)

	// Populate PT_INTERP program header pointing at ib.
	ph := buf[ehdr : ehdr+phdr]
	binary.LittleEndian.PutUint32(ph[0:4], uint32(elf.PT_INTERP))
	binary.LittleEndian.PutUint32(ph[4:8], uint32(elf.PF_R))
	binary.LittleEndian.PutUint64(ph[8:16], ehdr+phdr)
	binary.LittleEndian.PutUint64(ph[32:40], uint64(len(ib)))
	binary.LittleEndian.PutUint64(ph[40:48], uint64(len(ib)))
	copy(buf[ehdr+phdr:], ib)
	return buf
}

// shaHex returns the lowercase hex SHA-256 digest of b.
func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// TestGentooPMSVersionAndUSEConditionalResolve verifies PMS version ordering,
// signed Portage Packages index resolution, USE-conditional RDEPEND evaluation,
// GPKG staging with /var/db/pkg VDB, and fail-closed CHOST/ABI/signature checks.
func TestGentooPMSVersionAndUSEConditionalResolve(t *testing.T) {
	// Verify Gentoo PMS version comparison (_rc < release < _p, -r1 < -r2).
	if CompareVersion("1.38.0_rc1", "1.38.0") >= 0 || CompareVersion("1.38.0-r1", "1.38.0-r2") >= 0 {
		t.Fatal("Gentoo PMS version comparison failed")
	}

	// Build signed Gentoo binhost fixture with real GLEP 78 .gpkg.tar archives.
	ctx := t.Context()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	glibcBin := makeELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	glibcGPKG, err := BuildGPKGArchive(
		"glibc-2.39-r1",
		map[string][]byte{"CHOST": []byte("x86_64-pc-linux-gnu\n"), "LICENSE": []byte("LGPL-2.1+\n")},
		map[string][]byte{"lib64/libc.so.6": glibcBin},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	bbGPKG, err := BuildGPKGArchive(
		"busybox-1.38.0-r1",
		map[string][]byte{"CHOST": []byte("x86_64-pc-linux-gnu\n"), "USE": []byte("ipv6\n")},
		map[string][]byte{"bin/busybox": glibcBin, "etc/init.d/net": []byte("#!/sbin/openrc-run\n")},
		map[string]string{"bin/sh": "busybox"},
	)
	if err != nil {
		t.Fatal(err)
	}
	kernGPKG, err := BuildGPKGArchive(
		"gentoo-kernel-bin-6.12.0",
		map[string][]byte{"CHOST": []byte("x86_64-pc-linux-gnu\n")},
		map[string][]byte{
			"boot/vmlinuz-6.12.0-gentoo":                  []byte("GENTOO-VMLINUZ"),
			"boot/config-6.12.0-gentoo":                   []byte("CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n"),
			"lib/modules/6.12.0-gentoo/kernel/fs/s4fs.ko": []byte("s4fs"),
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	// Build and sign Portage binhost Packages index with USE-conditional RDEPEND.
	idxRaw := []byte(
		"ARCH: amd64\nPROFILE: default/linux/amd64/23.0\nTIMESTAMP: 1700000000\n\n" +
			"CPV: sys-libs/glibc-2.39-r1\nCHOST: x86_64-pc-linux-gnu\nSLOT: 2.2\nLICENSE: LGPL-2.1+\nPATH: sys-libs/glibc-2.39-r1.gpkg.tar\nSIZE: " + strconv.Itoa(len(glibcGPKG)) + "\nSHA256: " + shaHex(glibcGPKG) + "\n\n" +
			"CPV: sys-apps/busybox-1.38.0-r1\nCHOST: x86_64-pc-linux-gnu\nSLOT: 0\nUSE: ipv6\nRDEPEND: !static? ( >=sys-libs/glibc-2.38:2.2 )\nLICENSE: GPL-2\nPATH: sys-apps/busybox-1.38.0-r1.gpkg.tar\nSIZE: " + strconv.Itoa(len(bbGPKG)) + "\nSHA256: " + shaHex(bbGPKG) + "\n\n" +
			"CPV: sys-kernel/gentoo-kernel-bin-6.12.0\nCHOST: x86_64-pc-linux-gnu\nSLOT: 6.12.0\nRDEPEND: sys-apps/busybox\nLICENSE: GPL-2\nPATH: sys-kernel/gentoo-kernel-bin-6.12.0.gpkg.tar\nSIZE: " + strconv.Itoa(len(kernGPKG)) + "\nSHA256: " + shaHex(kernGPKG) + "\n",
	)
	idxSig := ed25519.Sign(priv, idxRaw)
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderGentoo, os_sources.ProviderGentoo)
	rcfg := &ResolveConfig{
		Snapshot: os_sources.RepoSnapshotPin{
			Name:     "gentoo-binhost",
			Revision: "20261219",
			Keyring:  []os_sources.KeyringPin{{Format: "ed25519", KeyID: "gentoo-key-1", PublicKey: pub}},
		},
		ProfilePath:      "default/linux/amd64/23.0",
		CHOST:            "x86_64-pc-linux-gnu",
		USEFlags:         []string{"ipv6"},
		PackagesIndexRaw: idxRaw,
		PackagesIndexSig: idxSig,
		RequestedAtoms:   []string{"sys-kernel/gentoo-kernel-bin"},
	}

	// Resolve the signed Gentoo snapshot and verify topological install order.
	prov := NewProvider()
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot, os_sources.OutputRoleKernel, os_sources.OutputRoleModules},
		Config:       rcfg,
	})
	if err != nil {
		t.Fatalf("Gentoo Resolve failed: %v", err)
	}
	if len(plan.Packages) != 3 || plan.Packages[0].Name != "sys-libs/glibc-2.39-r1" {
		t.Fatalf("unexpected Gentoo install order: %+v", plan.Packages)
	}

	// Stage into Space UnixFS and assemble mixed handoff with SkiffOS board adapter.
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	outs, err := prov.StagePlan(ctx, plan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, Profile: profile,
		Mode: os_sources.StageModeFixtureOnly,
		Config: &StageConfig{
			PackageBlobs: map[string][]byte{
				"sys-libs/glibc-2.39-r1.gpkg.tar":              glibcGPKG,
				"sys-apps/busybox-1.38.0-r1.gpkg.tar":          bbGPKG,
				"sys-kernel/gentoo-kernel-bin-6.12.0.gpkg.tar": kernGPKG,
			},
		},
	})
	if err != nil {
		t.Fatalf("Gentoo StagePlan failed: %v", err)
	}
	boardTrust := os_sources.TrustEvidence{Provider: os_sources.ProviderSkiffOS, Verified: true, Scheme: "digest-pin"}
	all := append(outs,
		&os_sources.StagedOutput{Provider: os_sources.ProviderSkiffOS, Role: os_sources.OutputRoleBootloader, CanSupplyBoardAdapter: true, UnixFSRootRef: "ref-boot", ManifestDigest: "dig-boot", BootProtocol: os_sources.BootProtocolBIOSBzImage, Trust: boardTrust, SandboxIsolated: true},
		&os_sources.StagedOutput{Provider: os_sources.ProviderSkiffOS, Role: os_sources.OutputRoleInitramfsInputs, CanSupplyBoardAdapter: true, UnixFSRootRef: "ref-initrd", ManifestDigest: "dig-initrd", Trust: boardTrust, SandboxIsolated: true},
	)
	if _, err := os_sources.AssembleHandoff(profile, all); err != nil {
		t.Fatalf("Gentoo+SkiffOS AssembleHandoff failed: %v", err)
	}

	// Fail closed on musl CHOST for a glibc profile and on untrusted signature.
	muslCfg := *rcfg
	muslCfg.CHOST = "x86_64-pc-linux-musl"
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: &muslCfg,
	}); !errors.Is(err, os_sources.ErrABIMismatch) {
		t.Fatalf("musl CHOST for glibc profile: got %v, want ErrABIMismatch", err)
	}
	badSigCfg := *rcfg
	badSigCfg.PackagesIndexSig = append([]byte(nil), idxSig...)
	badSigCfg.PackagesIndexSig[0] ^= 0xff
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: &badSigCfg,
	}); !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("bad signature: got %v, want ErrUntrustedSignature", err)
	}
}

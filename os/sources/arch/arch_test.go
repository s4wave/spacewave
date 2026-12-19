package os_sources_arch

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
	"time"

	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// makeELF constructs a minimal ELF64 binary with the requested arch and PT_INTERP.
func makeELF(machine elf.Machine, interp string) []byte {
	// Allocate ELF64 header, PT_INTERP header, and interpreter string.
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

// TestArchSyncDBCoherentTransactionAndHandoff verifies ALPM vercmp, signed
// pacman sync DB parsing, coherent transaction resolution, zstd .pkg.tar.zst
// staging with /var/lib/pacman/local DB, Arch kernel layout, and fail-closed gates.
func TestArchSyncDBCoherentTransactionAndHandoff(t *testing.T) {
	// Verify ALPM vercmp ordering rules.
	if CompareVersion("6.12.1.arch1-1", "6.12.2.arch1-1") >= 0 || CompareVersion("1:1.0-1", "2.0-1") <= 0 {
		t.Fatal("ALPM CompareVersion failed")
	}

	// Build signed Arch sync DB and real zstd .pkg.tar.zst packages.
	ctx := t.Context()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	glibcBin := makeELF(elf.EM_X86_64, "/usr/lib64/ld-linux-x86-64.so.2")
	glibcPkg, err := BuildPkgArchive(
		"pkgname = glibc\npkgver = 2.40-1\narch = x86_64\nlicense = GPL-2.0-or-later\n",
		nil,
		map[string][]byte{"usr/lib/libc.so.6": glibcBin},
		map[string]string{"lib64": "usr/lib"},
	)
	if err != nil {
		t.Fatal(err)
	}
	bashPkg, err := BuildPkgArchive(
		"pkgname = bash\npkgver = 5.2.037-1\narch = x86_64\nlicense = GPL-3.0-or-later\n",
		[]byte("post_install() { :; }\n"),
		map[string][]byte{"usr/bin/bash": glibcBin},
		map[string]string{"usr/bin/sh": "bash"},
	)
	if err != nil {
		t.Fatal(err)
	}
	linuxPkg, err := BuildPkgArchive(
		"pkgname = linux\npkgver = 6.12.1.arch1-1\narch = x86_64\nlicense = GPL-2.0-only\n",
		nil,
		map[string][]byte{
			"usr/lib/modules/6.12.1-arch1-1/vmlinuz":               []byte("ARCH-VMLINUZ"),
			"boot/config-6.12.1-arch1-1":                           []byte("CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n"),
			"usr/lib/modules/6.12.1-arch1-1/kernel/fs/s4fs.ko.zst": []byte("zst-s4fs"),
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	// Build and sign pacman sync DB tarball.
	syncDB, err := BuildSyncDBTar(map[string][]byte{
		"glibc-2.40-1/desc": []byte(
			"%NAME%\nglibc\n\n%VERSION%\n2.40-1\n\n%FILENAME%\nglibc-2.40-1-x86_64.pkg.tar.zst\n\n%ARCH%\nx86_64\n\n%SHA256SUM%\n" + shaHex(glibcPkg) + "\n\n%ISIZE%\n" + strconv.Itoa(len(glibcPkg)) + "\n\n%LICENSE%\nGPL-2.0-or-later\n",
		),
		"bash-5.2.037-1/desc": []byte(
			"%NAME%\nbash\n\n%VERSION%\n5.2.037-1\n\n%FILENAME%\nbash-5.2.037-1-x86_64.pkg.tar.zst\n\n%ARCH%\nx86_64\n\n%SHA256SUM%\n" + shaHex(bashPkg) + "\n\n%DEPENDS%\nglibc>=2.40\n\n%PROVIDES%\nsh\n\n%ISIZE%\n" + strconv.Itoa(len(bashPkg)) + "\n\n%LICENSE%\nGPL-3.0-or-later\n",
		),
		"linux-6.12.1.arch1-1/desc": []byte(
			"%NAME%\nlinux\n\n%VERSION%\n6.12.1.arch1-1\n\n%FILENAME%\nlinux-6.12.1.arch1-1-x86_64.pkg.tar.zst\n\n%ARCH%\nx86_64\n\n%SHA256SUM%\n" + shaHex(linuxPkg) + "\n\n%DEPENDS%\nsh\n\n%ISIZE%\n" + strconv.Itoa(len(linuxPkg)) + "\n\n%LICENSE%\nGPL-2.0-only\n",
		),
	})
	if err != nil {
		t.Fatal(err)
	}
	syncSig := ed25519.Sign(priv, syncDB)
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderArch, os_sources.ProviderArch)
	rcfg := &ResolveConfig{
		Snapshot: os_sources.RepoSnapshotPin{
			Name:     "arch-core",
			Suite:    "core",
			Revision: "2026-12-19",
			Keyring:  []os_sources.KeyringPin{{Format: "ed25519", KeyID: "arch-key-1", PublicKey: pub}},
		},
		SyncDBRaw:         syncDB,
		SyncDBSig:         syncSig,
		RequestedPackages: []string{"linux"},
	}

	// Resolve the coherent pacman transaction and verify topological install order.
	prov := NewProvider()
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot, os_sources.OutputRoleKernel, os_sources.OutputRoleModules},
		Now:          time.Unix(1700000000, 0).UTC(),
		Config:       rcfg,
	})
	if err != nil {
		t.Fatalf("Arch Resolve failed: %v", err)
	}
	if len(plan.Packages) != 3 || plan.Packages[0].Name != "glibc" || plan.Packages[1].Name != "bash" {
		t.Fatalf("unexpected Arch transaction order: %+v", plan.Packages)
	}

	// Stage into Space UnixFS and verify Arch+SkiffOS handoff succeeds.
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
				"glibc-2.40-1-x86_64.pkg.tar.zst":         glibcPkg,
				"bash-5.2.037-1-x86_64.pkg.tar.zst":       bashPkg,
				"linux-6.12.1.arch1-1-x86_64.pkg.tar.zst": linuxPkg,
			},
			PackageSigs: map[string][]byte{
				"linux-6.12.1.arch1-1-x86_64.pkg.tar.zst": ed25519.Sign(priv, linuxPkg),
			},
		},
	})
	if err != nil {
		t.Fatalf("Arch StagePlan failed: %v", err)
	}
	boardTrust := os_sources.TrustEvidence{Provider: os_sources.ProviderSkiffOS, Verified: true, Scheme: "digest-pin"}
	all := append(outs,
		&os_sources.StagedOutput{Provider: os_sources.ProviderSkiffOS, Role: os_sources.OutputRoleBootloader, CanSupplyBoardAdapter: true, UnixFSRootRef: "ref-boot", ManifestDigest: "dig-boot", BootProtocol: os_sources.BootProtocolBIOSBzImage, Trust: boardTrust, SandboxIsolated: true},
		&os_sources.StagedOutput{Provider: os_sources.ProviderSkiffOS, Role: os_sources.OutputRoleInitramfsInputs, CanSupplyBoardAdapter: true, UnixFSRootRef: "ref-initrd", ManifestDigest: "dig-initrd", Trust: boardTrust, SandboxIsolated: true},
	)
	if _, err := os_sources.AssembleHandoff(profile, all); err != nil {
		t.Fatalf("Arch+SkiffOS AssembleHandoff failed: %v", err)
	}

	// Fail closed on tampered sync DB signature and foreign arm64 profile.
	badSigCfg := *rcfg
	badSigCfg.SyncDBSig = append([]byte(nil), syncSig...)
	badSigCfg.SyncDBSig[0] ^= 0xff
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: &badSigCfg,
	}); !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("tampered sync DB sig: got %v, want ErrUntrustedSignature", err)
	}
	armProfile := *profile
	armProfile.Arch = os_sources.ArchARM64
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: &armProfile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: rcfg,
	}); !errors.Is(err, os_sources.ErrArchMismatch) {
		t.Fatalf("foreign arch: got %v, want ErrArchMismatch", err)
	}
}

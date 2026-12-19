//go:build linux

package os_sources_all_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_arch "github.com/s4wave/spacewave/os/sources/arch"
	os_sources_debian "github.com/s4wave/spacewave/os/sources/debian"
	os_sources_gentoo "github.com/s4wave/spacewave/os/sources/gentoo"
)

// skiffosAcceptanceSpaceID explicitly pins live Linux distribution acceptance
// runs to the skiffos Space and never aperture.
const skiffosAcceptanceSpaceID = "01ma72avpxsrv258dne8q9nbqb"

// acceptanceEnvConfig holds validated paths and target Space identity for real
// upstream Linux distribution staging and QEMU boot acceptance runs.
type acceptanceEnvConfig struct {
	// rootDir is SW_DISTRO_ACCEPTANCE_DIR containing downloaded official signed inputs.
	rootDir string
	// spaceID is the explicit target Space ID (skiffos 01ma72avpxsrv258dne8q9nbqb).
	spaceID string
	// boardKernel is the optional SkiffOS default QEMU x86_64 bzImage path.
	boardKernel string
}

// requireAcceptanceEnv validates SW_DISTRO_ACCEPTANCE_DIR, bwrap, gpgv, and
// explicit skiffos Space isolation before running real upstream staging tests.
func requireAcceptanceEnv(t *testing.T) acceptanceEnvConfig {
	// Require explicit acceptance artifact directory and Linux bwrap/gpgv binaries.
	t.Helper()
	rootDir := strings.TrimSpace(os.Getenv("SW_DISTRO_ACCEPTANCE_DIR"))
	if rootDir == "" {
		t.Skip("set SW_DISTRO_ACCEPTANCE_DIR to real official signed distro artifacts")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("requires Linux bwrap")
	}
	if _, err := exec.LookPath("gpgv"); err != nil {
		t.Skip("requires gpgv for official OpenPGP signature verification")
	}

	// Enforce explicit skiffos Space ID and refuse aperture.
	spaceID := strings.TrimSpace(os.Getenv("SPACEWAVE_OS_SOURCES_SPACE_ID"))
	if spaceID == "" {
		spaceID = skiffosAcceptanceSpaceID
	}
	if spaceID != skiffosAcceptanceSpaceID {
		t.Fatalf("acceptance tests must target skiffos Space %s, got %q", skiffosAcceptanceSpaceID, spaceID)
	}
	return acceptanceEnvConfig{
		rootDir:     rootDir,
		spaceID:     spaceID,
		boardKernel: strings.TrimSpace(os.Getenv("SW_DISTRO_BOARD_KERNEL")),
	}
}

// buildDisposableToolRootWithXZ builds a dedicated trusted non-root toolroot
// containing minimal staging binaries including xz for real Debian/Gentoo/Arch
// archives, never mounting host "/".
func buildDisposableToolRootWithXZ(t *testing.T) (string, *forge_sandbox.SandboxRoot) {
	// Create a dedicated trusted base directory and disposable toolroot beneath it.
	t.Helper()
	baseDir := t.TempDir()
	root := filepath.Join(baseDir, "toolroot")
	for _, d := range []string{"bin", "usr/bin", "lib", "lib64", "tmp", "dev", "proc"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Copy minimal staging tools including xz/bzip2 and their shared libraries.
	bins := []string{
		"sh", "tar", "ar", "mkdir", "cp", "cat", "printf",
		"find", "head", "gzip", "zstd", "xz", "unxz", "bzip2", "dpkg-deb",
	}
	copied := make(map[string]struct{})
	for _, b := range bins {
		p, err := exec.LookPath(b)
		if err != nil {
			continue
		}
		copyWithDeps(t, root, p, copied)
		if b == "sh" && p != "/bin/sh" {
			copyFileToRoot(t, root, p, "bin/sh", copied)
		}
	}
	if err := os_sources.WriteToolRootMarker(root); err != nil {
		t.Fatal(err)
	}
	return baseDir, &forge_sandbox.SandboxRoot{
		Source: &forge_sandbox.SandboxRoot_Host{
			Host: &forge_sandbox.HostRoot{HostPath: root},
		},
	}
}

// loadArtifactDir reads regular files matching suffixes from dir into a map
// keyed by both relative path and base filename.
func loadArtifactDir(t *testing.T, dir string, suffixes ...string) map[string][]byte {
	// Walk dir reading all files matching the requested archive suffixes.
	t.Helper()
	out := make(map[string][]byte)
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, wErr error) error {
		if wErr != nil || d.IsDir() {
			return wErr
		}
		matched := len(suffixes) == 0
		for _, suf := range suffixes {
			if strings.HasSuffix(d.Name(), suf) {
				matched = true
				break
			}
		}
		if !matched {
			return nil
		}
		raw, rErr := os.ReadFile(p)
		if rErr != nil {
			return rErr
		}
		rel, rErr := filepath.Rel(dir, p)
		if rErr != nil {
			return rErr
		}
		slashRel := filepath.ToSlash(rel)
		out[slashRel] = raw
		out[path.Base(slashRel)] = raw
		return nil
	})
	if err != nil {
		t.Fatalf("load artifacts from %s: %v", dir, err)
	}
	return out
}

// readRequiredFile reads a required acceptance fixture file from path.
func readRequiredFile(t *testing.T, p string) []byte {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read required acceptance file %s: %v", p, err)
	}
	return raw
}

// exportUnixFSToInitramfsCPIO walks a staged Space UnixFS root tree inside ws,
// writes all directories, regular files, symlinks, and an explicit /init test
// harness into a gzip-compressed Linux newc cpio initramfs archive.
func exportUnixFSToInitramfsCPIO(
	t *testing.T,
	ctx context.Context,
	ws world.WorldState,
	out *os_sources.StagedOutput,
	initScript string,
) string {
	// Parse the staged UnixFS root reference and create the output initramfs file.
	t.Helper()
	rootRef, err := block.UnmarshalBlockRefB58(out.UnixFSRootRef)
	if err != nil {
		t.Fatalf("unmarshal UnixFS root ref %q: %v", out.UnixFSRootRef, err)
	}
	initrdPath := filepath.Join(t.TempDir(), string(out.Provider)+"-initramfs.cpio.gz")
	f, err := os.Create(initrdPath)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	cw := &cpioNewcWriter{w: gz, nextIno: 1}

	// Emit standard top-level runtime directories and the explicit /init script.
	emittedDirs := make(map[string]struct{})
	ensureCPIODir := func(dir string) error {
		clean := strings.Trim(path.Clean("/"+dir), "/")
		if clean == "" || clean == "." {
			return nil
		}
		parts := strings.Split(clean, "/")
		cur := ""
		for _, part := range parts {
			if cur == "" {
				cur = part
			} else {
				cur += "/" + part
			}
			if _, ok := emittedDirs[cur]; ok {
				continue
			}
			emittedDirs[cur] = struct{}{}
			if err := cw.writeEntry(cur, 0o040755, nil); err != nil {
				return err
			}
		}
		return nil
	}
	for _, baseDir := range []string{"proc", "sys", "dev", "tmp", "run"} {
		if err := ensureCPIODir(baseDir); err != nil {
			t.Fatal(err)
		}
	}
	if err := cw.writeEntry("init", 0o100755, []byte(initScript)); err != nil {
		t.Fatal(err)
	}

	// Stream every regular file, directory, and symlink directly from Space UnixFS.
	err = ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open a read-only UnixFS handle anchored at rootRef.
		treeCs := cs.Clone()
		treeCs.SetRootRef(rootRef)
		rfs := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, treeCs, nil)
		defer rfs.Release()
		h, err := unixfs.NewFSHandle(rfs)
		if err != nil {
			return err
		}
		defer h.Release()
		ioFS := unixfs_iofs.NewFS(ctx, h)

		// Emit entries in deterministic sorted path order skipping any duplicate /init.
		owners := slices.Clone(out.FileOwners)
		for _, fo := range owners {
			clean := strings.Trim(path.Clean("/"+fo.Path), "/")
			if clean == "" || clean == "." || clean == "init" {
				continue
			}
			if fo.IsDir {
				if err := ensureCPIODir(clean); err != nil {
					return err
				}
				continue
			}
			if parent := path.Dir(clean); parent != "." && parent != "" {
				if err := ensureCPIODir(parent); err != nil {
					return err
				}
			}
			if fo.IsSymlink {
				if err := cw.writeEntry(clean, 0o120777, []byte(fo.SymlinkTarget)); err != nil {
					return err
				}
				continue
			}

			// Read regular file content straight from Space UnixFS.
			uf, oErr := ioFS.Open(clean)
			if oErr != nil {
				return oErr
			}
			data, rErr := io.ReadAll(uf)
			_ = uf.Close()
			if rErr != nil {
				return rErr
			}
			mode := uint32(0o100000) | (fo.Mode & 0o777)
			if fo.Mode&0o777 == 0 {
				mode = 0o100644
			}
			if err := cw.writeEntry(clean, mode, data); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		_ = gz.Close()
		_ = f.Close()
		t.Fatalf("export UnixFS tree %s to initramfs: %v", out.UnixFSRootRef, err)
	}

	// Write cpio TRAILER!!! and close gzip and output file cleanly.
	if err := cw.writeTrailer(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return initrdPath
}

// cpioNewcWriter writes Linux initramfs SVR4 newc cpio entries.
type cpioNewcWriter struct {
	// w is the underlying output stream.
	w io.Writer
	// nextIno assigns sequential unique inode numbers.
	nextIno uint32
}

// writeEntry appends one SVR4 newc cpio header and 4-byte padded payload.
func (c *cpioNewcWriter) writeEntry(name string, mode uint32, body []byte) error {
	// Format fixed 110-byte ASCII hex newc header followed by NUL-terminated name.
	c.nextIno++
	nameBytes := append([]byte(name), 0)
	hdr := "070701" +
		hex8(c.nextIno) +
		hex8(mode) +
		hex8(0) +
		hex8(0) +
		hex8(1) +
		hex8(1700000000) +
		hex8(uint32(len(body))) +
		hex8(0) +
		hex8(0) +
		hex8(0) +
		hex8(0) +
		hex8(uint32(len(nameBytes))) +
		hex8(0)
	if _, err := io.WriteString(c.w, hdr); err != nil {
		return err
	}
	if _, err := c.w.Write(nameBytes); err != nil {
		return err
	}
	if err := c.pad4(110 + len(nameBytes)); err != nil {
		return err
	}
	if len(body) > 0 {
		if _, err := c.w.Write(body); err != nil {
			return err
		}
		if err := c.pad4(len(body)); err != nil {
			return err
		}
	}
	return nil
}

// writeTrailer appends the mandatory cpio TRAILER!!! record.
func (c *cpioNewcWriter) writeTrailer() error {
	return c.writeEntry("TRAILER!!!", 0, nil)
}

// pad4 pads n bytes up to the next 4-byte boundary with NUL bytes.
func (c *cpioNewcWriter) pad4(n int) error {
	rem := n % 4
	if rem == 0 {
		return nil
	}
	var zeros [4]byte
	_, err := c.w.Write(zeros[:4-rem])
	return err
}

// hex8 formats v as an 8-digit uppercase ASCII hex string without fmt.
func hex8(v uint32) string {
	s := strings.ToUpper(strconv.FormatUint(uint64(v), 16))
	if len(s) >= 8 {
		return s[len(s)-8:]
	}
	return strings.Repeat("0", 8-len(s)) + s
}

// bootQEMUAndAssertMarkers launches isolated qemu-system-x86_64 with no
// network or host mounts and verifies every required serial console marker.
func bootQEMUAndAssertMarkers(
	t *testing.T,
	ctx context.Context,
	label string,
	kernelPath string,
	initrdPath string,
	markers []string,
) string {
	// Require qemu-system-x86_64 and select KVM when /dev/kvm is accessible.
	t.Helper()
	qemuBin, err := exec.LookPath("qemu-system-x86_64")
	if err != nil {
		t.Skip("qemu-system-x86_64 not available")
	}
	accel := "tcg"
	cpu := "max"
	if f, kErr := os.OpenFile("/dev/kvm", os.O_RDWR, 0); kErr == nil {
		_ = f.Close()
		accel = "kvm"
		cpu = "host"
	}

	// Boot kernel + initramfs strictly offline with serial output captured to a file.
	logPath := filepath.Join(t.TempDir(), label+"-serial.log")
	bootCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	args := []string{
		"-accel", accel,
		"-cpu", cpu,
		"-m", "512",
		"-smp", "1",
		"-nodefaults",
		"-no-reboot",
		"-display", "none",
		"-nic", "none",
		"-serial", "file:" + logPath,
		"-kernel", kernelPath,
		"-initrd", initrdPath,
		"-append", "console=ttyS0 rdinit=/init panic=-1 quiet sysrq_always_enabled=1",
	}
	cmd := exec.CommandContext(bootCtx, qemuBin, args...)
	out, runErr := cmd.CombinedOutput()
	serialBytes, _ := os.ReadFile(logPath)
	serial := string(serialBytes)
	if runErr != nil {
		t.Fatalf("QEMU boot %s failed: %v\nstderr=%s\nserial=\n%s", label, runErr, string(out), serial)
	}

	// Assert every required guest execution marker appeared on serial console.
	for _, m := range markers {
		if !strings.Contains(serial, m) {
			t.Fatalf("QEMU boot %s missing marker %q\nserial=\n%s", label, m, serial)
		}
	}
	t.Logf("QEMU boot %s (%s) verified markers %v", label, accel, markers)
	return serial
}

// TestRealOfficialDebianBookwormAPTStageAndBootLinux proves independent real
// official Debian Bookworm APT resolution, OpenPGP gpgv verification, Forge
// Bubblewrap staging into Space UnixFS (skiffos 01ma72avpxsrv258dne8q9nbqb),
// real Debian linux-image kernel/modules staging + fail-closed ErrMissingS4FS,
// and isolated QEMU boot of the staged Debian root under both the default board
// kernel and the real staged Debian kernel.
func TestRealOfficialDebianBookwormAPTStageAndBootLinux(t *testing.T) {
	// Load official Debian Bookworm signed artifacts from SW_DISTRO_ACCEPTANCE_DIR.
	env := requireAcceptanceEnv(t)
	debDir := filepath.Join(env.rootDir, "debian")
	inRelease := readRequiredFile(t, filepath.Join(debDir, "InRelease"))
	packagesGz := readRequiredFile(t, filepath.Join(debDir, "Packages.gz"))
	keyring := readRequiredFile(t, filepath.Join(debDir, "debian-archive-keyring.gpg"))
	debBlobs := loadArtifactDir(t, filepath.Join(debDir, "pool"), ".deb")
	if len(debBlobs) == 0 {
		t.Fatalf("no official Debian .deb archives found under %s", filepath.Join(debDir, "pool"))
	}

	// Start isolated Forge Cluster + Worker + Linux Bubblewrap with xz toolroot.
	ctx := t.Context()
	baseDir, toolRoot := buildDisposableToolRootWithXZ(t)
	guard := os_sources.NewTrustedToolRootGuard(baseDir)
	tb, execRunner := newRealBwrapForgeExecutor(t, guard)
	debProv := os_sources_debian.NewProvider()
	rootProfile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderDebian, os_sources.ProviderSkiffOS)

	// 1. Resolve official Debian Bookworm base root (busybox-static + dash + base-files).
	baseRCfg := &os_sources_debian.ResolveConfig{
		Snapshot: os_sources.RepoSnapshotPin{
			Name:      "debian-bookworm-official",
			URI:       "https://deb.debian.org/debian",
			Suite:     "bookworm",
			Component: "main",
			Revision:  "bookworm-live",
			Keyring: []os_sources.KeyringPin{{
				Format:    "openpgp",
				KeyID:     "debian-12-bookworm",
				PublicKey: keyring,
			}},
		},
		InRelease:         inRelease,
		PackagesIndexPath: "main/binary-amd64/Packages.gz",
		PackagesIndexRaw:  packagesGz,
		RequestedPackages: []string{"busybox-static", "dash", "base-files"},
	}
	basePlan, err := debProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      rootProfile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot},
		Now:          time.Unix(1700000000, 0).UTC(),
		Config:       baseRCfg,
	})
	if err != nil {
		t.Fatalf("real Debian Bookworm Resolve failed: %v", err)
	}
	if len(basePlan.Packages) < 15 || !basePlan.Trust.Verified || basePlan.Trust.ReleaseAuthorized {
		t.Fatalf("unexpected real Debian Bookworm plan: pkgs=%d trust=%+v", len(basePlan.Packages), basePlan.Trust)
	}
	t.Logf("Debian Bookworm base_root resolved %d official packages (key=%v, planDigest=%s)", len(basePlan.Packages), basePlan.Trust.KeyIDs, basePlan.PlanDigest[:16])

	// Fail closed on tampered real InRelease and foreign arm64 architecture.
	badRelCfg := *baseRCfg
	badRelCfg.InRelease = bytes.Replace(inRelease, []byte("bookworm"), []byte("bullseye"), 1)
	if _, err := debProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: rootProfile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: &badRelCfg,
	}); !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("tampered official Debian InRelease: got %v, want ErrUntrustedSignature", err)
	}
	armProfile := *rootProfile
	armProfile.Arch = os_sources.ArchARM64
	if _, err := debProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: &armProfile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: baseRCfg,
	}); !errors.Is(err, os_sources.ErrArchMismatch) {
		t.Fatalf("wrong arch on Debian amd64 Packages.gz: got %v, want ErrArchMismatch", err)
	}

	// Stage official Debian base_root twice via real Forge Bubblewrap to verify reproducibility.
	stageCtx := &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, SpaceID: env.spaceID,
		Profile: rootProfile, SandboxRunner: execRunner,
		Now:    time.Unix(1700000000, 0).UTC(),
		Config: &os_sources_debian.StageConfig{DebBlobs: debBlobs, ToolRoot: toolRoot},
	}
	baseOuts1, err := debProv.StagePlan(ctx, basePlan, stageCtx)
	if err != nil || len(baseOuts1) != 1 {
		t.Fatalf("real Debian base_root Forge bwrap StagePlan #1 failed: err=%v outs=%d", err, len(baseOuts1))
	}
	baseOuts2, err := debProv.StagePlan(ctx, basePlan, stageCtx)
	if err != nil || len(baseOuts2) != 1 {
		t.Fatalf("real Debian base_root Forge bwrap StagePlan #2 failed: err=%v outs=%d", err, len(baseOuts2))
	}
	baseOut := baseOuts1[0]
	if baseOut.ManifestDigest != baseOuts2[0].ManifestDigest || baseOut.UnixFSRootRef != baseOuts2[0].UnixFSRootRef {
		t.Fatalf("real Debian reproducibility mismatch: dig1=%s dig2=%s ref1=%s ref2=%s",
			baseOut.ManifestDigest, baseOuts2[0].ManifestDigest, baseOut.UnixFSRootRef, baseOuts2[0].UnixFSRootRef)
	}
	if baseOut.DetectedArch != os_sources.ArchAMD64 || baseOut.DetectedABI != os_sources.ABIGlibc || !baseOut.Reconciliation.PackageDBVerified {
		t.Fatalf("unexpected real Debian staged metadata: arch=%s abi=%s reconcile=%+v", baseOut.DetectedArch, baseOut.DetectedABI, baseOut.Reconciliation)
	}
	assertUnixFSPathPresence(t, ctx, tb.WorldState, baseOut.UnixFSRootRef,
		[]string{"var/lib/dpkg/status", "var/lib/dpkg/info/dash.list", "etc/debian_version", "bin/busybox", "bin/dash"},
		nil,
	)
	t.Logf("Debian Bookworm base_root staged reproducibly: files=%d bytes=%d rootRef=%s", baseOut.FileCount, baseOut.TotalBytes, baseOut.UnixFSRootRef)

	// Fail closed on a tampered real .deb blob before staging.
	tamperedBlobs := make(map[string][]byte, len(debBlobs))
	for k, v := range debBlobs {
		tamperedBlobs[k] = v
	}
	firstPkg := basePlan.Packages[0]
	orig := debBlobs[path.Base(firstPkg.Filename)]
	bad := append([]byte(nil), orig...)
	bad[len(bad)/2] ^= 0xff
	tamperedBlobs[firstPkg.Filename] = bad
	tamperedBlobs[path.Base(firstPkg.Filename)] = bad
	if _, err := debProv.StagePlan(ctx, basePlan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, SpaceID: env.spaceID,
		Profile: rootProfile, SandboxRunner: execRunner,
		Config: &os_sources_debian.StageConfig{DebBlobs: tamperedBlobs, ToolRoot: toolRoot},
	}); !errors.Is(err, os_sources.ErrDigestMismatch) {
		t.Fatalf("tampered official .deb: got %v, want ErrDigestMismatch", err)
	}

	// 2. Resolve and stage official Debian Bookworm linux-image kernel + modules if present.
	var debKernelPath string
	kernPkg := strings.TrimSpace(os.Getenv("SW_DISTRO_DEBIAN_KERNEL_PKG"))
	if kernPkg == "" {
		kernPkg = "linux-image-6.1.0-50-amd64"
	}
	kernDebs := loadArtifactDir(t, filepath.Join(debDir, "kernel-pool"), ".deb")
	if len(kernDebs) > 0 {
		allDebs := make(map[string][]byte, len(debBlobs)+len(kernDebs))
		for k, v := range debBlobs {
			allDebs[k] = v
		}
		for k, v := range kernDebs {
			allDebs[k] = v
		}
		kernProfile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderDebian, os_sources.ProviderDebian)
		kernRCfg := *baseRCfg
		kernRCfg.RequestedPackages = []string{kernPkg}
		kernPlan, kErr := debProv.Resolve(ctx, &os_sources.ResolveRequest{
			EntryLevel:   os_sources.EntryLevelSpacewaveOS,
			Profile:      kernProfile,
			OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleKernel, os_sources.OutputRoleModules},
			Now:          time.Unix(1700000000, 0).UTC(),
			Config:       &kernRCfg,
		})
		if kErr != nil {
			t.Fatalf("real Debian kernel Resolve failed: %v", kErr)
		}
		kernOuts, sErr := debProv.StagePlan(ctx, kernPlan, &os_sources.StageContext{
			Engine: tb.Engine, WorldState: tb.WorldState, SpaceID: env.spaceID,
			Profile: kernProfile, SandboxRunner: execRunner,
			Now:    time.Unix(1700000000, 0).UTC(),
			Config: &os_sources_debian.StageConfig{DebBlobs: allDebs, ToolRoot: toolRoot},
		})
		if sErr != nil || len(kernOuts) != 2 {
			t.Fatalf("real Debian kernel Forge bwrap StagePlan failed: err=%v outs=%d", sErr, len(kernOuts))
		}
		var kOut, mOut *os_sources.StagedOutput
		for _, o := range kernOuts {
			if o.Role == os_sources.OutputRoleKernel {
				kOut = o
			} else if o.Role == os_sources.OutputRoleModules {
				mOut = o
			}
		}
		if kOut == nil || mOut == nil || kOut.KernelRelease == "" || kOut.KernelRelease != mOut.KernelRelease {
			t.Fatalf("unexpected real Debian kernel/modules outputs: kOut=%+v mOut=%+v", kOut, mOut)
		}
		if kOut.KernelConfig["CONFIG_VIRTIO_BLK"] == "" {
			t.Fatalf("expected published CONFIG_VIRTIO_BLK in real Debian kernel config")
		}
		t.Logf("Debian Bookworm kernel+modules staged: release=%s kernelFiles=%d moduleFiles=%d drivers=%d",
			kOut.KernelRelease, kOut.FileCount, mOut.FileCount, len(mOut.DetectedDrivers))

		// Confirm AssembleHandoff fails closed with ErrMissingS4FS on stock Debian kernel.
		boardTrust := os_sources.TrustEvidence{Provider: os_sources.ProviderSkiffOS, Verified: true, Scheme: "digest-pin"}
		_, hErr := os_sources.AssembleHandoff(kernProfile, []*os_sources.StagedOutput{
			baseOut, kOut, mOut,
			{Provider: os_sources.ProviderSkiffOS, Role: os_sources.OutputRoleBootloader, CanSupplyBoardAdapter: true, UnixFSRootRef: "ref-boot", ManifestDigest: "dig-boot", BootProtocol: os_sources.BootProtocolBIOSBzImage, Trust: boardTrust, SandboxIsolated: true},
			{Provider: os_sources.ProviderSkiffOS, Role: os_sources.OutputRoleInitramfsInputs, CanSupplyBoardAdapter: true, UnixFSRootRef: "ref-initrd", ManifestDigest: "dig-initrd", Trust: boardTrust, SandboxIsolated: true},
		})
		if !errors.Is(hErr, os_sources.ErrMissingS4FS) {
			t.Fatalf("stock Debian kernel without s4fs: got %v, want ErrMissingS4FS", hErr)
		}

		// Extract real staged vmlinuz straight from Space UnixFS for QEMU boot proof.
		kRef, rErr := block.UnmarshalBlockRefB58(kOut.UnixFSRootRef)
		if rErr != nil {
			t.Fatal(rErr)
		}
		vmlinuzPath := "boot/vmlinuz-" + kOut.KernelRelease
		vmlinuzBytes, rErr := os_sources.ReadUnixFSFileBounded(ctx, tb.WorldState, kRef, vmlinuzPath, 64<<20)
		if rErr != nil || len(vmlinuzBytes) == 0 {
			t.Fatalf("read staged Debian %s from Space UnixFS: err=%v len=%d", vmlinuzPath, rErr, len(vmlinuzBytes))
		}
		debKernelPath = filepath.Join(t.TempDir(), "debian-vmlinuz")
		if err := os.WriteFile(debKernelPath, vmlinuzBytes, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 3. Export staged Debian base_root directly from Space UnixFS and boot in isolated QEMU.
	debInitScript := "#!/bin/busybox sh\n" +
		"set -eu\n" +
		"/bin/busybox mount -t proc proc /proc\n" +
		"echo \"SPACEWAVE_DISTRO_UNAME=$(/bin/busybox uname -r)\"\n" +
		"echo \"SPACEWAVE_DEBIAN_VERSION=$(/bin/busybox cat /etc/debian_version)\"\n" +
		"DASH_OK=$(/bin/dash -c 'echo dash_dynamic_ok')\n" +
		"echo \"SPACEWAVE_DASH=$DASH_OK\"\n" +
		"DPKG_COUNT=$(/bin/busybox grep -c '^Status: install ok installed$' /var/lib/dpkg/status)\n" +
		"echo \"SPACEWAVE_DPKG_COUNT=$DPKG_COUNT\"\n" +
		"echo \"SPACEWAVE_DISTRO_BOOT_OK=debian\"\n" +
		"echo o > /proc/sysrq-trigger\n"
	initrdPath := exportUnixFSToInitramfsCPIO(t, ctx, tb.WorldState, baseOut, debInitScript)
	if env.boardKernel != "" {
		bootQEMUAndAssertMarkers(t, ctx, "debian-board-kernel", env.boardKernel, initrdPath, []string{
			"SPACEWAVE_DEBIAN_VERSION=12.",
			"SPACEWAVE_DASH=dash_dynamic_ok",
			"SPACEWAVE_DISTRO_BOOT_OK=debian",
		})
	}
	if debKernelPath != "" {
		bootQEMUAndAssertMarkers(t, ctx, "debian-staged-kernel", debKernelPath, initrdPath, []string{
			"SPACEWAVE_DISTRO_UNAME=6.1.0-",
			"SPACEWAVE_DEBIAN_VERSION=12.",
			"SPACEWAVE_DASH=dash_dynamic_ok",
			"SPACEWAVE_DISTRO_BOOT_OK=debian",
		})
	}
}

// TestRealOfficialArchCoreStageAndBootLinux proves independent real official
// Arch Linux core.db resolution (with versioned soname %PROVIDES% and per-pkg
// OpenPGP %PGPSIG%/.sig gpgv verification), Forge Bubblewrap staging into
// Space UnixFS (skiffos 01ma72avpxsrv258dne8q9nbqb), and isolated QEMU boot.
func TestRealOfficialArchCoreStageAndBootLinux(t *testing.T) {
	// Load official Arch Linux core.db, archlinux.gpg keyring, and signed packages.
	env := requireAcceptanceEnv(t)
	archDir := filepath.Join(env.rootDir, "arch")
	coreDB := readRequiredFile(t, filepath.Join(archDir, "core.db"))
	keyring := readRequiredFile(t, filepath.Join(archDir, "archlinux.gpg"))
	pkgBlobs := loadArtifactDir(t, filepath.Join(archDir, "pkgs"), ".pkg.tar.zst", ".pkg.tar.gz")
	pkgSigsRaw := loadArtifactDir(t, filepath.Join(archDir, "pkgs"), ".pkg.tar.zst.sig", ".pkg.tar.gz.sig")
	pkgSigs := make(map[string][]byte, len(pkgSigsRaw))
	for k, v := range pkgSigsRaw {
		pkgSigs[strings.TrimSuffix(k, ".sig")] = v
	}
	if len(pkgBlobs) == 0 {
		t.Fatalf("no official Arch packages found under %s", filepath.Join(archDir, "pkgs"))
	}

	// Start isolated Forge Cluster + Worker + Linux Bubblewrap with xz toolroot.
	ctx := t.Context()
	baseDir, toolRoot := buildDisposableToolRootWithXZ(t)
	guard := os_sources.NewTrustedToolRootGuard(baseDir)
	tb, execRunner := newRealBwrapForgeExecutor(t, guard)
	archProv := os_sources_arch.NewProvider()
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderArch, os_sources.ProviderSkiffOS)
	dbSum := sha256.Sum256(coreDB)

	// Fail closed when unsigned core.db is supplied without AllowUnsignedSyncDBWithSignedPackages.
	strictCfg := &os_sources_arch.ResolveConfig{
		Snapshot: os_sources.RepoSnapshotPin{
			Name:    "arch-core-official",
			URI:     "https://geo.mirror.pkgbuild.com/core/os/x86_64",
			Suite:   "core",
			Keyring: []os_sources.KeyringPin{{Format: "openpgp", KeyID: "archlinux-keyring", PublicKey: keyring}},
		},
		SyncDBRaw:         coreDB,
		RequestedPackages: []string{"bash"},
	}
	if _, err := archProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: strictCfg,
	}); !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("unsigned Arch core.db without flag: got %v, want ErrUntrustedSignature", err)
	}

	// Resolve official Arch bash closure exercising libreadline.so=8-64 and libncursesw.so=6-64.
	rcfg := *strictCfg
	rcfg.AllowUnsignedSyncDBWithSignedPackages = true
	rcfg.SyncDBSHA256 = hex.EncodeToString(dbSum[:])
	plan, err := archProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot},
		Now:          time.Unix(1700000000, 0).UTC(),
		Config:       &rcfg,
	})
	if err != nil {
		t.Fatalf("real Arch core.db Resolve failed: %v", err)
	}
	if len(plan.Packages) < 8 || !plan.Trust.Verified || plan.Trust.ReleaseAuthorized {
		t.Fatalf("unexpected real Arch plan: pkgs=%d trust=%+v", len(plan.Packages), plan.Trust)
	}
	t.Logf("Arch core.db resolved %d official signed packages (scheme=%s, planDigest=%s)", len(plan.Packages), plan.Trust.Scheme, plan.PlanDigest[:16])

	// Fail closed on wrong target architecture (arm64 against x86_64 core.db).
	armProfile := *profile
	armProfile.Arch = os_sources.ArchARM64
	if _, err := archProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: &armProfile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: &rcfg,
	}); !errors.Is(err, os_sources.ErrArchMismatch) {
		t.Fatalf("wrong arch on Arch x86_64 core.db: got %v, want ErrArchMismatch", err)
	}

	// Stage official Arch packages twice via real Forge Bubblewrap verifying OpenPGP sigs.
	stageCtx := &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, SpaceID: env.spaceID,
		Profile: profile, SandboxRunner: execRunner,
		Now: time.Unix(1700000000, 0).UTC(),
		Config: &os_sources_arch.StageConfig{
			PackageBlobs: pkgBlobs,
			PackageSigs:  pkgSigs,
			ToolRoot:     toolRoot,
		},
	}
	outs1, err := archProv.StagePlan(ctx, plan, stageCtx)
	if err != nil || len(outs1) != 1 {
		t.Fatalf("real Arch Forge bwrap StagePlan #1 failed: err=%v outs=%d", err, len(outs1))
	}
	outs2, err := archProv.StagePlan(ctx, plan, stageCtx)
	if err != nil || len(outs2) != 1 {
		t.Fatalf("real Arch Forge bwrap StagePlan #2 failed: err=%v outs=%d", err, len(outs2))
	}
	archOut := outs1[0]
	if archOut.ManifestDigest != outs2[0].ManifestDigest || archOut.UnixFSRootRef != outs2[0].UnixFSRootRef {
		t.Fatalf("real Arch reproducibility mismatch: dig1=%s dig2=%s", archOut.ManifestDigest, outs2[0].ManifestDigest)
	}
	if archOut.DetectedArch != os_sources.ArchAMD64 || archOut.DetectedABI != os_sources.ABIGlibc || !archOut.Reconciliation.PackageDBVerified {
		t.Fatalf("unexpected real Arch staged metadata: arch=%s abi=%s reconcile=%+v", archOut.DetectedArch, archOut.DetectedABI, archOut.Reconciliation)
	}
	assertUnixFSPathPresence(t, ctx, tb.WorldState, archOut.UnixFSRootRef,
		[]string{"usr/bin/bash", "usr/lib/os-release"},
		nil,
	)
	t.Logf("Arch base_root staged reproducibly: files=%d bytes=%d rootRef=%s", archOut.FileCount, archOut.TotalBytes, archOut.UnixFSRootRef)

	// Fail closed on a tampered Arch package signature.
	badSigs := make(map[string][]byte, len(pkgSigs))
	for k, v := range pkgSigs {
		badSigs[k] = v
	}
	firstPkg := plan.Packages[0]
	tamperedSig := append([]byte(nil), pkgSigs[firstPkg.Filename]...)
	if len(tamperedSig) > 0 {
		tamperedSig[len(tamperedSig)-1] ^= 0xff
		badSigs[firstPkg.Filename] = tamperedSig
		badSigs[firstPkg.Name] = tamperedSig
		if _, err := archProv.StagePlan(ctx, plan, &os_sources.StageContext{
			Engine: tb.Engine, WorldState: tb.WorldState, SpaceID: env.spaceID,
			Profile: profile, SandboxRunner: execRunner,
			Config: &os_sources_arch.StageConfig{PackageBlobs: pkgBlobs, PackageSigs: badSigs, ToolRoot: toolRoot},
		}); !errors.Is(err, os_sources.ErrUntrustedSignature) {
			t.Fatalf("tampered Arch .sig: got %v, want ErrUntrustedSignature", err)
		}
	}

	// Export staged Arch base_root directly from Space UnixFS and boot in isolated QEMU.
	if env.boardKernel != "" {
		archInitScript := "#!/usr/bin/bash\n" +
			"set -e\n" +
			"echo \"SPACEWAVE_ARCH_BASH=$BASH_VERSION\"\n" +
			"while IFS= read -r line; do echo \"OSREL:$line\"; done < /usr/lib/os-release\n" +
			"PACMAN_DBS=0\n" +
			"for d in /var/lib/pacman/local/*/desc; do [ -f \"$d\" ] && PACMAN_DBS=$((PACMAN_DBS+1)); done\n" +
			"echo \"SPACEWAVE_PACMAN_DBS=$PACMAN_DBS\"\n" +
			"echo \"SPACEWAVE_DISTRO_BOOT_OK=arch\"\n" +
			"exit 0\n"
		initrdPath := exportUnixFSToInitramfsCPIO(t, ctx, tb.WorldState, archOut, archInitScript)
		bootQEMUAndAssertMarkers(t, ctx, "arch-board-kernel", env.boardKernel, initrdPath, []string{
			"SPACEWAVE_ARCH_BASH=5.",
			"OSREL:ID=arch",
			"SPACEWAVE_DISTRO_BOOT_OK=arch",
		})
	}
}

// TestRealOfficialGentooBinhostStageAndBootLinux proves independent real
// official Gentoo 23.0 binhost resolution (Packages.gz, BLAKE2B+SHA512, header
// CHOST inheritance, multi-instance BUILD_ID selection, GLEP 78 internal
// OpenPGP Manifest + .sig gpgv verification), Forge Bubblewrap staging into
// Space UnixFS (skiffos 01ma72avpxsrv258dne8q9nbqb), and isolated QEMU boot.
func TestRealOfficialGentooBinhostStageAndBootLinux(t *testing.T) {
	// Load official Gentoo 23.0 binhost Packages.gz, service-keys.gpg, and .gpkg.tar files.
	env := requireAcceptanceEnv(t)
	gDir := filepath.Join(env.rootDir, "gentoo")
	packagesGz := readRequiredFile(t, filepath.Join(gDir, "Packages.gz"))
	keyring := readRequiredFile(t, filepath.Join(gDir, "service-keys.gpg"))
	gpkgBlobs := loadArtifactDir(t, filepath.Join(gDir, "pkgs"), ".gpkg.tar")
	if len(gpkgBlobs) == 0 {
		t.Fatalf("no official Gentoo .gpkg.tar archives found under %s", filepath.Join(gDir, "pkgs"))
	}

	// Start isolated Forge Cluster + Worker + Linux Bubblewrap with xz toolroot.
	ctx := t.Context()
	baseDir, toolRoot := buildDisposableToolRootWithXZ(t)
	guard := os_sources.NewTrustedToolRootGuard(baseDir)
	tb, execRunner := newRealBwrapForgeExecutor(t, guard)
	gProv := os_sources_gentoo.NewProvider()
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderGentoo, os_sources.ProviderSkiffOS)
	idxSum := sha256.Sum256(packagesGz)

	// Fail closed when unsigned Packages.gz is supplied without VerifyGPKGSignatures.
	strictCfg := &os_sources_gentoo.ResolveConfig{
		Snapshot: os_sources.RepoSnapshotPin{
			Name:    "gentoo-23.0-binhost-official",
			URI:     "https://distfiles.gentoo.org/releases/amd64/binpackages/23.0/x86-64",
			Suite:   "23.0/x86-64",
			Keyring: []os_sources.KeyringPin{{Format: "openpgp", KeyID: "gentoo-service-keys", PublicKey: keyring}},
		},
		ProfilePath:      "default/linux/amd64/23.0",
		CHOST:            "x86_64-pc-linux-gnu",
		USEFlags:         []string{"abi_x86_64", "amd64", "elibc_glibc", "kernel_linux", "nls", "multiarch", "ssp", "cet", "static-libs"},
		PackagesIndexRaw: packagesGz,
		RequestedAtoms:   []string{"app-shells/dash", "sys-apps/baselayout"},
	}
	if _, err := gProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: strictCfg,
	}); !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("unsigned Gentoo Packages.gz without VerifyGPKGSignatures: got %v, want ErrUntrustedSignature", err)
	}

	// Resolve official Gentoo 23.0 base root exercising BLAKE2B/SHA512 and BUILD_ID selection.
	rcfg := *strictCfg
	rcfg.VerifyGPKGSignatures = true
	rcfg.PackagesIndexSHA256 = hex.EncodeToString(idxSum[:])
	plan, err := gProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot},
		Now:          time.Unix(1700000000, 0).UTC(),
		Config:       &rcfg,
	})
	if err != nil {
		t.Fatalf("real Gentoo 23.0 Packages.gz Resolve failed: %v", err)
	}
	if len(plan.Packages) < 4 || !plan.Trust.Verified || plan.Trust.ReleaseAuthorized {
		t.Fatalf("unexpected real Gentoo plan: pkgs=%d trust=%+v", len(plan.Packages), plan.Trust)
	}
	t.Logf("Gentoo 23.0 resolved %d official GLEP 78 packages (scheme=%s, planDigest=%s)", len(plan.Packages), plan.Trust.Scheme, plan.PlanDigest[:16])

	// Fail closed on musl CHOST for a glibc profile.
	muslCfg := rcfg
	muslCfg.CHOST = "x86_64-pc-linux-musl"
	if _, err := gProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: &muslCfg,
	}); !errors.Is(err, os_sources.ErrABIMismatch) {
		t.Fatalf("musl CHOST for glibc profile: got %v, want ErrABIMismatch", err)
	}

	// Stage official Gentoo .gpkg.tar archives twice via real Forge Bubblewrap verifying GLEP 78 sigs.
	stageCtx := &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, SpaceID: env.spaceID,
		Profile: profile, SandboxRunner: execRunner,
		Now:    time.Unix(1700000000, 0).UTC(),
		Config: &os_sources_gentoo.StageConfig{PackageBlobs: gpkgBlobs, ToolRoot: toolRoot},
	}
	outs1, err := gProv.StagePlan(ctx, plan, stageCtx)
	if err != nil || len(outs1) != 1 {
		t.Fatalf("real Gentoo Forge bwrap StagePlan #1 failed: err=%v outs=%d", err, len(outs1))
	}
	outs2, err := gProv.StagePlan(ctx, plan, stageCtx)
	if err != nil || len(outs2) != 1 {
		t.Fatalf("real Gentoo Forge bwrap StagePlan #2 failed: err=%v outs=%d", err, len(outs2))
	}
	gOut := outs1[0]
	if gOut.ManifestDigest != outs2[0].ManifestDigest || gOut.UnixFSRootRef != outs2[0].UnixFSRootRef {
		t.Fatalf("real Gentoo reproducibility mismatch: dig1=%s dig2=%s", gOut.ManifestDigest, outs2[0].ManifestDigest)
	}
	if gOut.DetectedArch != os_sources.ArchAMD64 || gOut.DetectedABI != os_sources.ABIGlibc || !gOut.Reconciliation.PackageDBVerified {
		t.Fatalf("unexpected real Gentoo staged metadata: arch=%s abi=%s reconcile=%+v", gOut.DetectedArch, gOut.DetectedABI, gOut.Reconciliation)
	}
	assertUnixFSPathPresence(t, ctx, tb.WorldState, gOut.UnixFSRootRef,
		[]string{"etc/gentoo-release"},
		nil,
	)
	t.Logf("Gentoo 23.0 base_root staged reproducibly: files=%d bytes=%d rootRef=%s", gOut.FileCount, gOut.TotalBytes, gOut.UnixFSRootRef)

	// Fail closed on a tampered official .gpkg.tar archive.
	tampered := make(map[string][]byte, len(gpkgBlobs))
	for k, v := range gpkgBlobs {
		tampered[k] = v
	}
	firstPkg := plan.Packages[0]
	orig := gpkgBlobs[path.Base(firstPkg.Filename)]
	bad := append([]byte(nil), orig...)
	bad[len(bad)/2] ^= 0xff
	tampered[firstPkg.Filename] = bad
	tampered[path.Base(firstPkg.Filename)] = bad
	if _, err := gProv.StagePlan(ctx, plan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, SpaceID: env.spaceID,
		Profile: profile, SandboxRunner: execRunner,
		Config: &os_sources_gentoo.StageConfig{PackageBlobs: tampered, ToolRoot: toolRoot},
	}); !errors.Is(err, os_sources.ErrDigestMismatch) && !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("tampered official .gpkg.tar: got %v, want ErrDigestMismatch or ErrUntrustedSignature", err)
	}

	// Export staged Gentoo base_root directly from Space UnixFS and boot in isolated QEMU.
	if env.boardKernel != "" {
		gentooInitScript := "#!/bin/dash\n" +
			"set -e\n" +
			"read -r GRELEASE < /etc/gentoo-release\n" +
			"echo \"SPACEWAVE_GENTOO_RELEASE=$GRELEASE\"\n" +
			"VDB_COUNT=0\n" +
			"for d in /var/db/pkg/*/*/CHOST; do [ -f \"$d\" ] && VDB_COUNT=$((VDB_COUNT+1)); done\n" +
			"echo \"SPACEWAVE_GENTOO_VDB=$VDB_COUNT\"\n" +
			"echo \"SPACEWAVE_DISTRO_BOOT_OK=gentoo\"\n" +
			"exit 0\n"
		initrdPath := exportUnixFSToInitramfsCPIO(t, ctx, tb.WorldState, gOut, gentooInitScript)
		bootQEMUAndAssertMarkers(t, ctx, "gentoo-board-kernel", env.boardKernel, initrdPath, []string{
			"SPACEWAVE_GENTOO_RELEASE=Gentoo",
			"SPACEWAVE_DISTRO_BOOT_OK=gentoo",
		})
	}
}

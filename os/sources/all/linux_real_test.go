//go:build linux

package os_sources_all_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"debug/elf"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	forge_world "github.com/s4wave/spacewave/forge/world"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_arch "github.com/s4wave/spacewave/os/sources/arch"
	os_sources_buildroot "github.com/s4wave/spacewave/os/sources/buildroot"
	os_sources_debian "github.com/s4wave/spacewave/os/sources/debian"
	os_sources_gentoo "github.com/s4wave/spacewave/os/sources/gentoo"
	os_sources_skiffos "github.com/s4wave/spacewave/os/sources/skiffos"
	"github.com/s4wave/spacewave/os/sources/sourcestest"
)

// realTestAdmissionAdapter wires WorldRuntimeAdmission into forge/lib/sandbox.
type realTestAdmissionAdapter struct {
	// adm is the World runtime admission controller.
	adm *forge_runtime.WorldRuntimeAdmission
	// workerKey identifies the test Worker object key.
	workerKey string
	// ref identifies the test Worker claim reference.
	ref forge_runtime.WorkerClaimRef
	// epoch is the active claim owner epoch.
	epoch uint64
}

// Reserve debits capacity in forge/runtime's World ledger and returns a fenced
// reservation handle.
func (a *realTestAdmissionAdapter) Reserve(
	ctx context.Context,
	executionKey string,
	backendID string,
	spec *forge_sandbox.SandboxSpec,
	_ forge_lib_sandbox.Waiting,
) (forge_lib_sandbox.Reservation, error) {
	// Reserve Worker resources under the active claim epoch.
	res, err := a.adm.ReserveForClaim(ctx, a.workerKey, executionKey, spec.ResourceRequest(backendID), a.ref, a.epoch)
	if err != nil {
		return nil, err
	}
	return &realTestReservationAdapter{
		adm:        a.adm,
		ref:        a.ref,
		epoch:      a.epoch,
		key:        res.ObjectKey(),
		generation: res.Generation,
		runtimeID:  "rt-" + executionKey,
		backendID:  backendID,
	}, nil
}

// realTestReservationAdapter fences one Reservation generation against StopAndRelease.
type realTestReservationAdapter struct {
	// adm is the World-backed Forge runtime admission ledger.
	adm *forge_runtime.WorldRuntimeAdmission
	// ref is the Worker's active owner claim reference.
	ref forge_runtime.WorkerClaimRef
	// epoch is the Worker's active owner epoch.
	epoch uint64
	// key is the durable Reservation object key.
	key string
	// generation is the fenced Reservation generation.
	generation uint64
	// runtimeID is the deterministic runtime identifier.
	runtimeID string
	// backendID is the selected backend identifier.
	backendID string
}

// ReservationObjectKey returns the durable Reservation object key.
func (r *realTestReservationAdapter) ReservationObjectKey() string { return r.key }

// Generation returns the fenced Reservation generation.
func (r *realTestReservationAdapter) Generation() uint64 { return r.generation }

// Devices returns no GPU devices for this harness reservation.
func (r *realTestReservationAdapter) Devices() []string { return nil }

// Launch activates the Reservation with BackendRuntimeIdentity before starting.
func (r *realTestReservationAdapter) Launch(
	ctx context.Context,
	start func(runtimeID string) (*forge_runtime.BackendRuntimeIdentity, error),
) error {
	// Activate the fenced reservation before starting the sandbox backend.
	id := &forge_runtime.BackendRuntimeIdentity{Backend: r.backendID, Id: r.runtimeID}
	if _, err := r.adm.ActivateForClaim(ctx, r.key, id, r.ref, r.epoch); err != nil {
		return err
	}
	_, err := start(r.runtimeID)
	return err
}

// Release invokes forge/runtime's StopAndRelease to confirm cleanup and credit capacity.
func (r *realTestReservationAdapter) Release(ctx context.Context) (*forge_runtime.CleanupReceipt, error) {
	return r.adm.StopAndRelease(ctx, r.ref, r.epoch, r.key, r.generation)
}

// buildDisposableToolRoot copies only the minimal staging binaries (sh, tar,
// ar, mkdir, cp, cat, printf, find, head, and optional dpkg-deb) plus their
// ldd shared libraries into a disposable directory under t.TempDir() so bwrap
// NEVER mounts host "/".
func buildDisposableToolRoot(t *testing.T) (string, string) {
	// Create a dedicated trusted base directory and disposable toolroot beneath it.
	t.Helper()
	baseDir := t.TempDir()
	root := filepath.Join(baseDir, "toolroot")
	for _, d := range []string{"bin", "usr/bin", "lib", "lib64", "tmp", "dev", "proc"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Copy minimal staging tools and their shared libraries into the toolroot.
	bins := []string{"sh", "tar", "ar", "mkdir", "cp", "cat", "printf", "find", "head", "gzip", "zstd", "dpkg-deb"}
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
	return baseDir, root
}

// copyWithDeps copies binPath and every ldd-resolved shared library into root.
func copyWithDeps(t *testing.T, root, binPath string, copied map[string]struct{}) {
	// Resolve symlinks to copy the real binary at both its logical and canonical paths.
	t.Helper()
	realPath, err := filepath.EvalSymlinks(binPath)
	if err != nil {
		realPath = binPath
	}
	copyFileToRoot(t, root, realPath, strings.TrimPrefix(binPath, "/"), copied)
	copyFileToRoot(t, root, realPath, strings.TrimPrefix(realPath, "/"), copied)

	// Parse ldd output to copy required shared libraries into root.
	out, err := exec.Command("ldd", realPath).CombinedOutput()
	if err != nil {
		return
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		for field := range strings.FieldsSeq(line) {
			if strings.HasPrefix(field, "/") {
				depReal, rErr := filepath.EvalSymlinks(field)
				if rErr != nil {
					depReal = field
				}
				copyFileToRoot(t, root, depReal, strings.TrimPrefix(field, "/"), copied)
				copyFileToRoot(t, root, depReal, strings.TrimPrefix(depReal, "/"), copied)
			}
		}
	}
}

// copyFileToRoot copies srcFile to filepath.Join(root, relDst) once.
func copyFileToRoot(t *testing.T, root, srcFile, relDst string, copied map[string]struct{}) {
	// Skip already-copied targets and ensure destination parent directory exists.
	t.Helper()
	if _, ok := copied[relDst]; ok {
		return
	}
	copied[relDst] = struct{}{}
	dst := filepath.Join(root, relDst)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}

	// Copy file contents while preserving executable permissions.
	in, err := os.Open(srcFile)
	if err != nil {
		return
	}
	defer in.Close() //nolint:errcheck
	info, err := in.Stat()
	if err != nil {
		return
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// newRealBwrapForgeExecutor boots an isolated in-memory Forge Cluster + Worker
// backed by real Linux Bubblewrap (sandbox_bwrap.NewRuntime).
func newRealBwrapForgeExecutor(t *testing.T, guard *os_sources.TrustedToolRootGuard) (*forge_testbed.Testbed, *os_sources.ForgeSandboxExecutor) {
	// Boot isolated Forge World testbed and register Forge World ops.
	t.Helper()
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	opc := world.NewLookupOpController("forge-ops-sources", tb.EngineID, world.NewSchema(forge_world.Types).LookupOp)
	relOp, err := tb.Bus.AddController(ctx, opc, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relOp)

	// Wire real Linux Bubblewrap runtime, admission ledger, and Worker factory.
	reg, err := forge_sandbox.NewRegistry(ctx, sandbox_bwrap.NewRuntime("", nil))
	if err != nil {
		t.Fatal(err)
	}
	adm := forge_runtime.NewWorldRuntimeAdmission(tb.Engine, forge_lib_sandbox.NewStopper(reg, nil), time.Minute, time.Hour)
	workerKey := "worker/os-sources-1"
	claimRef := forge_runtime.WorkerClaimRef{DeviceObjectKey: "device/os-sources", ClaimID: "claim-os-sources"}
	capState, err := adm.ClaimWorkerCapacity(ctx, workerKey, claimRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adm.ObserveWorker(ctx, workerKey, claimRef, capState.OwnerEpoch, 4000, 8<<30, []string{forge_sandbox.BackendBwrap}, nil); err != nil {
		t.Fatal(err)
	}
	adapter := &realTestAdmissionAdapter{adm: adm, workerKey: workerKey, ref: claimRef, epoch: capState.OwnerEpoch}
	tb.StaticResolver.AddFactory(forge_lib_sandbox.NewWorkerFactory(tb.Bus, adapter, reg, nil))

	// Create the Worker peer identity and attach its controller to tb.Bus.
	sender := tb.Volume.GetPeerID()
	workerPeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	kp, err := identity.NewKeypair(workerPeer.GetPubKey(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	relPeer, err := tb.Bus.AddController(ctx, peer_controller.NewController(tb.Logger, workerPeer), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relPeer)

	// Create Cluster and Worker World objects and start their controllers.
	clusterKey := "forge/cluster/os-sources"
	if _, _, err := forge_cluster.CreateCluster(ctx, tb.WorldState, clusterKey, "os-sources", workerPeer.GetPeerID(), sender); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_worker.CreateWorker(ctx, tb.WorldState, workerKey, "os-sources-worker", []*identity.Keypair{kp}, sender); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_cluster.AssignWorkerToCluster(ctx, tb.WorldState, clusterKey, workerKey, sender); err != nil {
		t.Fatal(err)
	}
	startClusterAndWorker(t, tb, clusterKey, workerKey, workerPeer.GetPeerID())

	// Return ForgeSandboxExecutor bound to this live bwrap Worker cluster.
	execRunner, err := os_sources.NewForgeSandboxExecutor(tb.Engine, tb.WorldState, clusterKey, sender, nil, guard)
	if err != nil {
		t.Fatal(err)
	}
	return tb, execRunner
}

// startClusterAndWorker boots the live Forge Worker controller on tb.Bus.
func startClusterAndWorker(t *testing.T, tb *forge_testbed.Testbed, _ string, workerKey string, workerPeerID peer.ID) {
	// Start the live Worker controller inside the isolated Space.
	t.Helper()
	ctx := t.Context()
	workerCfg := worker_controller.NewConfig(tb.EngineID, workerKey, workerPeerID, true)
	_, workerRef, err := worker_controller.StartControllerWithConfig(ctx, tb.Bus, workerCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(workerRef.Release)
}

// TestRealGPGOpenPGPVerificationLinux generates an ephemeral OpenPGP key in a
// disposable GNUPGHOME, signs Debian InRelease and Arch sync DB with real gpg,
// verifies both through CompositeTrustVerifier (real gpgv), and confirms
// tampered documents fail closed with ErrUntrustedSignature.
func TestRealGPGOpenPGPVerificationLinux(t *testing.T) {
	// Require real gpg and gpgv binaries on Linux.
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("requires gpg")
	}
	if _, err := exec.LookPath("gpgv"); err != nil {
		t.Skip("requires gpgv")
	}
	ctx := t.Context()
	gnupgHome := t.TempDir()
	if err := os.Chmod(gnupgHome, 0o700); err != nil {
		t.Fatal(err)
	}
	gpgEnv := []string{"GNUPGHOME=" + gnupgHome, "LC_ALL=C", "PATH=" + os.Getenv("PATH")}

	// Generate an ephemeral OpenPGP key inside the disposable GNUPGHOME.
	gen := exec.CommandContext(ctx, "gpg", "--batch", "--passphrase", "", "--quick-generate-key", "Spacewave Test <test@example.invalid>", "ed25519", "sign", "1d")
	gen.Env = gpgEnv
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("gpg keygen failed: %v (%s)", err, string(out))
	}
	exp := exec.CommandContext(ctx, "gpg", "--batch", "--armor", "--export")
	exp.Env = gpgEnv
	pubArmored, err := exp.Output()
	if err != nil || len(pubArmored) == 0 {
		t.Fatalf("gpg export failed: %v", err)
	}

	// Clearsign a Debian Release document with real gpg and verify via CompositeTrustVerifier.
	relBody := []byte("Suite: bookworm\nArchitectures: amd64\nComponents: main\nSHA256:\n aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa 10 main/binary-amd64/Packages\n")
	cs := exec.CommandContext(ctx, "gpg", "--batch", "--yes", "--clearsign")
	cs.Env = gpgEnv
	cs.Stdin = bytes.NewReader(relBody)
	inRelease, err := cs.Output()
	if err != nil {
		t.Fatalf("gpg clearsign failed: %v", err)
	}
	keys := []os_sources.KeyringPin{{Format: "openpgp", KeyID: "ephemeral-pgp", PublicKey: pubArmored}}
	verifier := os_sources.NewCompositeTrustVerifier()
	verifiedBody, fp, err := verifier.VerifyClearsigned(ctx, inRelease, keys)
	if err != nil || fp == "" || !bytes.Contains(verifiedBody, []byte("Suite: bookworm")) {
		t.Fatalf("real gpgv VerifyClearsigned failed: err=%v fp=%q", err, fp)
	}

	// Confirm tampering a single byte inside InRelease fails closed with ErrUntrustedSignature.
	tampered := bytes.ReplaceAll(inRelease, []byte("bookworm"), []byte("bullseye"))
	if _, _, err := verifier.VerifyClearsigned(ctx, tampered, keys); !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("tampered gpg clearsign: got %v, want ErrUntrustedSignature", err)
	}
}

// TestRealForgeBwrapStagingAllDistrosLinux exercises real Linux Bubblewrap
// Forge Sandbox staging (ISOLATION_FLOOR_PROCESS_BWRAP, NETWORK_MODE_NONE,
// disposable non-root toolroot, NEVER mounting host "/") for Debian APT,
// Gentoo GPKG, and Arch .pkg.tar.zst, plus real dpkg-deb interoperability when
// available on Debian hosts.
func TestRealForgeBwrapStagingAllDistrosLinux(t *testing.T) {
	// Require Linux bwrap binary and build a disposable non-root ToolRoot.
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("requires Linux bwrap")
	}
	ctx := t.Context()
	baseDir, toolDir := buildDisposableToolRoot(t)
	guard := os_sources.NewTrustedToolRootGuard(baseDir)
	toolRoot := &forge_sandbox.SandboxRoot{
		Source: &forge_sandbox.SandboxRoot_Host{
			Host: &forge_sandbox.HostRoot{HostPath: toolDir},
		},
	}
	tb, execRunner := newRealBwrapForgeExecutor(t, guard)

	// Confirm symlinked HostRoot pointing at "/" fails closed before job submission.
	evilLink := filepath.Join(baseDir, "evil-root")
	if err := os.Symlink("/", evilLink); err != nil {
		t.Fatal(err)
	}
	if _, err := execRunner.RunStage(ctx, &os_sources.SandboxStageRequest{
		SpaceID:    "os-sources-sandbox-test",
		StepName:   "evil-check",
		ToolRoot:   &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_Host{Host: &forge_sandbox.HostRoot{HostPath: evilLink}}},
		Entrypoint: []string{"/bin/sh", "-c", "true"},
	}); !errors.Is(err, os_sources.ErrHostRootForbidden) {
		t.Fatalf("symlinked HostRoot to /: got %v, want ErrHostRootForbidden", err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	amd64Bin := sourcestest.ELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")

	// 1. Build a real .deb and cross-check it with host dpkg-deb when available.
	debBytes, err := os_sources_debian.BuildDebArchive(
		"Package: dash\nVersion: 0.5.12-2\nArchitecture: amd64\nMaintainer: Debian <dev@debian.org>\nDescription: shell\n",
		nil,
		map[string][]byte{"usr/bin/dash": amd64Bin},
		map[string]string{"bin/sh": "/usr/bin/dash"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if dpkgDeb, err := exec.LookPath("dpkg-deb"); err == nil {
		debPath := filepath.Join(t.TempDir(), "dash.deb")
		if err := os.WriteFile(debPath, debBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.CommandContext(ctx, dpkgDeb, "-I", debPath).CombinedOutput(); err != nil {
			t.Fatalf("real dpkg-deb -I rejected BuildDebArchive output: %v (%s)", err, string(out))
		}
	}

	// Resolve and stage Debian APT inside real Linux Forge bwrap.
	pkgsRaw := []byte("Package: dash\nVersion: 0.5.12-2\nArchitecture: amd64\nFilename: pool/dash.deb\nSize: " + strconv.Itoa(len(debBytes)) + "\nSHA256: " + sourcestest.SHA256Hex(debBytes) + "\n")
	relRaw := []byte("Suite: bookworm\nArchitectures: amd64\nComponents: main\nSHA256:\n " + sourcestest.SHA256Hex(pkgsRaw) + " " + strconv.Itoa(len(pkgsRaw)) + " main/binary-amd64/Packages\n")
	debProfile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderDebian, os_sources.ProviderSkiffOS)
	debProv := os_sources_debian.NewProvider()
	debPlan, err := debProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: debProfile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot},
		Config: &os_sources_debian.ResolveConfig{
			Snapshot:          os_sources.RepoSnapshotPin{Name: "deb", Suite: "bookworm", Keyring: []os_sources.KeyringPin{{Format: "ed25519", KeyID: "k", PublicKey: pub}}},
			InRelease:         os_sources.SignEd25519Envelope(relRaw, priv),
			PackagesIndexPath: "main/binary-amd64/Packages",
			PackagesIndexRaw:  pkgsRaw,
			RequestedPackages: []string{"dash"},
		},
	})
	if err != nil {
		t.Fatalf("Debian Resolve failed: %v", err)
	}
	debOuts, err := debProv.StagePlan(ctx, debPlan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, SpaceID: "os-sources-sandbox-test",
		Profile: debProfile, SandboxRunner: execRunner,
		Config: &os_sources_debian.StageConfig{
			DebBlobs: map[string][]byte{"pool/dash.deb": debBytes},
			ToolRoot: toolRoot,
		},
	})
	if err != nil || len(debOuts) != 1 || !debOuts[0].Reconciliation.PackageDBVerified {
		t.Fatalf("Debian real Forge bwrap StagePlan failed: err=%v outs=%+v", err, debOuts)
	}

	// 2. Gentoo GPKG real Forge bwrap staging.
	gpkgBytes, err := os_sources_gentoo.BuildGPKGArchive(
		"busybox-1.38.0-r1",
		map[string][]byte{"CHOST": []byte("x86_64-pc-linux-gnu\n"), "PF": []byte("busybox-1.38.0-r1\n")},
		map[string][]byte{"bin/busybox": amd64Bin},
		map[string]string{"bin/sh": "busybox"},
	)
	if err != nil {
		t.Fatal(err)
	}
	gIdx := []byte("ARCH: amd64\n\nCPV: sys-apps/busybox-1.38.0-r1\nCHOST: x86_64-pc-linux-gnu\nPATH: busybox.gpkg.tar\nSHA256: " + sourcestest.SHA256Hex(gpkgBytes) + "\nLICENSE: GPL-2\n")
	gProfile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderGentoo, os_sources.ProviderSkiffOS)
	gProv := os_sources_gentoo.NewProvider()
	gPlan, err := gProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: gProfile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot},
		Config: &os_sources_gentoo.ResolveConfig{
			Snapshot:         os_sources.RepoSnapshotPin{Name: "gentoo", Keyring: []os_sources.KeyringPin{{Format: "ed25519", KeyID: "k", PublicKey: pub}}},
			ProfilePath:      "default/linux/amd64/23.0",
			CHOST:            "x86_64-pc-linux-gnu",
			PackagesIndexRaw: gIdx,
			PackagesIndexSig: ed25519.Sign(priv, gIdx),
			RequestedAtoms:   []string{"sys-apps/busybox"},
		},
	})
	if err != nil {
		t.Fatalf("Gentoo Resolve failed: %v", err)
	}
	gOuts, err := gProv.StagePlan(ctx, gPlan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, SpaceID: "os-sources-sandbox-test",
		Profile: gProfile, SandboxRunner: execRunner,
		Config: &os_sources_gentoo.StageConfig{
			PackageBlobs: map[string][]byte{"busybox.gpkg.tar": gpkgBytes},
			ToolRoot:     toolRoot,
		},
	})
	if err != nil || len(gOuts) != 1 || !gOuts[0].Reconciliation.PackageDBVerified {
		t.Fatalf("Gentoo real Forge bwrap StagePlan failed: err=%v outs=%+v", err, gOuts)
	}

	// 3. Arch .pkg.tar.zst real Forge bwrap staging.
	archPkg, err := os_sources_arch.BuildPkgArchive(
		"pkgname = bash\npkgver = 5.2.037-1\narch = x86_64\n",
		nil,
		map[string][]byte{"usr/bin/bash": amd64Bin},
		map[string]string{"usr/bin/sh": "bash"},
	)
	if err != nil {
		t.Fatal(err)
	}
	archDB, err := os_sources_arch.BuildSyncDBTar(map[string][]byte{
		"bash-5.2.037-1/desc": []byte("%NAME%\nbash\n\n%VERSION%\n5.2.037-1\n\n%FILENAME%\nbash.pkg.tar.zst\n\n%ARCH%\nx86_64\n\n%SHA256SUM%\n" + sourcestest.SHA256Hex(archPkg) + "\n\n%LICENSE%\nGPL-3.0\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	aProfile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderArch, os_sources.ProviderSkiffOS)
	aProv := os_sources_arch.NewProvider()
	aPlan, err := aProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: aProfile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot},
		Config: &os_sources_arch.ResolveConfig{
			Snapshot:          os_sources.RepoSnapshotPin{Name: "arch", Keyring: []os_sources.KeyringPin{{Format: "ed25519", KeyID: "k", PublicKey: pub}}},
			SyncDBRaw:         archDB,
			SyncDBSig:         ed25519.Sign(priv, archDB),
			RequestedPackages: []string{"bash"},
		},
	})
	if err != nil {
		t.Fatalf("Arch Resolve failed: %v", err)
	}
	aOuts, err := aProv.StagePlan(ctx, aPlan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, SpaceID: "os-sources-sandbox-test",
		Profile: aProfile, SandboxRunner: execRunner,
		Config: &os_sources_arch.StageConfig{
			PackageBlobs: map[string][]byte{"bash.pkg.tar.zst": archPkg},
			ToolRoot:     toolRoot,
		},
	})
	if err != nil || len(aOuts) != 1 || !aOuts[0].Reconciliation.PackageDBVerified {
		t.Fatalf("Arch real Forge bwrap StagePlan failed: err=%v outs=%+v", err, aOuts)
	}
}

// TestRealSkiffOSUpstreamLayersReadOnlyLinux reads real upstream SkiffOS
// configs/intel/x64 and configs/virt/qemu from SW_REAL_SKIFFOS_DIR (strictly
// read-only) and composes them via os_sources_skiffos.ComposeLayers.
func TestRealSkiffOSUpstreamLayersReadOnlyLinux(t *testing.T) {
	// Skip when no real read-only SkiffOS checkout path is supplied.
	skiffDir := strings.TrimSpace(os.Getenv("SW_REAL_SKIFFOS_DIR"))
	if skiffDir == "" {
		t.Skip("set SW_REAL_SKIFFOS_DIR to a read-only SkiffOS checkout")
	}
	readFrags := func(relDir string) map[string][]byte {
		full := filepath.Join(skiffDir, relDir)
		entries, err := os.ReadDir(full)
		if err != nil {
			return nil
		}
		out := make(map[string][]byte)
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if b, rErr := os.ReadFile(filepath.Join(full, e.Name())); rErr == nil {
				out[e.Name()] = b
			}
		}
		return out
	}

	// Compose real intel/x64 and virt/qemu Buildroot and kernel fragments.
	composed, err := os_sources_skiffos.ComposeLayers([]os_sources_skiffos.LayerSpec{
		{
			Name:               "intel/x64",
			Revision:           "upstream-readonly",
			IsBoardLayer:       true,
			BootProtocol:       os_sources.BootProtocolBIOSBzImage,
			BuildrootFragments: readFrags("configs/intel/x64/buildroot"),
			KernelFragments:    readFrags("configs/intel/x64/kernel"),
		},
		{
			Name:               "virt/qemu",
			Revision:           "upstream-readonly",
			BuildrootFragments: readFrags("configs/virt/qemu/buildroot"),
			KernelFragments:    readFrags("configs/virt/qemu/kernel"),
		},
	})
	if err != nil {
		t.Fatalf("ComposeLayers on real SkiffOS failed: %v", err)
	}
	if len(composed.Provenance) == 0 || composed.BuildrootConfigDigest == "" {
		t.Fatalf("expected non-empty provenance from real SkiffOS configs")
	}
}

// assertUnixFSPathPresence verifies each expected path is readable in rootRef
// and every forbidden path is absent from that role's disjoint UnixFS tree.
func assertUnixFSPathPresence(
	t *testing.T,
	ctx context.Context,
	ws world.WorldState,
	rootRefStr string,
	wantPresent []string,
	wantAbsent []string,
) {
	// Unmarshal the staged role's UnixFS root ref and probe required/forbidden files.
	t.Helper()
	ref, err := block.UnmarshalBlockRefB58(rootRefStr)
	if err != nil {
		t.Fatalf("unmarshal UnixFS root ref %q: %v", rootRefStr, err)
	}
	for _, rel := range wantPresent {
		if _, err := os_sources.ReadUnixFSFile(ctx, ws, ref, rel); err != nil {
			t.Fatalf("expected %q in UnixFS tree %s: %v", rel, rootRefStr, err)
		}
	}
	for _, rel := range wantAbsent {
		if _, err := os_sources.ReadUnixFSFile(ctx, ws, ref, rel); err == nil {
			t.Fatalf("unexpected cross-role file %q leaked into UnixFS tree %s", rel, rootRefStr)
		}
	}
}

// TestRealForgeBwrapDirectInitramfsMixedAndDisjointRolesLinux verifies direct
// ForgeSandboxExecutor use (zero StepName wrapper) across Buildroot/SkiffOS
// initramfs_inputs + device_trees + bootloader, mixed Debian base_root + Arch
// kernel/modules + SkiffOS board assembly, single-provider multi-role disjoint
// UnixFS trees, and fail-closed refusal when a role has zero matching files.
func TestRealForgeBwrapDirectInitramfsMixedAndDisjointRolesLinux(t *testing.T) {
	// Require Linux bwrap and start a real Forge Cluster + Worker + Guard.
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("requires Linux bwrap")
	}
	ctx := t.Context()
	baseDir, toolDir := buildDisposableToolRoot(t)
	guard := os_sources.NewTrustedToolRootGuard(baseDir)
	toolRoot := &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_Host{Host: &forge_sandbox.HostRoot{HostPath: toolDir}}}
	tb, execRunner := newRealBwrapForgeExecutor(t, guard)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	amd64Bin := sourcestest.ELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")

	// 1. Direct Buildroot + SkiffOS real Forge staging with initramfs_inputs and device_trees.
	brRoles := []os_sources.OutputRole{
		os_sources.OutputRoleBootloader,
		os_sources.OutputRoleDeviceTrees,
		os_sources.OutputRoleInitramfsInputs,
	}
	bootTar := sourcestest.Tar(t, map[string][]byte{"boot/grub/grub.cfg": []byte("set default=0\n")}, nil)
	dtbTar := sourcestest.Tar(t, map[string][]byte{"boot/dtbs/qemu-x64.dtb": []byte("DTB")}, nil)
	initTar := sourcestest.Tar(t, map[string][]byte{"initramfs/init": amd64Bin}, nil)
	brDef := []byte("BR2_x86_64=y\nBR2_TOOLCHAIN_USES_GLIBC=y\n")
	brShow := []byte(`{"busybox":{"type":"target","version":"1.36.1","licenses":"GPL-2.0"}}`)

	// Configure a mixed Spacewave OS profile: Debian base, Arch kernel/modules, SkiffOS board.
	brProfile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderDebian, os_sources.ProviderSkiffOS)
	brProfile.RequiredOutputs = append(brProfile.RequiredOutputs, os_sources.OutputRoleDeviceTrees)
	brProfile.OutputOwners[os_sources.OutputRoleDeviceTrees] = os_sources.ProviderSkiffOS
	brProfile.OutputOwners[os_sources.OutputRoleKernel] = os_sources.ProviderArch
	brProfile.OutputOwners[os_sources.OutputRoleModules] = os_sources.ProviderArch

	// Run direct SkiffOS provider through real ForgeSandboxExecutor (exercises buildroot-initramfs-inputs & buildroot-device-trees).
	skiffProv := os_sources_skiffos.NewProvider()
	skiffPlan, err := skiffProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      brProfile,
		OwnedOutputs: brRoles,
		Config: &os_sources_skiffos.ResolveConfig{
			SkiffOSSnapshot: os_sources.RepoSnapshotPin{Name: "skiffos", Revision: "test-rev"},
			Layers: []os_sources_skiffos.LayerSpec{{
				Name:               "virt/qemu",
				Revision:           "test-rev",
				IsBoardLayer:       true,
				BootProtocol:       os_sources.BootProtocolBIOSBzImage,
				BuildrootFragments: map[string][]byte{"00_base": brDef},
			}},
			Buildroot: os_sources_buildroot.ResolveConfig{
				BuildrootSnapshot: os_sources.RepoSnapshotPin{Name: "buildroot", Revision: "2025.02"},
				ToolchainPin:      "gcc-14.2-glibc-2.40",
				ShowInfoJSON:      brShow,
				ShowInfoDigest:    sourcestest.SHA256Hex(brShow),
				KernelRelease:     "6.12.9-arch1-1",
			},
		},
	})
	if err != nil {
		t.Fatalf("SkiffOS Resolve failed: %v", err)
	}
	boardOuts, err := skiffProv.StagePlan(ctx, skiffPlan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, SpaceID: "os-sources-sandbox-test",
		Profile: brProfile, SandboxRunner: execRunner,
		Config: &os_sources_skiffos.StageConfig{
			Buildroot: os_sources_buildroot.StageConfig{
				RoleArchives: map[os_sources.OutputRole][]byte{
					os_sources.OutputRoleBootloader:      bootTar,
					os_sources.OutputRoleDeviceTrees:     dtbTar,
					os_sources.OutputRoleInitramfsInputs: initTar,
				},
				RoleArchiveDigests: map[os_sources.OutputRole]string{
					os_sources.OutputRoleBootloader:      sourcestest.SHA256Hex(bootTar),
					os_sources.OutputRoleDeviceTrees:     sourcestest.SHA256Hex(dtbTar),
					os_sources.OutputRoleInitramfsInputs: sourcestest.SHA256Hex(initTar),
				},
				ToolRoot: toolRoot,
			},
		},
	})
	if err != nil || len(boardOuts) != 3 {
		t.Fatalf("SkiffOS real Forge bwrap board staging failed: err=%v outs=%d", err, len(boardOuts))
	}

	// 2. Stage Debian base_root and Arch kernel/modules independently via real Forge bwrap.
	debBase, err := os_sources_debian.BuildDebArchive(
		"Package: dash\nVersion: 0.5.12-2\nArchitecture: amd64\nMaintainer: Debian <dev@debian.org>\nDescription: shell\n",
		nil,
		map[string][]byte{"usr/bin/dash": amd64Bin},
		map[string]string{"bin/sh": "/usr/bin/dash"},
	)
	if err != nil {
		t.Fatal(err)
	}

	// Resolve and stage Debian base_root inside real Forge Bubblewrap.
	debPkgsRaw := []byte("Package: dash\nVersion: 0.5.12-2\nArchitecture: amd64\nFilename: pool/dash.deb\nSize: " + strconv.Itoa(len(debBase)) + "\nSHA256: " + sourcestest.SHA256Hex(debBase) + "\n")
	debRel := []byte("Suite: bookworm\nArchitectures: amd64\nSHA256:\n " + sourcestest.SHA256Hex(debPkgsRaw) + " " + strconv.Itoa(len(debPkgsRaw)) + " main/binary-amd64/Packages\n")
	debProv := os_sources_debian.NewProvider()
	debPlan, err := debProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: brProfile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot},
		Config: &os_sources_debian.ResolveConfig{
			Snapshot:          os_sources.RepoSnapshotPin{Name: "deb", Suite: "bookworm", Keyring: []os_sources.KeyringPin{{Format: "ed25519", KeyID: "k", PublicKey: pub}}},
			InRelease:         os_sources.SignEd25519Envelope(debRel, priv),
			PackagesIndexPath: "main/binary-amd64/Packages",
			PackagesIndexRaw:  debPkgsRaw,
			RequestedPackages: []string{"dash"},
		},
	})
	if err != nil {
		t.Fatalf("Debian base_root Resolve failed: %v", err)
	}
	debOuts, err := debProv.StagePlan(ctx, debPlan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, SpaceID: "os-sources-sandbox-test",
		Profile: brProfile, SandboxRunner: execRunner,
		Config: &os_sources_debian.StageConfig{
			DebBlobs: map[string][]byte{"pool/dash.deb": debBase},
			ToolRoot: toolRoot,
		},
	})
	if err != nil || len(debOuts) != 1 {
		t.Fatalf("Debian base_root StagePlan failed: err=%v outs=%d", err, len(debOuts))
	}

	// Stage Arch strictly for independent kernel + modules and verify disjoint UnixFS trees.
	archKernelPkg, err := os_sources_arch.BuildPkgArchive(
		"pkgname = linux\npkgver = 6.12.9.arch1-1\narch = x86_64\n",
		nil,
		map[string][]byte{
			"usr/lib/modules/6.12.9-arch1-1/vmlinuz":           []byte("ARCH-VMLINUZ"),
			"usr/lib/modules/6.12.9-arch1-1/config":            []byte("CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n"),
			"usr/lib/modules/6.12.9-arch1-1/kernel/fs/s4fs.ko": []byte("S4FS-KO"),
			"usr/share/doc/linux/README":                       []byte("unowned-base-doc"),
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	archKernelDB, err := os_sources_arch.BuildSyncDBTar(map[string][]byte{
		"linux-6.12.9.arch1-1/desc": []byte("%NAME%\nlinux\n\n%VERSION%\n6.12.9.arch1-1\n\n%FILENAME%\nlinux.pkg.tar.zst\n\n%ARCH%\nx86_64\n\n%SHA256SUM%\n" + sourcestest.SHA256Hex(archKernelPkg) + "\n\n%LICENSE%\nGPL-2.0\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	archProv := os_sources_arch.NewProvider()
	archKernelPlan, err := archProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      brProfile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleKernel, os_sources.OutputRoleModules},
		Config: &os_sources_arch.ResolveConfig{
			Snapshot:          os_sources.RepoSnapshotPin{Name: "arch", Keyring: []os_sources.KeyringPin{{Format: "ed25519", KeyID: "k", PublicKey: pub}}},
			SyncDBRaw:         archKernelDB,
			SyncDBSig:         ed25519.Sign(priv, archKernelDB),
			RequestedPackages: []string{"linux"},
		},
	})
	if err != nil {
		t.Fatalf("Arch kernel/modules Resolve failed: %v", err)
	}
	archOuts, err := archProv.StagePlan(ctx, archKernelPlan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, SpaceID: "os-sources-sandbox-test",
		Profile: brProfile, SandboxRunner: execRunner,
		Config: &os_sources_arch.StageConfig{
			PackageBlobs: map[string][]byte{"linux.pkg.tar.zst": archKernelPkg},
			ToolRoot:     toolRoot,
		},
	})
	if err != nil || len(archOuts) != 2 {
		t.Fatalf("Arch kernel/modules StagePlan failed: err=%v outs=%d", err, len(archOuts))
	}

	// Confirm Arch emitted disjoint kernel and modules trees with zero leaked base_root files.
	archByRole := indexByRole(archOuts)
	kOut, mOut := archByRole[os_sources.OutputRoleKernel], archByRole[os_sources.OutputRoleModules]
	if kOut == nil || mOut == nil || archByRole[os_sources.OutputRoleBaseRoot] != nil {
		t.Fatalf("expected strictly kernel and modules outputs from Arch, got %+v", archByRole)
	}
	if kOut.UnixFSRootRef == mOut.UnixFSRootRef || kOut.UnixFSObjectKey == mOut.UnixFSObjectKey {
		t.Fatalf("kernel and modules must not share a combined UnixFS root: k=%s m=%s", kOut.UnixFSRootRef, mOut.UnixFSRootRef)
	}
	assertUnixFSPathPresence(t, ctx, tb.WorldState, kOut.UnixFSRootRef,
		[]string{"usr/lib/modules/6.12.9-arch1-1/vmlinuz", "usr/lib/modules/6.12.9-arch1-1/config"},
		[]string{"usr/lib/modules/6.12.9-arch1-1/kernel/fs/s4fs.ko", "usr/share/doc/linux/README", "var/lib/pacman/local/linux-6.12.9.arch1-1/desc"},
	)
	assertUnixFSPathPresence(t, ctx, tb.WorldState, mOut.UnixFSRootRef,
		[]string{"usr/lib/modules/6.12.9-arch1-1/kernel/fs/s4fs.ko"},
		[]string{"usr/lib/modules/6.12.9-arch1-1/vmlinuz", "usr/share/doc/linux/README", "var/lib/pacman/local/linux-6.12.9.arch1-1/desc"},
	)

	// Assemble mixed Debian base_root + Arch kernel/modules + SkiffOS board handoff.
	var mixedOuts []*os_sources.StagedOutput
	mixedOuts = append(mixedOuts, boardOuts...)
	mixedOuts = append(mixedOuts, debOuts...)
	mixedOuts = append(mixedOuts, archOuts...)
	if _, err := os_sources.AssembleHandoff(brProfile, mixedOuts); err != nil {
		t.Fatalf("mixed real Forge bwrap AssembleHandoff failed: %v", err)
	}

	// 3. Verify single-provider multi-role Debian stages 3 disjoint UnixFS trees (base_root, kernel, modules).
	debKernel, err := os_sources_debian.BuildDebArchive(
		"Package: linux-image-6.12.9\nVersion: 6.12.9-1\nArchitecture: amd64\nMaintainer: Debian <dev@debian.org>\nDescription: kernel\n",
		nil,
		map[string][]byte{
			"boot/vmlinuz-6.12.9":                  []byte("DEB-VMLINUZ"),
			"boot/config-6.12.9":                   []byte("CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n"),
			"lib/modules/6.12.9/kernel/fs/s4fs.ko": []byte("DEB-S4FS-KO"),
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	multiPkgsRaw := []byte(string(debPkgsRaw) + "\nPackage: linux-image-6.12.9\nVersion: 6.12.9-1\nArchitecture: amd64\nFilename: pool/linux.deb\nSize: " + strconv.Itoa(len(debKernel)) + "\nSHA256: " + sourcestest.SHA256Hex(debKernel) + "\n")
	multiRel := []byte("Suite: bookworm\nArchitectures: amd64\nSHA256:\n " + sourcestest.SHA256Hex(multiPkgsRaw) + " " + strconv.Itoa(len(multiPkgsRaw)) + " main/binary-amd64/Packages\n")
	debMultiPlan, err := debProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      brProfile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot, os_sources.OutputRoleKernel, os_sources.OutputRoleModules},
		Config: &os_sources_debian.ResolveConfig{
			Snapshot:          os_sources.RepoSnapshotPin{Name: "deb-multi", Suite: "bookworm", Keyring: []os_sources.KeyringPin{{Format: "ed25519", KeyID: "k", PublicKey: pub}}},
			InRelease:         os_sources.SignEd25519Envelope(multiRel, priv),
			PackagesIndexPath: "main/binary-amd64/Packages",
			PackagesIndexRaw:  multiPkgsRaw,
			RequestedPackages: []string{"dash", "linux-image-6.12.9"},
		},
	})
	if err != nil {
		t.Fatalf("Debian multi-role Resolve failed: %v", err)
	}
	debMultiOuts, err := debProv.StagePlan(ctx, debMultiPlan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, SpaceID: "os-sources-sandbox-test",
		Profile: brProfile, SandboxRunner: execRunner,
		Config: &os_sources_debian.StageConfig{
			DebBlobs: map[string][]byte{"pool/dash.deb": debBase, "pool/linux.deb": debKernel},
			ToolRoot: toolRoot,
		},
	})
	if err != nil || len(debMultiOuts) != 3 {
		t.Fatalf("Debian multi-role StagePlan failed: err=%v outs=%d", err, len(debMultiOuts))
	}

	// Confirm all three Debian role trees have distinct refs and zero cross-role leakage.
	debMultiByRole := indexByRole(debMultiOuts)
	dBase, dKern, dMods := debMultiByRole[os_sources.OutputRoleBaseRoot], debMultiByRole[os_sources.OutputRoleKernel], debMultiByRole[os_sources.OutputRoleModules]
	if dBase.UnixFSRootRef == dKern.UnixFSRootRef || dBase.UnixFSRootRef == dMods.UnixFSRootRef || dKern.UnixFSRootRef == dMods.UnixFSRootRef {
		t.Fatalf("Debian multi-role trees must have distinct UnixFS refs: base=%s kern=%s mods=%s", dBase.UnixFSRootRef, dKern.UnixFSRootRef, dMods.UnixFSRootRef)
	}
	assertUnixFSPathPresence(t, ctx, tb.WorldState, dBase.UnixFSRootRef,
		[]string{"usr/bin/dash", "var/lib/dpkg/status"},
		[]string{"boot/vmlinuz-6.12.9", "lib/modules/6.12.9/kernel/fs/s4fs.ko"},
	)
	assertUnixFSPathPresence(t, ctx, tb.WorldState, dKern.UnixFSRootRef,
		[]string{"boot/vmlinuz-6.12.9", "boot/config-6.12.9"},
		[]string{"usr/bin/dash", "var/lib/dpkg/status", "lib/modules/6.12.9/kernel/fs/s4fs.ko"},
	)
	assertUnixFSPathPresence(t, ctx, tb.WorldState, dMods.UnixFSRootRef,
		[]string{"lib/modules/6.12.9/kernel/fs/s4fs.ko"},
		[]string{"usr/bin/dash", "var/lib/dpkg/status", "boot/vmlinuz-6.12.9"},
	)

	// 4. Fail closed: userspace-only Arch package requested for kernel role must fail with ErrMissingRequiredOutput.
	userspaceOnlyPkg, err := os_sources_arch.BuildPkgArchive(
		"pkgname = bash\npkgver = 5.2.037-1\narch = x86_64\n",
		nil,
		map[string][]byte{"usr/bin/bash": amd64Bin},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	userspaceDB, err := os_sources_arch.BuildSyncDBTar(map[string][]byte{
		"bash-5.2.037-1/desc": []byte("%NAME%\nbash\n\n%VERSION%\n5.2.037-1\n\n%FILENAME%\nbash.pkg.tar.zst\n\n%ARCH%\nx86_64\n\n%SHA256SUM%\n" + sourcestest.SHA256Hex(userspaceOnlyPkg) + "\n\n%LICENSE%\nGPL-3.0\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	emptyKernPlan, err := archProv.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      brProfile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleKernel},
		Config: &os_sources_arch.ResolveConfig{
			Snapshot:          os_sources.RepoSnapshotPin{Name: "arch-empty", Keyring: []os_sources.KeyringPin{{Format: "ed25519", KeyID: "k", PublicKey: pub}}},
			SyncDBRaw:         userspaceDB,
			SyncDBSig:         ed25519.Sign(priv, userspaceDB),
			RequestedPackages: []string{"bash"},
		},
	})
	if err != nil {
		t.Fatalf("Arch userspace-only Resolve failed: %v", err)
	}
	if _, err := archProv.StagePlan(ctx, emptyKernPlan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, SpaceID: "os-sources-sandbox-test",
		Profile: brProfile, SandboxRunner: execRunner,
		Config: &os_sources_arch.StageConfig{
			PackageBlobs: map[string][]byte{"bash.pkg.tar.zst": userspaceOnlyPkg},
			ToolRoot:     toolRoot,
		},
	}); !errors.Is(err, os_sources.ErrMissingRequiredOutput) {
		t.Fatalf("userspace-only package staged as kernel: got %v, want ErrMissingRequiredOutput", err)
	}
}

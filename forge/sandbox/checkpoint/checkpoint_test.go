package forge_sandbox_checkpoint

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

var checkpointTestTime = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

// TestOverlayFreezeAndConcurrentBranches verifies O(1) upper overlay freeze,
// World object persistence, post-freeze isolation, and zero mutation of the
// base checkpoint across 4 concurrent restored branches.
func TestOverlayFreezeAndConcurrentBranches(t *testing.T) {
	// Start a real Hydra and World testbed.
	ctx := context.Background()
	tb := world_testbed.MustDefault(t, ctx)

	// Build an immutable read-only base lower UnixFS tree in Hydra.
	bucketTemplate, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatalf("build bucket cursor: %v", err)
	}
	defer bucketTemplate.Release()
	baseFS := mustBuildBaseFS(t, ctx, bucketTemplate, map[string]string{
		"base.txt":       "immutable-base-content",
		"config.json":    `{"mode":"default"}`,
		"keep-alone.txt": "untouched-lower-file",
	})
	defer baseFS.Release()

	// Create a CoW overlay over the base tree and write dirty guest files.
	overlay, err := NewOverlayCheckpoint(ctx, baseFS, bucketTemplate)
	if err != nil {
		t.Fatalf("new overlay checkpoint: %v", err)
	}
	defer overlay.Release()
	mustWriteOverlayFile(t, ctx, overlay.Cursor(), "app.log", "checkpoint-v1-log")
	mustWriteOverlayFile(t, ctx, overlay.Cursor(), "base.txt", "modified-in-v1")

	// Freeze the writable upper overlay in O(1) and commit the World object.
	frozenRef, err := overlay.FreezeUpperOverlay(ctx)
	if err != nil {
		t.Fatalf("freeze upper overlay: %v", err)
	}
	cpKey := BuildObjectKey("cp-base-1")
	cp := &SandboxCheckpoint{
		SpecDigest:        "sha256:spec-v1",
		BackendId:         forge_sandbox.BackendS4fsNs,
		BackendAbiVersion: "s4fs-ns/v1",
		OverlayRootRef:    frozenRef,
		CreatedAt:         timestamp.New(checkpointTestTime),
		Label:             "base-checkpoint",
	}
	if err := SaveCheckpoint(ctx, tb.Engine, cpKey, cp); err != nil {
		t.Fatalf("save checkpoint: %v", err)
	}

	// Verify World ObjectType tagging and immutability against duplicate keys.
	if err := SaveCheckpoint(ctx, tb.Engine, cpKey, cp); !errors.Is(err, ErrCheckpointExists) {
		t.Fatalf("duplicate save error: got %v want ErrCheckpointExists", err)
	}
	if err := world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
		typeID, typeErr := world_types.GetObjectType(ctx, ws, cpKey)
		if typeErr != nil {
			return typeErr
		}
		if typeID != SandboxCheckpointTypeID {
			t.Fatalf("object type: got %q want %q", typeID, SandboxCheckpointTypeID)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify world object type: %v", err)
	}

	// Continue mutating the original overlay after freeze and confirm the
	// frozen checkpoint reference is unaffected.
	mustWriteOverlayFile(t, ctx, overlay.Cursor(), "post-freeze.txt", "only-after-freeze")
	mustWriteOverlayFile(t, ctx, overlay.Cursor(), "app.log", "mutated-after-freeze")
	loadedCP, err := LoadCheckpoint(ctx, tb.Engine, cpKey)
	if err != nil {
		t.Fatalf("load checkpoint: %v", err)
	}
	if !loadedCP.GetOverlayRootRef().EqualsRef(frozenRef) {
		t.Fatalf("loaded overlay_root_ref mismatch")
	}

	// Restore 4 concurrent branches from the same immutable overlay_root_ref
	// and mutate both unique and shared files simultaneously.
	const branchCount = 4
	var wg sync.WaitGroup
	branchErrs := make([]error, branchCount)
	for i := range branchCount {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			branch, restoreErr := RestoreOverlay(ctx, baseFS, bucketTemplate, loadedCP.GetOverlayRootRef())
			if restoreErr != nil {
				branchErrs[idx] = restoreErr
				return
			}
			defer branch.Release()

			// Check byte-identical inherited files before mutating this branch.
			if got, readErr := readOverlayFile(ctx, branch.Cursor(), "app.log"); readErr != nil || got != "checkpoint-v1-log" {
				branchErrs[idx] = fmt.Errorf("branch %d pre-write app.log=%q err=%v", idx, got, readErr)
				return
			}
			if got, readErr := readOverlayFile(ctx, branch.Cursor(), "base.txt"); readErr != nil || got != "modified-in-v1" {
				branchErrs[idx] = fmt.Errorf("branch %d pre-write base.txt=%q err=%v", idx, got, readErr)
				return
			}
			if got, readErr := readOverlayFile(ctx, branch.Cursor(), "keep-alone.txt"); readErr != nil || got != "untouched-lower-file" {
				branchErrs[idx] = fmt.Errorf("branch %d lower keep-alone.txt=%q err=%v", idx, got, readErr)
				return
			}

			// Mutate both a branch-unique file and a shared checkpoint file.
			uniqueName := fmt.Sprintf("branch-%d.txt", idx)
			uniqueVal := fmt.Sprintf("exclusive-payload-%d", idx)
			overrideVal := fmt.Sprintf("branch-%d-app-log", idx)
			if writeErr := writeOverlayFile(ctx, branch.Cursor(), uniqueName, uniqueVal); writeErr != nil {
				branchErrs[idx] = fmt.Errorf("branch %d write %s: %w", idx, uniqueName, writeErr)
				return
			}
			if writeErr := writeOverlayFile(ctx, branch.Cursor(), "app.log", overrideVal); writeErr != nil {
				branchErrs[idx] = fmt.Errorf("branch %d override app.log: %w", idx, writeErr)
				return
			}

			// Verify this branch observes only its own mutations.
			if got, readErr := readOverlayFile(ctx, branch.Cursor(), uniqueName); readErr != nil || got != uniqueVal {
				branchErrs[idx] = fmt.Errorf("branch %d read %s=%q err=%v", idx, uniqueName, got, readErr)
				return
			}
			if got, readErr := readOverlayFile(ctx, branch.Cursor(), "app.log"); readErr != nil || got != overrideVal {
				branchErrs[idx] = fmt.Errorf("branch %d read app.log=%q err=%v", idx, got, readErr)
				return
			}
			if _, readErr := readOverlayFile(ctx, branch.Cursor(), "post-freeze.txt"); readErr == nil {
				branchErrs[idx] = fmt.Errorf("branch %d unexpectedly saw post-freeze.txt", idx)
				return
			}
		}(i)
	}
	wg.Wait()
	for idx, bErr := range branchErrs {
		if bErr != nil {
			t.Fatalf("concurrent branch %d failed: %v", idx, bErr)
		}
	}

	// Restore one final verification branch after all 4 concurrent branches
	// finish to prove zero mutation of the base checkpoint's overlay_root_ref.
	verifyBranch, err := RestoreOverlay(ctx, baseFS, bucketTemplate, loadedCP.GetOverlayRootRef())
	if err != nil {
		t.Fatalf("restore verification branch: %v", err)
	}
	defer verifyBranch.Release()
	if got := mustReadOverlayFile(t, ctx, verifyBranch.Cursor(), "app.log"); got != "checkpoint-v1-log" {
		t.Fatalf("base checkpoint app.log mutated: got %q want %q", got, "checkpoint-v1-log")
	}
	if got := mustReadOverlayFile(t, ctx, verifyBranch.Cursor(), "base.txt"); got != "modified-in-v1" {
		t.Fatalf("base checkpoint base.txt mutated: got %q want %q", got, "modified-in-v1")
	}
	for i := range branchCount {
		if _, err := readOverlayFile(ctx, verifyBranch.Cursor(), fmt.Sprintf("branch-%d.txt", i)); err == nil {
			t.Fatalf("base checkpoint polluted with branch-%d.txt", i)
		}
	}
}

// TestStreamingRAMSnapshotDeduplicationAndQMP verifies streaming chunked zstd
// RAM round-trip, incremental 10%-dirty block deduplication, and Unix socket
// QMP migration streaming on real Hydra storage.
func TestStreamingRAMSnapshotDeduplicationAndQMP(t *testing.T) {
	// Start a real Hydra testbed and use its underlying block store.
	ctx := context.Background()
	tb := world_testbed.MustDefault(t, ctx)
	bucketTemplate, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatalf("build bucket cursor: %v", err)
	}
	defer bucketTemplate.Release()
	store := bucketTemplate.GetBlockStore()

	// Stream a 16 MiB synthetic VM RAM image with 1 MiB chunks (16 chunks).
	const (
		chunkSize = 1 * 1024 * 1024
		numChunks = 16
		totalSize = chunkSize * numChunks
	)
	baseStream, baseHash := buildSyntheticRAMStream(numChunks, chunkSize, nil)
	baseStats, err := WriteRAMStream(ctx, baseStream, store, chunkSize)
	if err != nil {
		t.Fatalf("write base RAM stream: %v", err)
	}
	if baseStats.TotalChunks != numChunks || baseStats.NewChunks != numChunks || baseStats.UncompressedBytes != totalSize {
		t.Fatalf("unexpected base RAM stats: %+v", baseStats)
	}

	// Reload the manifest from Hydra and stream it back to verify byte-for-byte fidelity.
	loadedManifest, err := LoadRAMManifest(ctx, store, baseStats.ManifestRef)
	if err != nil {
		t.Fatalf("load RAM manifest: %v", err)
	}
	restoredHash := sha256.New()
	written, err := ReadRAMStream(ctx, loadedManifest, store, restoredHash)
	if err != nil {
		t.Fatalf("read RAM stream: %v", err)
	}
	if written != totalSize {
		t.Fatalf("restored bytes: got %d want %d", written, totalSize)
	}
	if !bytes.Equal(restoredHash.Sum(nil), baseHash) {
		t.Fatalf("restored RAM stream SHA-256 mismatch")
	}

	// Take an incremental child checkpoint with ~10% dirty chunks (2 of 16)
	// and verify 14/16 chunks deduplicate with identical BlockRefs.
	dirtyChunks := map[int]uint64{3: 0xAA, 11: 0xBB}
	childStream, childHash := buildSyntheticRAMStream(numChunks, chunkSize, dirtyChunks)
	childStats, err := WriteRAMStream(ctx, childStream, store, chunkSize)
	if err != nil {
		t.Fatalf("write child RAM stream: %v", err)
	}
	wantDedup := numChunks - len(dirtyChunks)
	if childStats.DeduplicatedChunks != wantDedup || childStats.NewChunks != len(dirtyChunks) {
		t.Fatalf(
			"child dedup mismatch: got dedup=%d new=%d, want dedup=%d new=%d",
			childStats.DeduplicatedChunks,
			childStats.NewChunks,
			wantDedup,
			len(dirtyChunks),
		)
	}
	if childStats.NewBlockBytesWritten >= baseStats.CompressedBytes/3 {
		t.Fatalf(
			"expected new bytes written (%d) to be proportional to dirty chunks, base compressed=%d",
			childStats.NewBlockBytesWritten,
			baseStats.CompressedBytes,
		)
	}
	for i := range numChunks {
		_, isDirty := dirtyChunks[i]
		sameRef := baseStats.Manifest.Chunks[i].GetBlockRef().EqualsRef(childStats.Manifest.Chunks[i].GetBlockRef())
		if !isDirty && !sameRef {
			t.Fatalf("unchanged chunk %d did not reuse parent BlockRef", i)
		}
		if isDirty && sameRef {
			t.Fatalf("dirty chunk %d unexpectedly reused parent BlockRef", i)
		}
	}

	// Verify the child checkpoint streams back cleanly over QMPSnapshotStream.
	// Use a short /tmp directory so Unix socket paths stay under Linux's 108-byte limit.
	sockDir, err := os.MkdirTemp("/tmp", "swcp-*")
	if err != nil {
		t.Fatalf("create socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	qmp := NewQMPSnapshotStream(store, chunkSize)
	captureSock := filepath.Join(sockDir, "cap.sock")
	qmpStream, _ := buildSyntheticRAMStream(numChunks, chunkSize, dirtyChunks)
	qmpStats, err := qmp.Capture(ctx, captureSock, func(ctx context.Context, uri string) error {
		conn, dialErr := net.Dial("unix", captureSock)
		if dialErr != nil {
			return dialErr
		}
		defer conn.Close()
		_, copyErr := io.Copy(conn, qmpStream)
		return copyErr
	})
	if err != nil {
		t.Fatalf("QMP capture failed: %v", err)
	}
	if qmpStats.DeduplicatedChunks != numChunks || qmpStats.NewChunks != 0 {
		t.Fatalf("expected 100%% dedup on identical QMP capture, got %+v", qmpStats)
	}

	restoreSock := filepath.Join(sockDir, "res.sock")
	qmpRestoredHash := sha256.New()
	qmpRestoredBytes, err := qmp.Restore(ctx, qmpStats.Manifest, restoreSock, func(ctx context.Context, uri string) error {
		conn, dialErr := net.Dial("unix", restoreSock)
		if dialErr != nil {
			return dialErr
		}
		defer conn.Close()
		_, copyErr := io.Copy(qmpRestoredHash, conn)
		return copyErr
	})
	if err != nil {
		t.Fatalf("QMP restore failed: %v", err)
	}
	if qmpRestoredBytes != totalSize || !bytes.Equal(qmpRestoredHash.Sum(nil), childHash) {
		t.Fatalf("QMP restored bytes=%d hash mismatch", qmpRestoredBytes)
	}
}

// TestStrictABIFenceAndDiskOnlyFallback verifies that mismatched
// backend_abi_version fails closed under default/full restore and succeeds
// disk-only when RESTORE_MODE_DISK_ONLY_COLD_BOOT is explicitly selected.
func TestStrictABIFenceAndDiskOnlyFallback(t *testing.T) {
	// Construct a checkpoint containing both an overlay root and RAM manifest ref.
	overlayRef, err := block.BuildBlockRef([]byte("overlay-root"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ramManifestRef, err := block.BuildBlockRef([]byte("ram-manifest"), nil)
	if err != nil {
		t.Fatal(err)
	}
	cp := &SandboxCheckpoint{
		SpecDigest:         "sha256:spec-kvm",
		BackendId:          forge_sandbox.BackendKvmQemu,
		BackendAbiVersion:  "qemu-9.1-x86_64-v1",
		OverlayRootRef:     overlayRef,
		VmStateManifestRef: ramManifestRef,
	}

	// Reject mismatched ABI version in default (UNKNOWN -> FULL) and FULL modes.
	for _, mode := range []RestoreMode{RestoreMode_RESTORE_MODE_UNKNOWN, RestoreMode_RESTORE_MODE_FULL} {
		plan, valErr := ValidateRestoreABI(cp, forge_sandbox.BackendKvmQemu, "qemu-9.2-x86_64-v2", mode)
		if plan != nil {
			t.Fatalf("mode %v expected nil plan on mismatch, got %+v", mode, plan)
		}
		if !errors.Is(valErr, ErrCheckpointABIMismatch) || !errors.Is(valErr, forge_sandbox.ErrAbiMismatch) {
			t.Fatalf("mode %v expected ErrCheckpointABIMismatch, got %v", mode, valErr)
		}
		var abiErr *ABIMismatchError
		if !errors.As(valErr, &abiErr) || abiErr.CheckpointABIVersion != "qemu-9.1-x86_64-v1" || abiErr.HostABIVersion != "qemu-9.2-x86_64-v2" {
			t.Fatalf("unexpected ABIMismatchError details: %#v", abiErr)
		}
	}

	// Reject mismatched backend_id in FULL mode.
	if _, valErr := ValidateRestoreABI(cp, forge_sandbox.BackendS4fsNs, "qemu-9.1-x86_64-v1", RestoreMode_RESTORE_MODE_FULL); !errors.Is(valErr, ErrCheckpointABIMismatch) {
		t.Fatalf("expected ErrCheckpointABIMismatch on backend mismatch, got %v", valErr)
	}

	// Allow explicit RESTORE_MODE_DISK_ONLY_COLD_BOOT across ABI mismatch,
	// preserving overlay_root_ref and omitting RAM state.
	diskPlan, err := ValidateRestoreABI(
		cp,
		forge_sandbox.BackendKvmQemu,
		"qemu-9.2-x86_64-v2",
		RestoreMode_RESTORE_MODE_DISK_ONLY_COLD_BOOT,
	)
	if err != nil {
		t.Fatalf("disk-only cold boot failed unexpectedly: %v", err)
	}
	if diskPlan.RestoreRAM || diskPlan.VmStateManifestRef != nil || !diskPlan.OverlayRootRef.EqualsRef(overlayRef) {
		t.Fatalf("unexpected disk-only plan: %+v", diskPlan)
	}

	// Allow full restore when backend_id and backend_abi_version match exactly.
	fullPlan, err := ValidateRestoreABI(
		cp,
		forge_sandbox.BackendKvmQemu,
		"qemu-9.1-x86_64-v1",
		RestoreMode_RESTORE_MODE_FULL,
	)
	if err != nil {
		t.Fatalf("matching full restore failed: %v", err)
	}
	if !fullPlan.RestoreRAM || !fullPlan.VmStateManifestRef.EqualsRef(ramManifestRef) || !fullPlan.OverlayRootRef.EqualsRef(overlayRef) {
		t.Fatalf("unexpected full restore plan: %+v", fullPlan)
	}
}

// TestCaptureCrashCheckpoint verifies automatic crash-overlay retention with
// crash_checkpoint=true, parent lineage quad recording, and intact dirty writes.
func TestCaptureCrashCheckpoint(t *testing.T) {
	// Start a real Hydra and World testbed.
	ctx := context.Background()
	tb := world_testbed.MustDefault(t, ctx)

	bucketTemplate, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatalf("build bucket cursor: %v", err)
	}
	defer bucketTemplate.Release()
	baseFS := mustBuildBaseFS(t, ctx, bucketTemplate, map[string]string{
		"init.txt": "boot-ok",
	})
	defer baseFS.Release()

	// Create an overlay, write dirty state simulating a crashing guest, and capture it.
	overlay, err := NewOverlayCheckpoint(ctx, baseFS, bucketTemplate)
	if err != nil {
		t.Fatalf("new overlay: %v", err)
	}
	defer overlay.Release()
	mustWriteOverlayFile(t, ctx, overlay.Cursor(), "panic.log", "fatal error: segfault at 0xdeadbeef")

	parentKey := BuildObjectKey("cp-parent-0")
	crashKey := BuildObjectKey("cp-crash-1")
	crashCP, err := CaptureCrashCheckpoint(ctx, tb.Engine, overlay, CrashCheckpointParams{
		Key:                 crashKey,
		SpecDigest:          "sha256:spec-crash",
		BackendID:           forge_sandbox.BackendKvmQemu,
		BackendABIVersion:   "qemu-9.1-v1",
		ParentCheckpointKey: parentKey,
		Label:               "guest-panic",
		CreatedAt:           checkpointTestTime,
	})
	if err != nil {
		t.Fatalf("capture crash checkpoint: %v", err)
	}
	if !crashCP.GetCrashCheckpoint() {
		t.Fatalf("expected crash_checkpoint=true")
	}

	// Verify World persistence, parent lineage quad, and intact dirty writes on restore.
	loaded, err := LoadCheckpoint(ctx, tb.Engine, crashKey)
	if err != nil {
		t.Fatalf("load crash checkpoint: %v", err)
	}
	if !loaded.GetCrashCheckpoint() || loaded.GetParentCheckpointKey() != parentKey {
		t.Fatalf("unexpected loaded crash checkpoint: %+v", loaded)
	}
	var linkedParent bool
	if err := world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
		results, qErr := ws.LookupGraphQuadsBatch(ctx, []world.GraphQuad{
			world.NewGraphQuadWithKeys(crashKey, ParentCheckpointPredicate, "", ""),
		}, 10)
		if qErr != nil {
			return qErr
		}
		if len(results) > 0 {
			wantObj := world.KeyToGraphValue(parentKey).String()
			for _, q := range results[0] {
				if q.GetObj() == wantObj {
					linkedParent = true
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("check parent lineage quad: %v", err)
	}
	if !linkedParent {
		t.Fatalf("expected parent lineage quad %s -> %s", crashKey, parentKey)
	}

	restored, err := RestoreOverlay(ctx, baseFS, bucketTemplate, loaded.GetOverlayRootRef())
	if err != nil {
		t.Fatalf("restore crash overlay: %v", err)
	}
	defer restored.Release()
	if got := mustReadOverlayFile(t, ctx, restored.Cursor(), "panic.log"); got != "fatal error: segfault at 0xdeadbeef" {
		t.Fatalf("crash dirty file mismatch: got %q", got)
	}
}

// BenchmarkCheckpointTwoSizes measures snapshot latency, warm restore latency,
// and incremental child checkpoint deduplicated byte ratio on real Hydra
// storage for two workload profiles: a clean CLI VM and a graphical Chromium VM.
func BenchmarkCheckpointTwoSizes(b *testing.B) {
	cases := []struct {
		name           string
		ramChunks      int
		chunkSize      int
		dirtyOverlayKB int
		childDirtyPct  int
	}{
		{
			name:           "CleanCLI_32MiB_RAM_1MiB_Overlay",
			ramChunks:      8,
			chunkSize:      DefaultRAMChunkSize,
			dirtyOverlayKB: 1024,
			childDirtyPct:  12,
		},
		{
			name:           "GraphicalChromium_128MiB_RAM_8MiB_Overlay",
			ramChunks:      32,
			chunkSize:      DefaultRAMChunkSize,
			dirtyOverlayKB: 8192,
			childDirtyPct:  10,
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			ctx := context.Background()
			tb := world_testbed.MustDefault(b, ctx)
			bucketTemplate, err := tb.BuildEmptyCursor(ctx)
			if err != nil {
				b.Fatal(err)
			}
			defer bucketTemplate.Release()

			// Prepare a dirty overlay sized to the profile.
			overlay, err := NewOverlayCheckpoint(ctx, nil, bucketTemplate)
			if err != nil {
				b.Fatal(err)
			}
			defer overlay.Release()
			dirtyPayload := bytes.Repeat([]byte("overlay-dirty-page-data-01234567"), (tc.dirtyOverlayKB*1024)/32)
			if err := writeOverlayFile(ctx, overlay.Cursor(), "dirty.bin", string(dirtyPayload)); err != nil {
				b.Fatal(err)
			}

			// Measure full snapshot, warm restore, and incremental child checkpoint.
			dirtyCount := max(1, (tc.ramChunks*tc.childDirtyPct)/100)
			dirtyMap := make(map[int]uint64, dirtyCount)
			for i := range dirtyCount {
				dirtyMap[i] = uint64(i + 1)
			}

			store := bucketTemplate.GetBlockStore()
			var totalSnapNs, totalRestoreNs, totalChildNewBytes, totalBaseCompressed uint64
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				// Capture full overlay freeze + RAM stream snapshot.
				snapStart := time.Now()
				overlayRef, freezeErr := overlay.FreezeUpperOverlay(ctx)
				if freezeErr != nil {
					b.Fatal(freezeErr)
				}
				ramStream, _ := buildSyntheticRAMStream(tc.ramChunks, tc.chunkSize, nil)
				baseStats, writeErr := WriteRAMStream(ctx, ramStream, store, tc.chunkSize)
				if writeErr != nil {
					b.Fatal(writeErr)
				}
				totalSnapNs += uint64(time.Since(snapStart).Nanoseconds())
				totalBaseCompressed += baseStats.CompressedBytes

				// Measure warm restore: overlay mount + full RAM stream readback.
				restoreStart := time.Now()
				restoredOverlay, restoreErr := RestoreOverlay(ctx, nil, bucketTemplate, overlayRef)
				if restoreErr != nil {
					b.Fatal(restoreErr)
				}
				if _, readErr := ReadRAMStream(ctx, baseStats.Manifest, store, io.Discard); readErr != nil {
					restoredOverlay.Release()
					b.Fatal(readErr)
				}
				restoredOverlay.Release()
				totalRestoreNs += uint64(time.Since(restoreStart).Nanoseconds())

				// Measure incremental child checkpoint new bytes written with a fresh
				// per-iteration dirty mutation so every iteration writes real delta blocks.
				iterDirty := make(map[int]uint64, len(dirtyMap))
				for idx := range dirtyMap {
					iterDirty[idx] = uint64((i+1)*1000 + idx + 1)
				}
				childStream, _ := buildSyntheticRAMStream(tc.ramChunks, tc.chunkSize, iterDirty)
				childStats, childErr := WriteRAMStream(ctx, childStream, store, tc.chunkSize)
				if childErr != nil {
					b.Fatal(childErr)
				}
				totalChildNewBytes += childStats.NewBlockBytesWritten
			}
			b.StopTimer()

			n := float64(b.N)
			b.ReportMetric(float64(totalSnapNs)/n/1e6, "snapshot_ms/op")
			b.ReportMetric(float64(totalRestoreNs)/n/1e6, "restore_ms/op")
			b.ReportMetric(float64(totalBaseCompressed)/n, "base_compressed_B")
			b.ReportMetric(float64(totalChildNewBytes)/n, "child_new_B")
			if totalBaseCompressed > 0 {
				b.ReportMetric(float64(totalChildNewBytes)/float64(totalBaseCompressed), "child_new_ratio")
			}
		})
	}
}

// buildSyntheticRAMStream returns a streaming io.Reader producing numChunks
// fixed-size synthetic VM memory chunks and the SHA-256 digest of the stream.
// Each chunk mixes zero pages, structured repeating pages, and deterministic
// high-entropy pages; chunks listed in dirtySeeds receive mutated content.
func buildSyntheticRAMStream(numChunks, chunkSize int, dirtySeeds map[int]uint64) (io.Reader, []byte) {
	// Precompute the SHA-256 digest in streaming O(1 chunk) memory.
	h := sha256.New()
	buf := make([]byte, chunkSize)
	for i := range numChunks {
		fillSyntheticRAMChunk(buf, i, dirtySeeds[i])
		_, _ = h.Write(buf)
	}
	return &syntheticRAMReader{
		numChunks:  numChunks,
		chunkSize:  chunkSize,
		dirtySeeds: dirtySeeds,
		buf:        make([]byte, chunkSize),
	}, h.Sum(nil)
}

type syntheticRAMReader struct {
	numChunks  int
	chunkSize  int
	dirtySeeds map[int]uint64
	chunkIdx   int
	chunkOff   int
	buf        []byte
	bufLoaded  bool
}

// Read streams deterministic synthetic VM memory chunks without allocating the
// whole guest RAM image in memory.
func (r *syntheticRAMReader) Read(p []byte) (int, error) {
	if r.chunkIdx >= r.numChunks {
		return 0, io.EOF
	}
	if !r.bufLoaded {
		fillSyntheticRAMChunk(r.buf, r.chunkIdx, r.dirtySeeds[r.chunkIdx])
		r.chunkOff = 0
		r.bufLoaded = true
	}
	n := copy(p, r.buf[r.chunkOff:])
	r.chunkOff += n
	if r.chunkOff >= r.chunkSize {
		r.chunkIdx++
		r.bufLoaded = false
	}
	return n, nil
}

// fillSyntheticRAMChunk fills buf with a realistic mix of zero memory (50%),
// structured repeating pages (25%), and deterministic pseudo-random heap bytes
// (25%) parameterized by chunkIdx and dirtySeed.
func fillSyntheticRAMChunk(buf []byte, chunkIdx int, dirtySeed uint64) {
	clear(buf)
	half := len(buf) / 2
	threeQuarter := (len(buf) * 3) / 4
	for off := half; off < threeQuarter; off += 64 {
		binary.LittleEndian.PutUint64(buf[off:off+8], uint64(chunkIdx)+dirtySeed*997)
		binary.LittleEndian.PutUint64(buf[off+8:off+16], uint64(off))
	}
	state := uint64(chunkIdx+1)*0x9e3779b97f4a7c15 ^ (dirtySeed * 0xbf58476d1ce4e5b9)
	for off := threeQuarter; off+8 <= len(buf); off += 8 {
		state ^= state >> 12
		state ^= state << 25
		state ^= state >> 27
		binary.LittleEndian.PutUint64(buf[off:off+8], state*0x2545f4914f6cdd1d)
	}
}

// mustBuildBaseFS builds an immutable read-only UnixFS directory in Hydra
// populated with files.
func mustBuildBaseFS(
	t testing.TB,
	ctx context.Context,
	template *bucket_lookup.Cursor,
	files map[string]string,
) *unixfs_block_fs.FS {
	// Seed a writable Hydra UnixFS tree with the requested base files.
	t.Helper()
	writable, writableCursor, err := newEmptyWritableFS(ctx, template)
	if err != nil {
		t.Fatalf("create base writable fs: %v", err)
	}
	for name, body := range files {
		if err := writeOverlayFile(ctx, writable, name, body); err != nil {
			writable.Release()
			t.Fatalf("seed base file %s: %v", name, err)
		}
	}

	// Capture its root reference and reopen it as a strictly read-only FS.
	rootRef := writableCursor.GetRef().GetRootRef().Clone()
	writable.Release()
	return newReadOnlyFSAtRef(ctx, template, rootRef)
}

// writeOverlayFile creates or overwrites a top-level file through cursor.
func writeOverlayFile(ctx context.Context, cursor unixfs.FSCursor, name, content string) error {
	// Resolve proxy cursors so unixfs_block_fs.FS and OverlayFSCursor both work.
	ops, err := resolveRootOps(ctx, cursor)
	if err != nil {
		return err
	}
	// Remove an existing entry if present so MknodWithContent replaces it cleanly.
	_ = ops.Remove(ctx, []string{name}, checkpointTestTime)
	ops, err = resolveRootOps(ctx, cursor)
	if err != nil {
		return err
	}
	data := []byte(content)
	return ops.MknodWithContent(
		ctx,
		name,
		unixfs.NewFSCursorNodeType_File(),
		int64(len(data)),
		bytes.NewReader(data),
		0o644,
		checkpointTestTime,
	)
}

// readOverlayFile reads a top-level file through cursor and returns its bytes.
func readOverlayFile(ctx context.Context, cursor unixfs.FSCursor, name string) (string, error) {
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

// resolveRootOps follows any proxy cursor before returning FSCursorOps.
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

// mustWriteOverlayFile fails t if writeOverlayFile returns an error.
func mustWriteOverlayFile(t testing.TB, ctx context.Context, cursor unixfs.FSCursor, name, content string) {
	t.Helper()
	if err := writeOverlayFile(ctx, cursor, name, content); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

// mustReadOverlayFile fails t if readOverlayFile returns an error.
func mustReadOverlayFile(t testing.TB, ctx context.Context, cursor unixfs.FSCursor, name string) string {
	t.Helper()
	got, err := readOverlayFile(ctx, cursor, name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return got
}

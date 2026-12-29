package resource_session_test

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/s4wave/spacewave/bldr/resource"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	plugin_approval "github.com/s4wave/spacewave/core/plugin/approval"
	"github.com/s4wave/spacewave/core/provider"
	provider_transfer "github.com/s4wave/spacewave/core/provider/transfer"
	resource_session "github.com/s4wave/spacewave/core/resource/session"
	session_status "github.com/s4wave/spacewave/core/resource/session/status"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	s4wave_canvas_world "github.com/s4wave/spacewave/sdk/canvas/world"
	s4wave_plugin_approval "github.com/s4wave/spacewave/sdk/plugin/approval"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_status "github.com/s4wave/spacewave/sdk/status"
	"google.golang.org/protobuf/encoding/protowire"
)

// wireBytesMessage is any generated protobuf message with SizeVT and MarshalVT.
type wireBytesMessage interface {
	// MarshalVT encodes the message to wire bytes.
	MarshalVT() ([]byte, error)
	// SizeVT reports the encoded byte size.
	SizeVT() int
}

// wireWatchSample holds one measured watch row for reporting.
type wireWatchSample struct {
	// watch is the RPC name and mode.
	watch string
	// items is the steady-state list cardinality N.
	items int
	// firstBytes is the initial snapshot protobuf wire size.
	firstBytes int
	// addBytes is the wire size sent on a 1-item add.
	addBytes int
	// updateBytes is the wire size sent on a 1-item update (0 when N/A).
	updateBytes int
	// removeBytes is the wire size sent on a 1-item remove (0 when N/A).
	removeBytes int
	// deltaBytes is the minimal 1-item changed-record wire size.
	deltaBytes int
	// redundantPct is the percentage of bytes resent redundantly on update/add.
	redundantPct float64
}

// TestSessionListWatchWireBytes measures exact protobuf wire bytes per message
// kind across the Session list watches at realistic scales (N=10 and N=100)
// and verifies how much payload is resent redundantly on single-item mutations.
func TestSessionListWatchWireBytes(t *testing.T) {
	// Measure the bldr/resource/feed ViewVersion framing baseline first.
	feedUnchangedBytes, feedDeltaHeaderBytes := measureFeedViewVersionOverhead(t)
	t.Logf("FEED_OVERHEAD unchanged_frame=%dB delta_header=%dB", feedUnchangedBytes, feedDeltaHeaderBytes)

	// Measure Session list watches across N=10 and N=100 items.
	var samples []wireWatchSample
	for _, n := range []int{10, 100} {
		samples = append(samples, measureWatchResourcesListPlain(t, n))
		samples = append(samples, measureWatchStateAtoms(t, n))
		samples = append(samples, measureWatchPluginApprovals(t, n))
		samples = append(samples, measureWatchStorageBackends(t, n))
		samples = append(samples, measureWatchSpaceBackups(t, n))
		samples = append(samples, measureWatchSyncStatusLocal(t, n))
		samples = append(samples, measureWatchSyncStatusProto(t, n))
		samples = append(samples, measureWatchTransferProgressProto(t, n))
		samples = append(samples, measureWatchOrganizationsProto(t, n))
		samples = append(samples, measureWatchOrganizationStateProto(t, n))
		samples = append(samples, measureWatchTargetedInvitationsProto(t, n))
		samples = append(samples, measureWatchEmailsProto(t, n))
	}

	// Measure live WatchResourcesList startup enrichment burst and live transfer/status streams.
	measureWatchResourcesListEnrichedBurst(t, 10, 10)
	measureWatchResourcesListEnrichedBurst(t, 100, 10)
	measureWatchTransferProgressLive(t, 10)
	measureStatusListWatchesLive(t)

	// Emit a machine-readable summary table of all measured Session list watches.
	for _, s := range samples {
		t.Logf(
			"WIRE_SAMPLE watch=%s N=%d first=%dB add=%dB update=%dB remove=%dB delta=%dB redundant=%.1f%%",
			s.watch,
			s.items,
			s.firstBytes,
			s.addBytes,
			s.updateBytes,
			s.removeBytes,
			s.deltaBytes,
			s.redundantPct,
		)
	}
}

// mustMarshalLen marshals msg and confirms MarshalVT agrees with SizeVT.
func mustMarshalLen(t *testing.T, msg wireBytesMessage) int {
	t.Helper()
	raw, err := msg.MarshalVT()
	if err != nil {
		t.Fatalf("MarshalVT failed: %v", err)
	}
	if len(raw) != msg.SizeVT() {
		t.Fatalf("MarshalVT len %d != SizeVT %d", len(raw), msg.SizeVT())
	}
	return len(raw)
}

// redundantPercent computes the redundant wire percentage for a single mutation.
func redundantPercent(sentBytes, deltaBytes int) float64 {
	if sentBytes <= 0 || sentBytes <= deltaBytes {
		return 0
	}
	return float64(sentBytes-deltaBytes) * 100.0 / float64(sentBytes)
}

// waitFrameMatching reads frames from strm until match returns true or ctx expires.
func waitFrameMatching[T wireMessage[T]](
	t *testing.T,
	ctx context.Context,
	strm *wireCaptureStream[T],
	doneCh <-chan error,
	desc string,
	match func(T) bool,
) wireFrame[T] {
	t.Helper()
	for {
		select {
		case frame := <-strm.frames:
			if match(frame.msg) {
				return frame
			}
		case err := <-doneCh:
			t.Fatalf("stream ended while waiting for %s: %v", desc, err)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}

// stopStream cancels streamCancel and confirms the handler exited cleanly.
func stopStream(t *testing.T, ctx context.Context, streamCancel context.CancelFunc, doneCh <-chan error) {
	t.Helper()
	streamCancel()
	select {
	case err := <-doneCh:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("watch stream returned unexpected error on cancel: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for watch stream to exit after cancel")
	}
}

// measureFeedViewVersionOverhead measures the exact protobuf framing bytes of
// bldr/resource/feed ViewVersion unchanged and delta markers.
func measureFeedViewVersionOverhead(t *testing.T) (unchangedBytes, deltaHeaderBytes int) {
	t.Helper()
	sampleVersion := "sha256:0123456789abcdef0123456789abcdef"

	// Encode an unchanged frame (field 1000 ViewVersion alone).
	unchangedPayload, err := (&resource.ViewVersion{
		Version:   sampleVersion,
		Revision:  1024,
		Unchanged: true,
	}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	var unchangedFrame []byte
	unchangedFrame = protowire.AppendTag(unchangedFrame, 1000, protowire.BytesType)
	unchangedFrame = protowire.AppendBytes(unchangedFrame, unchangedPayload)

	// Encode a changes frame header (field 1000 ViewVersion with changes=true).
	deltaPayload, err := (&resource.ViewVersion{
		Version:  sampleVersion,
		Revision: 1025,
		Changes:  true,
	}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	var deltaFrame []byte
	deltaFrame = protowire.AppendTag(deltaFrame, 1000, protowire.BytesType)
	deltaFrame = protowire.AppendBytes(deltaFrame, deltaPayload)
	return len(unchangedFrame), len(deltaFrame)
}

// measureWatchResourcesListPlain drives SessionResource.WatchResourcesList
// with IncludeIndexObjectTypes=false across N Spaces and 1-item add/rename/remove.
func measureWatchResourcesListPlain(t *testing.T, n int) wireWatchSample {
	// Set up a real Session populated with N Spaces.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	env := setupTestEnv(ctx, t)
	sessRef, _ := env.createSession(ctx, t)
	acc := env.accessAccount(ctx, t, sessRef)
	for i := range n {
		env.createSpaceOnAccount(ctx, t, acc, "Space-"+strconv.Itoa(i))
	}
	res := env.buildSessionResource(ctx, t, sessRef)

	// Start the real WatchResourcesList handler and capture the initial snapshot.
	streamCtx, streamCancel := context.WithCancel(ctx)
	strm := newWireCaptureStream[*s4wave_session.WatchResourcesListResponse](streamCtx)
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- res.WatchResourcesList(&s4wave_session.WatchResourcesListRequest{}, strm)
	}()
	first := waitFrameMatching(t, ctx, strm, doneCh, "initial resources list", func(resp *s4wave_session.WatchResourcesListResponse) bool {
		return len(resp.GetSpacesList()) == n
	})

	// Measure 1-item add, 1-item rename, and 1-item remove over the live stream.
	env.createSpaceOnAccount(ctx, t, acc, "Space-Extra")
	added := waitFrameMatching(t, ctx, strm, doneCh, "added Space", func(resp *s4wave_session.WatchResourcesListResponse) bool {
		return len(resp.GetSpacesList()) == n+1
	})
	if _, err := res.RenameSpace(ctx, &s4wave_session.RenameSpaceRequest{
		SharedObjectId: "space-extra-id",
		DisplayName:    "Space-Extra-Renamed",
	}); err != nil {
		t.Fatalf("RenameSpace: %v", err)
	}
	updated := waitFrameMatching(t, ctx, strm, doneCh, "renamed Space", func(resp *s4wave_session.WatchResourcesListResponse) bool {
		for _, ent := range resp.GetSpacesList() {
			if ent.GetSpaceMeta().GetName() == "Space-Extra-Renamed" {
				return true
			}
		}
		return false
	})
	if err := acc.DeleteSharedObject(ctx, "space-extra-id"); err != nil {
		t.Fatalf("DeleteSharedObject: %v", err)
	}
	removed := waitFrameMatching(t, ctx, strm, doneCh, "removed Space", func(resp *s4wave_session.WatchResourcesListResponse) bool {
		return len(resp.GetSpacesList()) == n
	})
	stopStream(t, ctx, streamCancel, doneCh)

	// Compute the minimal 1-item delta size from the renamed entry.
	var singleEntry *space.SpaceSoListEntry
	for _, ent := range updated.msg.GetSpacesList() {
		if ent.GetEntry().GetRef().GetProviderResourceRef().GetId() == "space-extra-id" {
			singleEntry = ent
			break
		}
	}
	deltaBytes := mustMarshalLen(t, &s4wave_session.WatchResourcesListResponse{
		SpacesList: []*space.SpaceSoListEntry{singleEntry},
	})
	return wireWatchSample{
		watch:        "WatchResourcesList(plain)",
		items:        n,
		firstBytes:   first.wireBytes,
		addBytes:     added.wireBytes,
		updateBytes:  updated.wireBytes,
		removeBytes:  removed.wireBytes,
		deltaBytes:   deltaBytes,
		redundantPct: redundantPercent(updated.wireBytes, deltaBytes),
	}
}

// measureWatchResourcesListEnrichedBurst drives WatchResourcesList with
// IncludeIndexObjectTypes=true and logs the startup enrichment fan-in bytes.
func measureWatchResourcesListEnrichedBurst(t *testing.T, totalSpaces, typedSpaces int) {
	// Populate totalSpaces Spaces where typedSpaces carry a durable index ObjectType.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	env := setupTestEnv(ctx, t)
	sessRef, _ := env.createSession(ctx, t)
	acc := env.accessAccount(ctx, t, sessRef)
	for i := range totalSpaces {
		id := "typed-space-" + strconv.Itoa(i)
		name := "TypedSpace-" + strconv.Itoa(i)
		if i < typedSpaces {
			createSpaceWithIndexObjectType(ctx, t, env, acc, id, name, "index", s4wave_canvas_world.CanvasTypeID)
		} else {
			env.createSpaceOnAccount(ctx, t, acc, name)
		}
	}
	res := env.buildSessionResource(ctx, t, sessRef)

	// Count every snapshot frame and total wire bytes until all typedSpaces enrich.
	streamCtx, streamCancel := context.WithCancel(ctx)
	strm := newWireCaptureStream[*s4wave_session.WatchResourcesListResponse](streamCtx)
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- res.WatchResourcesList(&s4wave_session.WatchResourcesListRequest{IncludeIndexObjectTypes: true}, strm)
	}()
	frames := 0
	totalBytes := 0
	finalFrameBytes := 0
	for {
		select {
		case frame := <-strm.frames:
			frames++
			totalBytes += frame.wireBytes
			finalFrameBytes = frame.wireBytes
			ready := 0
			for _, ent := range frame.msg.GetSpacesList() {
				if ent.GetIndexObjectType() != "" {
					ready++
				}
			}
			if len(frame.msg.GetSpacesList()) == totalSpaces && ready == typedSpaces {
				stopStream(t, ctx, streamCancel, doneCh)
				t.Logf(
					"ENRICH_BURST watch=WatchResourcesList(enriched) total_spaces=%d typed_spaces=%d frames=%d total_bytes=%dB final_frame=%dB amplification=%.2fx",
					totalSpaces,
					typedSpaces,
					frames,
					totalBytes,
					finalFrameBytes,
					float64(totalBytes)/float64(finalFrameBytes),
				)
				return
			}
		case err := <-doneCh:
			t.Fatalf("WatchResourcesList(enriched) ended early: %v", err)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %d/%d enriched Spaces", typedSpaces, totalSpaces)
		}
	}
}

// measureWatchStateAtoms drives SessionResource.WatchStateAtoms across N stores.
func measureWatchStateAtoms(t *testing.T, n int) wireWatchSample {
	// Populate N state atom stores on a real local Session.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	env := setupTestEnv(ctx, t)
	sessRef, _ := env.createSession(ctx, t)
	sess, sessRel, err := session.ExMountSession(ctx, env.tb.Bus, sessRef, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sessRel.Release()
	for i := range n {
		store, err := sess.AccessStateAtomStore(ctx, "session/ui/panel-"+strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Set(ctx, `{"open":true}`); err != nil {
			t.Fatal(err)
		}
	}
	res := resource_session.NewSessionResource(env.tb.Logger, env.tb.Bus, sess)

	// Capture initial snapshot and 1-item store addition over WatchStateAtoms.
	streamCtx, streamCancel := context.WithCancel(ctx)
	strm := newWireCaptureStream[*s4wave_session.WatchSessionStateAtomsResponse](streamCtx)
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- res.WatchStateAtoms(&s4wave_session.WatchSessionStateAtomsRequest{}, strm)
	}()
	first := waitFrameMatching(t, ctx, strm, doneCh, "initial state atoms", func(resp *s4wave_session.WatchSessionStateAtomsResponse) bool {
		return int(resp.GetStoreCount()) >= n
	})
	extraStore, err := sess.AccessStateAtomStore(ctx, "session/ui/panel-extra")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := extraStore.Set(ctx, `{"open":true}`); err != nil {
		t.Fatal(err)
	}
	added := waitFrameMatching(t, ctx, strm, doneCh, "added state atom", func(resp *s4wave_session.WatchSessionStateAtomsResponse) bool {
		return int(resp.GetStoreCount()) >= int(first.msg.GetStoreCount())+1
	})
	stopStream(t, ctx, streamCancel, doneCh)

	// Measure the 1-entry delta size.
	deltaBytes := mustMarshalLen(t, &s4wave_session.WatchSessionStateAtomsResponse{
		StoreIds:   []string{"session/ui/panel-extra"},
		StoreCount: added.msg.GetStoreCount(),
	})
	return wireWatchSample{
		watch:        "WatchStateAtoms",
		items:        n,
		firstBytes:   first.wireBytes,
		addBytes:     added.wireBytes,
		deltaBytes:   deltaBytes,
		redundantPct: redundantPercent(added.wireBytes, deltaBytes),
	}
}

// measureWatchPluginApprovals drives SessionResource.WatchPluginApprovals
// (which already emits deltas after the initial snapshot) across N approvals.
func measureWatchPluginApprovals(t *testing.T, n int) wireWatchSample {
	// Register a real plugin approval controller on the testbed bus.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	env := setupTestEnv(ctx, t)
	approvals := plugin_approval.NewApprovals(env.tb.Bus, env.tb.EngineVolumeID, "test-plugin-approvals-"+strconv.Itoa(n))
	relCtrl, err := env.tb.Bus.AddController(ctx, plugin_approval.NewController(env.tb.Logger, approvals), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relCtrl()

	// Seed N approvals through the real SetPluginApproval RPC.
	sessRef, _ := env.createSession(ctx, t)
	res := env.buildSessionResource(ctx, t, sessRef)
	for i := range n {
		if _, err := res.SetPluginApproval(ctx, &s4wave_session.SetPluginApprovalRequest{
			PluginId:     "org.example/plugin-" + strconv.Itoa(i),
			ManifestRoot: "bafybeigdyrzt5sfp7udm7hu76uh7y26nf3efuylqabf3oclgtqy55fbz" + strconv.Itoa(i),
			State:        s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_ALLOWED,
			Name:         "Example Plugin " + strconv.Itoa(i),
			Version:      "1.2.3",
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Capture initial snapshot, 1-item add delta, and 1-item update delta.
	streamCtx, streamCancel := context.WithCancel(ctx)
	strm := newWireCaptureStream[*s4wave_session.WatchPluginApprovalsResponse](streamCtx)
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- res.WatchPluginApprovals(&s4wave_session.WatchPluginApprovalsRequest{}, strm)
	}()
	first := waitFrameMatching(t, ctx, strm, doneCh, "initial plugin approvals", func(resp *s4wave_session.WatchPluginApprovalsResponse) bool {
		return resp.GetSnapshot() && len(resp.GetApprovals()) == n
	})
	if _, err := res.SetPluginApproval(ctx, &s4wave_session.SetPluginApprovalRequest{
		PluginId:     "org.example/plugin-extra",
		ManifestRoot: "bafybeigdyrzt5sfp7udm7hu76uh7y26nf3efuylqabf3oclgtqy55fbzextra",
		State:        s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_ALLOWED,
		Name:         "Example Plugin Extra",
		Version:      "1.2.3",
	}); err != nil {
		t.Fatal(err)
	}
	added := waitFrameMatching(t, ctx, strm, doneCh, "added plugin approval delta", func(resp *s4wave_session.WatchPluginApprovalsResponse) bool {
		return !resp.GetSnapshot() && len(resp.GetApprovals()) == 1
	})
	if _, err := res.SetPluginApproval(ctx, &s4wave_session.SetPluginApprovalRequest{
		PluginId:     "org.example/plugin-extra",
		ManifestRoot: "bafybeigdyrzt5sfp7udm7hu76uh7y26nf3efuylqabf3oclgtqy55fbzextra",
		State:        s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_TURNED_OFF,
		Name:         "Example Plugin Extra",
		Version:      "1.2.3",
	}); err != nil {
		t.Fatal(err)
	}
	updated := waitFrameMatching(t, ctx, strm, doneCh, "updated plugin approval delta", func(resp *s4wave_session.WatchPluginApprovalsResponse) bool {
		return !resp.GetSnapshot() && len(resp.GetApprovals()) == 1 &&
			resp.GetApprovals()[0].GetState() == s4wave_plugin_approval.PluginApprovalState_PluginApprovalState_TURNED_OFF
	})
	stopStream(t, ctx, streamCancel, doneCh)

	return wireWatchSample{
		watch:        "WatchPluginApprovals(delta)",
		items:        n,
		firstBytes:   first.wireBytes,
		addBytes:     added.wireBytes,
		updateBytes:  updated.wireBytes,
		deltaBytes:   updated.wireBytes,
		redundantPct: redundantPercent(updated.wireBytes, updated.wireBytes),
	}
}

// storageBackendCredential returns a valid redacted Secret descriptor for id.
func storageBackendCredential(accountID, id string) *s4wave_secret.Secret {
	return &s4wave_secret.Secret{
		Kind: s4wave_secret.SecretKindStorageCredential,
		Ref: &sobject.SharedObjectRef{
			ProviderResourceRef: &provider.ProviderResourceRef{
				Id:                "secret-" + id,
				ProviderId:        "local",
				ProviderAccountId: accountID,
			},
			BlockStoreId: "secret-" + id,
		},
	}
}

// measureWatchStorageBackends drives SessionResource.WatchStorageBackends
// across N storage backends and 1-item add/update/remove mutations.
func measureWatchStorageBackends(t *testing.T, n int) wireWatchSample {
	// Populate N storage backends in AccountSettingsStore.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	env := setupTestEnv(ctx, t)
	sessRef, _ := env.createSession(ctx, t)
	acc := env.accessAccount(ctx, t, sessRef)
	store := acc.GetAccountSettingsStore()
	ops := make([]*account_settings.AccountSettingsOp, 0, n)
	for i := range n {
		id := "backend-" + strconv.Itoa(i)
		ops = append(ops, &account_settings.AccountSettingsOp{
			Op: &account_settings.AccountSettingsOp_UpsertStorageBackend{
				UpsertStorageBackend: &account_settings.StorageBackend{
					Id:          id,
					DisplayName: "Bucket " + strconv.Itoa(i),
					S3: &account_settings.S3Location{
						Endpoint:     "s3.us-east-1.amazonaws.com",
						Bucket:       "spacewave-blocks-" + strconv.Itoa(i),
						ObjectPrefix: "accounts/01mb0kbg000000000000000000",
						Region:       "us-east-1",
					},
					Credential: storageBackendCredential(acc.GetAccountID(), id),
				},
			},
		})
	}
	if _, err := store.Commit(ctx, ops...); err != nil {
		t.Fatal(err)
	}
	res := env.buildSessionResource(ctx, t, sessRef)

	// Stream initial snapshot and 1-item add, update, and remove.
	streamCtx, streamCancel := context.WithCancel(ctx)
	strm := newWireCaptureStream[*s4wave_session.WatchStorageBackendsResponse](streamCtx)
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- res.WatchStorageBackends(&s4wave_session.WatchStorageBackendsRequest{}, strm)
	}()
	first := waitFrameMatching(t, ctx, strm, doneCh, "initial storage backends", func(resp *s4wave_session.WatchStorageBackendsResponse) bool {
		return len(resp.GetStorageBackends()) == n
	})
	if _, err := store.Commit(ctx, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_UpsertStorageBackend{
			UpsertStorageBackend: &account_settings.StorageBackend{
				Id:          "backend-extra",
				DisplayName: "Bucket Extra",
				S3: &account_settings.S3Location{
					Endpoint:     "s3.us-east-1.amazonaws.com",
					Bucket:       "spacewave-blocks-extra",
					ObjectPrefix: "accounts/01mb0kbg000000000000000000",
					Region:       "us-east-1",
				},
				Credential: storageBackendCredential(acc.GetAccountID(), "backend-extra"),
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	added := waitFrameMatching(t, ctx, strm, doneCh, "added storage backend", func(resp *s4wave_session.WatchStorageBackendsResponse) bool {
		return len(resp.GetStorageBackends()) == n+1
	})
	if _, err := store.Commit(ctx, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_UpsertStorageBackend{
			UpsertStorageBackend: &account_settings.StorageBackend{
				Id:          "backend-extra",
				DisplayName: "Bucket Extra Renamed",
				S3: &account_settings.S3Location{
					Endpoint:     "s3.us-east-1.amazonaws.com",
					Bucket:       "spacewave-blocks-extra",
					ObjectPrefix: "accounts/01mb0kbg000000000000000000",
					Region:       "us-east-1",
				},
				Credential: storageBackendCredential(acc.GetAccountID(), "backend-extra"),
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	updated := waitFrameMatching(t, ctx, strm, doneCh, "updated storage backend", func(resp *s4wave_session.WatchStorageBackendsResponse) bool {
		for _, b := range resp.GetStorageBackends() {
			if b.GetBackend().GetDisplayName() == "Bucket Extra Renamed" {
				return true
			}
		}
		return false
	})
	if _, err := store.Commit(ctx, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_RemoveStorageBackend{
			RemoveStorageBackend: &account_settings.RemoveStorageBackendOp{
				StorageBackendId: "backend-extra",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	removed := waitFrameMatching(t, ctx, strm, doneCh, "removed storage backend", func(resp *s4wave_session.WatchStorageBackendsResponse) bool {
		return len(resp.GetStorageBackends()) == n
	})
	stopStream(t, ctx, streamCancel, doneCh)

	// Measure the 1-entry delta size.
	var single *s4wave_session.StorageBackendInfo
	for _, b := range updated.msg.GetStorageBackends() {
		if b.GetBackend().GetId() == "backend-extra" {
			single = b
			break
		}
	}
	deltaBytes := mustMarshalLen(t, &s4wave_session.WatchStorageBackendsResponse{
		StorageBackends: []*s4wave_session.StorageBackendInfo{single},
	})
	return wireWatchSample{
		watch:        "WatchStorageBackends",
		items:        n,
		firstBytes:   first.wireBytes,
		addBytes:     added.wireBytes,
		updateBytes:  updated.wireBytes,
		removeBytes:  removed.wireBytes,
		deltaBytes:   deltaBytes,
		redundantPct: redundantPercent(updated.wireBytes, deltaBytes),
	}
}

// measureWatchSpaceBackups drives SessionResource.WatchSpaceBackups across N backups.
func measureWatchSpaceBackups(t *testing.T, n int) wireWatchSample {
	// Set up a Google Drive backend and N+1 Spaces for SpaceBackups.Set.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	env := setupTestEnv(ctx, t)
	sessRef, _ := env.createSession(ctx, t)
	acc := env.accessAccount(ctx, t, sessRef)
	if _, err := acc.GetAccountSettingsStore().Commit(ctx, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_UpsertStorageBackend{
			UpsertStorageBackend: &account_settings.StorageBackend{
				Id:          "gdrive-backup-0",
				DisplayName: "Google Drive Backup",
				Gdrive: &account_settings.GdriveLocation{
					RootFolderId: "1aBcDeFgHiJkLmNoPqRsTuVwXyZ",
					AccountLabel: "user@example.com",
				},
				Credential: storageBackendCredential(acc.GetAccountID(), "gdrive-backup-0"),
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	res := env.buildSessionResource(ctx, t, sessRef)
	for i := range n {
		name := "BackupSpace-" + strconv.Itoa(i)
		env.createSpaceOnAccount(ctx, t, acc, name)
		if _, err := res.SetSpaceBackup(ctx, &s4wave_session.SetSpaceBackupRequest{
			Backup: &account_settings.SpaceBackup{
				SpaceId:          "backupspace-" + strconv.Itoa(i) + "-id",
				StorageBackendId: "gdrive-backup-0",
				Automatic:        false,
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	env.createSpaceOnAccount(ctx, t, acc, "BackupSpace-Extra")

	// Capture initial snapshot, 1-item add, and 1-item config update over WatchSpaceBackups.
	streamCtx, streamCancel := context.WithCancel(ctx)
	strm := newWireCaptureStream[*account_settings.SpaceBackupList](streamCtx)
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- res.WatchSpaceBackups(&s4wave_session.WatchSpaceBackupsRequest{}, strm)
	}()
	first := waitFrameMatching(t, ctx, strm, doneCh, "initial space backups", func(resp *account_settings.SpaceBackupList) bool {
		return len(resp.GetBackups()) == n
	})
	setResp, err := res.SetSpaceBackup(ctx, &s4wave_session.SetSpaceBackupRequest{
		Backup: &account_settings.SpaceBackup{
			SpaceId:          "backupspace-extra-id",
			StorageBackendId: "gdrive-backup-0",
			Automatic:        false,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	added := waitFrameMatching(t, ctx, strm, doneCh, "added space backup", func(resp *account_settings.SpaceBackupList) bool {
		return len(resp.GetBackups()) == n+1
	})
	if _, err := res.SetSpaceBackup(ctx, &s4wave_session.SetSpaceBackupRequest{
		Backup: &account_settings.SpaceBackup{
			Id:                 setResp.GetBackup().GetId(),
			SpaceId:            "backupspace-extra-id",
			StorageBackendId:   "gdrive-backup-0",
			Automatic:          false,
			MinIntervalSeconds: 3600,
		},
	}); err != nil {
		t.Fatal(err)
	}
	updated := waitFrameMatching(t, ctx, strm, doneCh, "updated space backup", func(resp *account_settings.SpaceBackupList) bool {
		for _, b := range resp.GetBackups() {
			if b.GetBackup().GetId() == setResp.GetBackup().GetId() && b.GetBackup().GetMinIntervalSeconds() == 3600 {
				return true
			}
		}
		return false
	})
	stopStream(t, ctx, streamCancel, doneCh)

	// Measure the 1-entry delta size.
	var single *account_settings.SpaceBackupState
	for _, b := range updated.msg.GetBackups() {
		if b.GetBackup().GetId() == setResp.GetBackup().GetId() {
			single = b
			break
		}
	}
	deltaBytes := mustMarshalLen(t, &account_settings.SpaceBackupList{
		Backups: []*account_settings.SpaceBackupState{single},
	})
	return wireWatchSample{
		watch:        "WatchSpaceBackups",
		items:        n,
		firstBytes:   first.wireBytes,
		addBytes:     added.wireBytes,
		updateBytes:  updated.wireBytes,
		deltaBytes:   deltaBytes,
		redundantPct: redundantPercent(updated.wireBytes, deltaBytes),
	}
}

// measureWatchSyncStatusLocal drives SessionResource.WatchSyncStatus on a local
// account with N Spaces and measures the initial snapshot plus 1-Space add.
func measureWatchSyncStatusLocal(t *testing.T, n int) wireWatchSample {
	// Populate a local Session with N Spaces.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	env := setupTestEnv(ctx, t)
	sessRef, _ := env.createSession(ctx, t)
	acc := env.accessAccount(ctx, t, sessRef)
	for i := range n {
		env.createSpaceOnAccount(ctx, t, acc, "SyncSpace-"+strconv.Itoa(i))
	}
	res := env.buildSessionResource(ctx, t, sessRef)

	// Capture initial WatchSyncStatus snapshot and 1-Space addition.
	streamCtx, streamCancel := context.WithCancel(ctx)
	strm := newWireCaptureStream[*s4wave_session.WatchSyncStatusResponse](streamCtx)
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- res.WatchSyncStatus(&s4wave_session.WatchSyncStatusRequest{}, strm)
	}()
	first := waitFrameMatching(t, ctx, strm, doneCh, "initial sync status", func(resp *s4wave_session.WatchSyncStatusResponse) bool {
		return resp.SizeVT() > 0
	})
	env.createSpaceOnAccount(ctx, t, acc, "SyncSpace-Extra")
	var addBytes int
	select {
	case frame := <-strm.frames:
		addBytes = frame.wireBytes
	case <-time.After(150 * time.Millisecond):
		addBytes = first.wireBytes
	}
	stopStream(t, ctx, streamCancel, doneCh)

	return wireWatchSample{
		watch:        "WatchSyncStatus(local-idle)",
		items:        n,
		firstBytes:   first.wireBytes,
		addBytes:     addBytes,
		deltaBytes:   first.wireBytes,
		redundantPct: 0,
	}
}

// measureWatchSyncStatusProto measures exact WatchSyncStatusResponse wire bytes
// for an active cloud+peer replicating Session with N block stores and local
// copies when 1 Space advances its block counter.
func measureWatchSyncStatusProto(t *testing.T, n int) wireWatchSample {
	// Build realistic SyncBlockStoreStatus and SyncLocalCopyStatus lists of size N.
	blockStores := make([]*s4wave_session.SyncBlockStoreStatus, n)
	localCopies := make([]*s4wave_session.SyncLocalCopyStatus, n)
	for i := range n {
		soID := "01mb0kbg00000000000000" + strconv.Itoa(1000+i)
		blockStores[i] = &s4wave_session.SyncBlockStoreStatus{
			BlockStoreId:             soID,
			DirectHitCount:           uint64(i * 3),
			CloudHitCount:            uint64(i * 10),
			CacheHitCount:            uint64(i * 100),
			LastSource:               s4wave_session.SyncBlockSource_SyncBlockSource_CACHE,
			AcceptedCheckpointHeight: uint64(42 + i),
			CloudRemoteSequence:      uint64(42 + i),
			SharedObjectId:           soID,
		}
		localCopies[i] = &s4wave_session.SyncLocalCopyStatus{
			SharedObjectId: soID,
			DisplayName:    "Workspace Space " + strconv.Itoa(i),
			Blocks:         uint64(250 + i),
			Complete:       i%4 != 0,
		}
	}
	base := &s4wave_session.WatchSyncStatusResponse{
		Cloud: &s4wave_session.SyncCloudProgress{
			ActiveStoreCount: uint32(n),
			BlockStores:      blockStores,
		},
		Peer: &s4wave_session.SyncPeerProgress{
			ActivePeerCount: 2,
			LocalCopies:     localCopies,
			Peers: []*s4wave_session.SyncPeerTransferStatus{
				{PeerId: "12D3KooWQzFpkmTVdmiDGjKDFU21BjMr45MpcG5nsLYtTPXG8KyE", UploadedBytes: 102400, DownloadedBytes: 204800},
				{PeerId: "12D3KooWGDrDbXYMp5uUyZXu3v4JTgZjt5DemGfgA8PNoWbEs7Zt", UploadedBytes: 51200, DownloadedBytes: 409600},
			},
		},
	}
	firstBytes := mustMarshalLen(t, base)

	// Tick 1 Space checkpoint height and block count and measure full vs 1-entry delta.
	updated := base.CloneVT()
	updated.Cloud.BlockStores[0].AcceptedCheckpointHeight++
	updated.Cloud.BlockStores[0].CloudRemoteSequence++
	updated.Peer.LocalCopies[0].Blocks++
	updateBytes := mustMarshalLen(t, updated)
	deltaBytes := mustMarshalLen(t, &s4wave_session.WatchSyncStatusResponse{
		Cloud: &s4wave_session.SyncCloudProgress{
			ActiveStoreCount: uint32(n),
			BlockStores:      []*s4wave_session.SyncBlockStoreStatus{updated.Cloud.BlockStores[0]},
		},
		Peer: &s4wave_session.SyncPeerProgress{
			ActivePeerCount: 2,
			LocalCopies:     []*s4wave_session.SyncLocalCopyStatus{updated.Peer.LocalCopies[0]},
		},
	})
	return wireWatchSample{
		watch:        "WatchSyncStatus(active-sync)",
		items:        n,
		firstBytes:   firstBytes,
		addBytes:     updateBytes,
		updateBytes:  updateBytes,
		deltaBytes:   deltaBytes,
		redundantPct: redundantPercent(updateBytes, deltaBytes),
	}
}

// measureWatchTransferProgressProto measures WatchTransferProgressResponse wire
// bytes across N Spaces when 1 Space increments its BlocksCopied counter.
func measureWatchTransferProgressProto(t *testing.T, n int) wireWatchSample {
	// Build a TransferState with N Spaces in progress.
	spaces := make([]*provider_transfer.SpaceTransferState, n)
	for i := range n {
		meta, err := space.NewSharedObjectMeta("Transfer Space " + strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		spaces[i] = &provider_transfer.SpaceTransferState{
			SharedObjectId: "01mb0kbg00000000000000" + strconv.Itoa(2000+i),
			Phase:          provider_transfer.TransferPhase_TransferPhase_COPYING_BLOCKS,
			BlocksCopied:   uint64(100 + i),
			Meta:           meta,
		}
	}
	base := &s4wave_session.WatchTransferProgressResponse{
		State: &provider_transfer.TransferState{
			Mode:               provider_transfer.TransferMode_TransferMode_MIGRATE,
			Phase:              provider_transfer.TransferPhase_TransferPhase_COPYING_BLOCKS,
			SourceSessionIndex: 1,
			TargetSessionIndex: 2,
			Spaces:             spaces,
		},
	}
	firstBytes := mustMarshalLen(t, base)

	// Increment 1 Space copied block count and compare full snapshot vs 1-Space delta.
	updated := base.CloneVT()
	updated.State.Spaces[0].BlocksCopied++
	updateBytes := mustMarshalLen(t, updated)
	deltaBytes := mustMarshalLen(t, &s4wave_session.WatchTransferProgressResponse{
		State: &provider_transfer.TransferState{
			Mode:               updated.State.Mode,
			Phase:              updated.State.Phase,
			SourceSessionIndex: 1,
			TargetSessionIndex: 2,
			Spaces:             []*provider_transfer.SpaceTransferState{updated.State.Spaces[0]},
		},
	})
	return wireWatchSample{
		watch:        "WatchTransferProgress",
		items:        n,
		firstBytes:   firstBytes,
		addBytes:     updateBytes,
		updateBytes:  updateBytes,
		deltaBytes:   deltaBytes,
		redundantPct: redundantPercent(updateBytes, deltaBytes),
	}
}

// measureWatchTransferProgressLive runs a real StartTransfer + WatchTransferProgress
// stream over N Spaces and logs total frames and wire bytes.
func measureWatchTransferProgressLive(t *testing.T, n int) {
	// Populate a source Session with N Spaces and start a real local-to-local mirror.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	env := setupTestEnv(ctx, t)
	srcRef, srcIdx := env.createSession(ctx, t)
	srcAcc := env.accessAccount(ctx, t, srcRef)
	for i := range n {
		env.createSpaceOnAccount(ctx, t, srcAcc, "MoveSpace-"+strconv.Itoa(i))
	}
	tgtRef, tgtIdx := env.createSession(ctx, t)
	_ = env.accessAccount(ctx, t, tgtRef)
	res := env.buildSessionResource(ctx, t, tgtRef)
	if _, err := res.StartTransfer(ctx, &s4wave_session.StartTransferRequest{
		SourceSessionIndex: srcIdx,
		TargetSessionIndex: tgtIdx,
		Mode:               provider_transfer.TransferMode_TransferMode_MIRROR,
	}); err != nil {
		t.Fatal(err)
	}

	// Capture every WatchTransferProgress frame until the transfer completes.
	strm := newWireCaptureStream[*s4wave_session.WatchTransferProgressResponse](ctx)
	if err := res.WatchTransferProgress(&s4wave_session.WatchTransferProgressRequest{}, strm); err != nil {
		t.Fatal(err)
	}
	frames := len(strm.frames)
	totalBytes := 0
	maxFrame := 0
	for range frames {
		frame := <-strm.frames
		totalBytes += frame.wireBytes
		if frame.wireBytes > maxFrame {
			maxFrame = frame.wireBytes
		}
	}
	t.Logf("TRANSFER_LIVE watch=WatchTransferProgress N=%d frames=%d total_bytes=%dB max_frame=%dB", n, frames, totalBytes, maxFrame)
}

// measureWatchOrganizationsProto measures WatchOrganizationsResponse wire bytes
// at N organizations on 1-item add, rename, and remove.
func measureWatchOrganizationsProto(t *testing.T, n int) wireWatchSample {
	// Build N OrganizationInfo entries with 3 Space IDs each.
	orgs := make([]*s4wave_provider_spacewave.OrganizationInfo, n)
	for i := range n {
		orgs[i] = &s4wave_provider_spacewave.OrganizationInfo{
			Id:               "01mb0kbg00000000000000" + strconv.Itoa(3000+i),
			DisplayName:      "Organization " + strconv.Itoa(i),
			Role:             "org:member",
			BillingAccountId: "01mb0kbg000000000000009999",
			SpaceIds: []string{
				"01mb0kbg00000000000010" + strconv.Itoa(1000+i),
				"01mb0kbg00000000000020" + strconv.Itoa(1000+i),
				"01mb0kbg00000000000030" + strconv.Itoa(1000+i),
			},
		}
	}
	base := &s4wave_provider_spacewave.WatchOrganizationsResponse{Organizations: orgs}
	firstBytes := mustMarshalLen(t, base)

	// Measure 1-org add, 1-org rename, and 1-org remove.
	extra := &s4wave_provider_spacewave.OrganizationInfo{
		Id:               "01mb0kbg000000000000009000",
		DisplayName:      "Organization Extra",
		Role:             "org:owner",
		BillingAccountId: "01mb0kbg000000000000009999",
		SpaceIds:         []string{"01mb0kbg000000000000900001"},
	}
	added := base.CloneVT()
	added.Organizations = append(added.Organizations, extra)
	addBytes := mustMarshalLen(t, added)
	updated := base.CloneVT()
	updated.Organizations[0].DisplayName = "Organization 0 Renamed"
	updateBytes := mustMarshalLen(t, updated)
	removed := &s4wave_provider_spacewave.WatchOrganizationsResponse{Organizations: orgs[:n-1]}
	removeBytes := mustMarshalLen(t, removed)
	deltaBytes := mustMarshalLen(t, &s4wave_provider_spacewave.WatchOrganizationsResponse{
		Organizations: []*s4wave_provider_spacewave.OrganizationInfo{updated.Organizations[0]},
	})
	return wireWatchSample{
		watch:        "WatchOrganizations",
		items:        n,
		firstBytes:   firstBytes,
		addBytes:     addBytes,
		updateBytes:  updateBytes,
		removeBytes:  removeBytes,
		deltaBytes:   deltaBytes,
		redundantPct: redundantPercent(updateBytes, deltaBytes),
	}
}

// measureWatchOrganizationStateProto measures WatchOrganizationStateResponse
// wire bytes for an org with N members, N spaces, and 10 invites on 1-member update.
func measureWatchOrganizationStateProto(t *testing.T, n int) wireWatchSample {
	// Build realistic org member, space, and invite lists.
	members := make([]*s4wave_provider_spacewave.OrgMemberInfo, n)
	spaces := make([]*s4wave_provider_spacewave.OrgSpaceInfo, n)
	for i := range n {
		members[i] = &s4wave_provider_spacewave.OrgMemberInfo{
			Id:        "01mb0kbg00000000000000" + strconv.Itoa(4000+i),
			SubjectId: "01mb0kbg00000000000000" + strconv.Itoa(5000+i),
			RoleId:    "org:member",
			CreatedAt: 1766990000000 + int64(i),
			EntityId:  "member" + strconv.Itoa(i),
		}
		spaces[i] = &s4wave_provider_spacewave.OrgSpaceInfo{
			Id:          "01mb0kbg00000000000000" + strconv.Itoa(6000+i),
			DisplayName: "Org Space " + strconv.Itoa(i),
			ObjectType:  "space",
		}
	}
	invites := make([]*s4wave_provider_spacewave.OrgInviteInfo, 10)
	for i := range 10 {
		invites[i] = &s4wave_provider_spacewave.OrgInviteInfo{
			Id:        "01mb0kbg00000000000000" + strconv.Itoa(7000+i),
			Type:      "link",
			Token:     "inv_0123456789abcdef0123456789abcdef",
			Uses:      1,
			MaxUses:   10,
			ExpiresAt: 1767594800000,
		}
	}
	base := &s4wave_provider_spacewave.WatchOrganizationStateResponse{
		Organization: &s4wave_provider_spacewave.OrganizationInfo{
			Id:               "01mb0kbg000000000000003000",
			DisplayName:      "Acme Robotics",
			Role:             "org:owner",
			BillingAccountId: "01mb0kbg000000000000009999",
		},
		Members: members,
		Spaces:  spaces,
		Invites: invites,
	}
	firstBytes := mustMarshalLen(t, base)

	// Change 1 member role and measure full snapshot vs 1-member delta.
	added := base.CloneVT()
	added.Members = append(added.Members, &s4wave_provider_spacewave.OrgMemberInfo{
		Id:        "01mb0kbg000000000000004999",
		SubjectId: "01mb0kbg000000000000005999",
		RoleId:    "org:member",
		CreatedAt: 1766999999000,
		EntityId:  "member-extra",
	})
	addBytes := mustMarshalLen(t, added)
	updated := base.CloneVT()
	updated.Members[0].RoleId = "org:admin"
	updateBytes := mustMarshalLen(t, updated)
	removed := base.CloneVT()
	removed.Members = removed.Members[:n-1]
	removeBytes := mustMarshalLen(t, removed)
	deltaBytes := mustMarshalLen(t, &s4wave_provider_spacewave.WatchOrganizationStateResponse{
		Members: []*s4wave_provider_spacewave.OrgMemberInfo{updated.Members[0]},
	})
	return wireWatchSample{
		watch:        "WatchOrganizationState",
		items:        n,
		firstBytes:   firstBytes,
		addBytes:     addBytes,
		updateBytes:  updateBytes,
		removeBytes:  removeBytes,
		deltaBytes:   deltaBytes,
		redundantPct: redundantPercent(updateBytes, deltaBytes),
	}
}

// measureWatchTargetedInvitationsProto measures ListTargetedInvitationsResponse
// wire bytes across N invitations with signed envelopes.
func measureWatchTargetedInvitationsProto(t *testing.T, n int) wireWatchSample {
	// Build N TargetedInvitationInfo records including signed invitation envelopes.
	invitations := make([]*s4wave_provider_spacewave.TargetedInvitationInfo, n)
	for i := range n {
		invitations[i] = &s4wave_provider_spacewave.TargetedInvitationInfo{
			Id:                 "01mb0kbg00000000000000" + strconv.Itoa(8000+i),
			ActorAccountId:     "01mb0kbg000000000000001001",
			TargetAccountId:    "01mb0kbg000000000000001002",
			TargetEntityId:     "recipient",
			TargetEntityUuid:   "550e8400-e29b-41d4-a716-446655440000",
			TargetAccountEpoch: 1,
			Purpose:            s4wave_provider_spacewave.TargetedInvitePurpose_TARGETED_INVITE_PURPOSE_SPACE,
			ContextId:          "01mb0kbg00000000000000" + strconv.Itoa(6000+i),
			Role:               "space:editor",
			Status:             "pending",
			EnvelopeHash:       "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			Envelope: &s4wave_provider_spacewave.TargetedInvitationEnvelope{
				SchemaVersion:      1,
				Purpose:            s4wave_provider_spacewave.TargetedInvitePurpose_TARGETED_INVITE_PURPOSE_SPACE,
				ContextId:          "01mb0kbg00000000000000" + strconv.Itoa(6000+i),
				ActorAccountId:     "01mb0kbg000000000000001001",
				SignerPeerId:       "12D3KooWQzFpkmTVdmiDGjKDFU21BjMr45MpcG5nsLYtTPXG8KyE",
				TargetAccountId:    "01mb0kbg000000000000001002",
				TargetEntityId:     "recipient",
				TargetEntityUuid:   "550e8400-e29b-41d4-a716-446655440000",
				TargetAccountEpoch: 1,
				Role:               "space:editor",
				ExpiresAt:          1767594800000,
				Nonce:              make([]byte, 16),
				Payload:            make([]byte, 192),
				Signature:          make([]byte, 64),
			},
			CreatedAt: 1766990000000 + int64(i),
			UpdatedAt: 1766990000000 + int64(i),
			ExpiresAt: 1767594800000,
		}
	}
	base := &s4wave_provider_spacewave.ListTargetedInvitationsResponse{Invitations: invitations}
	firstBytes := mustMarshalLen(t, base)

	// Measure 1-invitation add, status transition, and removal.
	added := base.CloneVT()
	added.Invitations = append(added.Invitations, invitations[0].CloneVT())
	added.Invitations[n].Id = "01mb0kbg000000000000008999"
	addBytes := mustMarshalLen(t, added)
	updated := base.CloneVT()
	updated.Invitations[0].Status = "accepted"
	updateBytes := mustMarshalLen(t, updated)
	removed := &s4wave_provider_spacewave.ListTargetedInvitationsResponse{Invitations: invitations[:n-1]}
	removeBytes := mustMarshalLen(t, removed)
	deltaBytes := mustMarshalLen(t, &s4wave_provider_spacewave.ListTargetedInvitationsResponse{
		Invitations: []*s4wave_provider_spacewave.TargetedInvitationInfo{updated.Invitations[0]},
	})
	return wireWatchSample{
		watch:        "WatchTargetedInvitations",
		items:        n,
		firstBytes:   firstBytes,
		addBytes:     addBytes,
		updateBytes:  updateBytes,
		removeBytes:  removeBytes,
		deltaBytes:   deltaBytes,
		redundantPct: redundantPercent(updateBytes, deltaBytes),
	}
}

// measureWatchEmailsProto measures WatchEmailsResponse wire bytes across N emails.
func measureWatchEmailsProto(t *testing.T, n int) wireWatchSample {
	// Build N EmailInfo entries.
	emails := make([]*s4wave_provider_spacewave.EmailInfo, n)
	for i := range n {
		emails[i] = &s4wave_provider_spacewave.EmailInfo{
			Email:    "user" + strconv.Itoa(i) + "@example.com",
			Verified: i == 0,
			Source:   "manual",
			Primary:  i == 0,
		}
	}
	base := &s4wave_provider_spacewave.WatchEmailsResponse{Emails: emails}
	firstBytes := mustMarshalLen(t, base)

	// Measure 1-email add, verify, and remove.
	added := base.CloneVT()
	added.Emails = append(added.Emails, &s4wave_provider_spacewave.EmailInfo{
		Email:  "extra@example.com",
		Source: "manual",
	})
	addBytes := mustMarshalLen(t, added)
	updated := base.CloneVT()
	updated.Emails[1].Verified = true
	updateBytes := mustMarshalLen(t, updated)
	removed := &s4wave_provider_spacewave.WatchEmailsResponse{Emails: emails[:n-1]}
	removeBytes := mustMarshalLen(t, removed)
	deltaBytes := mustMarshalLen(t, &s4wave_provider_spacewave.WatchEmailsResponse{
		Emails: []*s4wave_provider_spacewave.EmailInfo{updated.Emails[1]},
	})
	return wireWatchSample{
		watch:        "WatchEmails",
		items:        n,
		firstBytes:   firstBytes,
		addBytes:     addBytes,
		updateBytes:  updateBytes,
		removeBytes:  removeBytes,
		deltaBytes:   deltaBytes,
		redundantPct: redundantPercent(updateBytes, deltaBytes),
	}
}

// measureStatusListWatchesLive drives SystemStatusService WatchControllers and
// WatchDirectives on the real testbed bus with 10 mounted Spaces so the bus
// carries a realistic live controller and directive count.
func measureStatusListWatchesLive(t *testing.T) {
	// Populate a real Session with 10 mounted Spaces on the testbed bus.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	env := setupTestEnv(ctx, t)
	sessRef, _ := env.createSession(ctx, t)
	acc := env.accessAccount(ctx, t, sessRef)
	for i := range 10 {
		id := "status-space-" + strconv.Itoa(i)
		createSpaceWithIndexObjectType(ctx, t, env, acc, id, "StatusSpace-"+strconv.Itoa(i), "", "")
	}
	sess, sessRel, err := session.ExMountSession(ctx, env.tb.Bus, sessRef, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sessRel.Release()
	statusRes := session_status.NewStatusResourceWithSession(env.tb.Bus, sess, nil)

	// Measure WatchControllers initial snapshot and 1-controller addition.
	ctrlCtx, ctrlCancel := context.WithCancel(ctx)
	ctrlStrm := newWireCaptureStream[*s4wave_status.WatchControllersResponse](ctrlCtx)
	ctrlDone := make(chan error, 1)
	go func() {
		ctrlDone <- statusRes.WatchControllers(&s4wave_status.WatchControllersRequest{}, ctrlStrm)
	}()
	ctrlFirst := waitFrameMatching(t, ctx, ctrlStrm, ctrlDone, "initial controllers", func(resp *s4wave_status.WatchControllersResponse) bool {
		return resp.GetControllerCount() > 0
	})
	approvals := plugin_approval.NewApprovals(env.tb.Bus, env.tb.EngineVolumeID, "status-probe-approvals")
	relAddedCtrl, err := env.tb.Bus.AddController(ctx, plugin_approval.NewController(env.tb.Logger, approvals), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctrlNext := waitFrameMatching(t, ctx, ctrlStrm, ctrlDone, "added controller", func(resp *s4wave_status.WatchControllersResponse) bool {
		return resp.GetControllerCount() >= ctrlFirst.msg.GetControllerCount()+1
	})
	relAddedCtrl()
	stopStream(t, ctx, ctrlCancel, ctrlDone)
	ctrlDelta := mustMarshalLen(t, &s4wave_status.WatchControllersResponse{
		Controllers:     []*s4wave_status.ControllerInfo{ctrlNext.msg.GetControllers()[0]},
		ControllerCount: ctrlNext.msg.GetControllerCount(),
	})
	t.Logf(
		"STATUS_LIVE watch=WatchControllers N=%d first=%dB add=%dB delta=%dB redundant=%.1f%%",
		ctrlFirst.msg.GetControllerCount(),
		ctrlFirst.wireBytes,
		ctrlNext.wireBytes,
		ctrlDelta,
		redundantPercent(ctrlNext.wireBytes, ctrlDelta),
	)

	// Measure WatchDirectives initial snapshot and 1-directive addition.
	dirCtx, dirCancel := context.WithCancel(ctx)
	dirStrm := newWireCaptureStream[*s4wave_status.WatchDirectivesResponse](dirCtx)
	dirDone := make(chan error, 1)
	go func() {
		dirDone <- statusRes.WatchDirectives(&s4wave_status.WatchDirectivesRequest{}, dirStrm)
	}()
	dirFirst := waitFrameMatching(t, ctx, dirStrm, dirDone, "initial directives", func(resp *s4wave_status.WatchDirectivesResponse) bool {
		return resp.GetDirectiveCount() > 0
	})
	_, addedDirRef, err := env.tb.Bus.AddDirective(ctx, plugin_approval.NewLookupPluginApprovals(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dirNext := waitFrameMatching(t, ctx, dirStrm, dirDone, "added directive", func(resp *s4wave_status.WatchDirectivesResponse) bool {
		return resp.GetDirectiveCount() >= dirFirst.msg.GetDirectiveCount()+1
	})
	addedDirRef.Release()
	stopStream(t, ctx, dirCancel, dirDone)
	dirDelta := mustMarshalLen(t, &s4wave_status.WatchDirectivesResponse{
		Directives:     []*s4wave_status.DirectiveInfo{dirNext.msg.GetDirectives()[0]},
		DirectiveCount: dirNext.msg.GetDirectiveCount(),
	})
	t.Logf(
		"STATUS_LIVE watch=WatchDirectives N=%d first=%dB add=%dB delta=%dB redundant=%.1f%%",
		dirFirst.msg.GetDirectiveCount(),
		dirFirst.wireBytes,
		dirNext.wireBytes,
		dirDelta,
		redundantPercent(dirNext.wireBytes, dirDelta),
	)
}

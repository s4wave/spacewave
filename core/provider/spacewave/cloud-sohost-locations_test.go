package provider_spacewave

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aperturerobotics/util/ccontainer"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/sirupsen/logrus"
)

// TestCloudSOHostAwaitsLocations checks the visibility gate on
// catalog_sequence. With catalog_push off a state is visible at once. With it
// on, a state stays invisible while the manifest lags and its pull fails,
// becomes visible once a pushed page covers it with no SyncPull, and a zero
// sequence requires nothing.
func TestCloudSOHostAwaitsLocations(t *testing.T) {
	// Load rejoin fixtures for one owner, and a state needing catalog seq 5.
	const accountID = "acct-await-locations"
	soID := testSharedObjectID
	entityPriv, _ := generateTestKeypair(t)
	ownerPriv, ownerPID := generateTestKeypair(t)
	state, chainResp, _, _ := buildRejoinTestFixtures(t, soID, accountID, ownerPriv, ownerPID, entityPriv, 1)
	stateMsg := func(catalogSeq uint64) *api.SOStateMessage {
		return &api.SOStateMessage{
			Seqno:           1,
			ConfigChain:     chainResp,
			CatalogSequence: catalogSeq,
			Content:         &api.SOStateMessage_Snapshot{Snapshot: state},
		}
	}
	var stateData []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/sobject/"+soID+"/state" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(stateData)
	}))
	defer srv.Close()

	// newHost builds a host whose sync controller fails every SyncPull.
	newHost := func(catalogPush bool) (*cloudSOHost, pushedTestController) {
		c := newPushedTestController(t, catalogPush, func(uint64) *packfile.PullResponse { return nil })
		host := &cloudSOHost{
			le:                  logrus.New().WithField("test", t.Name()),
			client:              NewSessionClient(http.DefaultClient, srv.URL, DefaultSigningEnvPrefix, ownerPriv, ownerPID.String()),
			soID:                soID,
			soHost:              sobject.NewSOHost(nil, nil, nil, soID),
			privKey:             ownerPriv,
			peerID:              ownerPID,
			stateCtr:            ccontainer.NewCContainer[*sobject.SOState](nil),
			lastConfigChainHash: state.GetConfig().GetConfigChainHash(),
			syncer:              c.syncController,
		}
		attachTestVerifiedStore(host)
		return host, c
	}
	ctx := context.Background()

	// Flag off: an uncovered state is visible at once, with no pull.
	stateData = mustMarshalVT(t, stateMsg(5))
	host, c := newHost(false)
	if err := host.pullState(ctx, SeedReasonColdSeed); err != nil {
		t.Fatalf("flag off: pull state: %v", err)
	}
	if host.stateCtr.GetValue() == nil || c.pulls.Load() != 0 {
		t.Fatalf("flag off: visible=%v pulls=%d, want visible with 0 pulls", host.stateCtr.GetValue() != nil, c.pulls.Load())
	}

	// Flag on: an uncovered state whose manifest pull fails stays invisible,
	// on the pull path and the inline path.
	host, c = newHost(true)
	if err := host.pullState(ctx, SeedReasonColdSeed); err == nil {
		t.Fatal("flag on: pull of an uncovered state succeeded with a failing catalog")
	}
	if host.applyInlineState(ctx, stateMsg(5)) {
		t.Fatal("flag on: inline uncovered state applied with a failing catalog")
	}
	if host.stateCtr.GetValue() != nil {
		t.Fatal("flag on: uncovered state became visible")
	}

	// A pushed page that covers it makes it visible with no further pull.
	pulls := c.pulls.Load()
	c.push(0, 5, &packfile.PackfileEntry{Id: "a", Sequence: 5})
	if !host.applyInlineState(ctx, stateMsg(5)) {
		t.Fatal("flag on: covered inline state did not apply")
	}
	if host.stateCtr.GetValue() == nil || c.pulls.Load() != pulls {
		t.Fatalf("flag on: visible=%v pulls=%d, want visible with %d pulls", host.stateCtr.GetValue() != nil, c.pulls.Load(), pulls)
	}

	// A zero sequence requires nothing, even with a failing catalog.
	stateData = mustMarshalVT(t, stateMsg(0))
	host, c = newHost(true)
	if err := host.pullState(ctx, SeedReasonColdSeed); err != nil {
		t.Fatalf("zero sequence: pull state: %v", err)
	}
	if host.stateCtr.GetValue() == nil || c.pulls.Load() != 0 {
		t.Fatalf("zero sequence: visible=%v pulls=%d, want visible with 0 pulls", host.stateCtr.GetValue() != nil, c.pulls.Load())
	}
}

package provider_local

import (
	"context"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/core/provider/local/peersync"
	"github.com/s4wave/spacewave/db/block"
)

// testPeers is what the peers offer a test's reads.
type testPeers struct {
	// store reads every bucket from the peers, or is nil.
	store block.StoreOps
	// status is how ready the peers are.
	status peersync.Status
}

// testPeerStores offers what the test last set.
type testPeerStores struct {
	*ccontainer.CContainer[testPeers]
}

// newTestPeerStores offers peers.
func newTestPeerStores(peers testPeers) testPeerStores {
	return testPeerStores{ccontainer.NewCContainer(peers)}
}

// servingPeers offers a running store.
func servingPeers(store block.StoreOps) testPeerStores {
	return newTestPeerStores(testPeers{store: store, status: peersync.StatusRunning})
}

// Store implements peerStores.
func (p testPeerStores) Store(string) block.StoreOps {
	return p.GetValue().store
}

// Status implements peerStores.
func (p testPeerStores) Status() peersync.Status {
	return p.GetValue().status
}

// WaitStore implements peerStores.
func (p testPeerStores) WaitStore(ctx context.Context, _ string) block.StoreOps {
	peers, err := p.WaitValueWithValidator(ctx, func(peers testPeers) (bool, error) {
		return peers.store != nil || peers.status == peersync.StatusNotNeeded, nil
	}, nil)
	if err != nil {
		return nil
	}
	return peers.store
}

// _ is a type assertion
var _ peerStores = testPeerStores{}

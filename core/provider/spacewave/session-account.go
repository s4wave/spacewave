package provider_spacewave

import (
	"context"
	"net/http"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/refcount"
	provider_gccleanup "github.com/s4wave/spacewave/core/provider/gccleanup"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// sessionAccountTimeout bounds each cloud request of a session-only account,
// whole body included, so a stalled cloud fails the request instead of
// holding its caller.
const sessionAccountTimeout = 2 * time.Minute

// NewSessionAccount returns the account accountID as reached through the
// cloud at endpoint with the session key priv. It is the entry point for a
// session-only account: it holds no volume and no bus, so it serves the
// account's shared object API, such as a transfer target, but cannot mount
// Spaces.
func NewSessionAccount(le *logrus.Entry, endpoint, accountID string, priv crypto.PrivKey) (*ProviderAccount, error) {
	// Build the provider for the endpoint.
	pid, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		return nil, err
	}
	conf := &Config{Endpoint: endpoint}
	prov := NewProvider(le, nil, conf, NewProviderInfo("spacewave"), nil, nil)

	// Build the account with its session client, shared object trackers and
	// cleanup runner.
	acc := &ProviderAccount{
		le:        le,
		accountID: accountID,
		p:         prov,
		conf:      conf,
		sfs:       prov.sfs,
		soListCtr: ccontainer.NewCContainer[*sobject.SharedObjectList](nil),
	}
	acc.initCloudCaches()
	signer := newSessionSigner("", pid, 0, priv, nil)
	cli := &http.Client{Transport: prov.httpCli.Transport, Timeout: sessionAccountTimeout}
	acc.sessionClient = newSessionClientFromSigner(cli, endpoint, DefaultSigningEnvPrefix, signer, &acc.recoveryKeypairs)
	acc.sobjects = keyed.NewKeyedRefCountWithLogger(acc.buildSharedObjectTracker, le)
	acc.gcCleanupRunner = provider_gccleanup.NewRunner(
		le.WithField("component", "gc-cleanup-runner"),
		"GC swept nodes after provider account cleanup",
		acc.collectGCRootlessBlocks,
	)

	// Start resolving the shared object list on demand.
	acc.soListRc = refcount.NewRefCount(nil, true, nil, nil, acc.resolveSharedObjectList)
	_ = acc.soListRc.SetContext(context.Background())
	return acc, nil
}

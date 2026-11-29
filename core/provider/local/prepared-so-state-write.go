package provider_local

import (
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/kvtx"
)

// preparedSOStateWrite encodes a peer candidate's complete atomic mutation.
type preparedSOStateWrite struct {
	// version is the immutable accepted version preparation read.
	version sobject.SOStateVersion
	// writes contains encoded state, history and private read retention changes.
	writes *kvtx.PreparedWrites
	// token is the state token the prepared delta writes.
	token []byte
}

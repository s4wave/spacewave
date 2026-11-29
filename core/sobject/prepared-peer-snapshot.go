package sobject

import "context"

// PreparedPeerSnapshot holds a verified result and its conditional persistence.
// Commit stores nothing when its captured version or mount is no longer current.
type PreparedPeerSnapshot struct {
	// commit applies the prepared mutation only over its captured version.
	commit func(context.Context) error
	// result is returned after a successful commit, including proven revocation.
	result error
}

// Commit conditionally accepts the prepared result. Cancellation before entry
// stores nothing; a commit with an uncertain outcome returns ErrStateWriteUnknown.
func (p *PreparedPeerSnapshot) Commit(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := p.commit(ctx); err != nil {
		return err
	}
	return p.result
}

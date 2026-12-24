package sobject

import "slices"

// DropFormerReaderGrants drops, from every key epoch, the grants of peers that
// may not read under the held config. The state must not be shared.
//
// The Cloud server stores a removal with the current epoch alone, so it goes on
// serving the removed peer's grants in the older ones. They give away nothing:
// the peer held those keys while it could read.
func (s *SOState) DropFormerReaderGrants() {
	// Find the peers that may read.
	readers := make(map[string]struct{}, len(s.GetConfig().GetParticipants()))
	for _, p := range s.GetConfig().GetParticipants() {
		if CanReadState(p.GetRole()) {
			readers[p.GetPeerId()] = struct{}{}
		}
	}

	// Keep only their grants.
	for _, epoch := range s.GetKeyEpochs() {
		epoch.Grants = slices.DeleteFunc(epoch.Grants, func(grant *SOGrant) bool {
			_, ok := readers[grant.GetPeerId()]
			return !ok
		})
	}
}

// SettleServedGrants prepares the key epochs of a state another replica served
// for Validate and for the check of each grant's authority. The state must not
// be shared, and held is what this replica accepted before, or nil.
//
// It drops the grants of former readers. A grant whose signer the config no
// longer authorizes stays only when held has the same one. Otherwise the grant
// that held has for the same peer and epoch replaces it, if its signer is still
// authorized: a removal wraps the keys a removed owner had granted again, but
// posts only the current epoch. Without one the grant is dropped, so no key is
// ever taken from a signer without authority.
//
// It verifies no signature, so the caller must still validate the state. It
// reads the signer of each grant that held does not have.
func (s *SOState) SettleServedGrants(held *SOState) error {
	// Drop the grants nobody may use.
	s.DropFormerReaderGrants()

	// Settle each remaining grant that is new here.
	cfg := s.GetConfig()
	for _, epoch := range s.GetKeyEpochs() {
		heldEpoch := held.GetKeyEpoch(epoch.GetEpoch())
		kept := epoch.Grants[:0]
		for _, grant := range epoch.Grants {
			// Keep a grant this replica accepted before.
			heldGrant := heldEpoch.FindGrant(grant.GetPeerId())
			if heldGrant != nil && heldGrant.EqualVT(grant) {
				kept = append(kept, grant)
				continue
			}

			// Keep one whose named signer has authority.
			authorized, err := grant.namesAuthorizedSigner(cfg)
			if err != nil {
				return err
			}
			if authorized {
				kept = append(kept, grant)
				continue
			}

			// Fall back to the held grant.
			if heldGrant == nil {
				continue
			}
			if authorized, err = heldGrant.namesAuthorizedSigner(cfg); err != nil {
				return err
			}
			if authorized {
				kept = append(kept, heldGrant.CloneVT())
			}
		}
		clear(epoch.Grants[len(kept):])
		epoch.Grants = kept
	}
	return nil
}

// GrantsMissingFrom returns, for each key epoch that both states have, the
// grants of s to peers that other grants nothing. An epoch only s has is left
// out, since other may have refused the rotation that made it. The result
// shares the grants of s, so the caller must not change them.
func (s *SOState) GrantsMissingFrom(other *SOState) []*SOKeyEpoch {
	var missing []*SOKeyEpoch
	for _, epoch := range s.GetKeyEpochs() {
		// Collect the grants to peers without one in the other's epoch.
		otherEpoch := other.GetKeyEpoch(epoch.GetEpoch())
		if otherEpoch == nil {
			continue
		}
		var grants []*SOGrant
		for _, grant := range epoch.GetGrants() {
			if otherEpoch.FindGrant(grant.GetPeerId()) == nil {
				grants = append(grants, grant)
			}
		}

		// Return them under their epoch.
		if len(grants) != 0 {
			missing = append(missing, &SOKeyEpoch{
				Epoch:            epoch.GetEpoch(),
				ConfigChainSeqno: epoch.GetConfigChainSeqno(),
				Grants:           grants,
			})
		}
	}
	return missing
}

// namesAuthorizedSigner reports whether cfg authorizes the signer the grant
// names. It does not verify the signature.
func (g *SOGrant) namesAuthorizedSigner(cfg *SharedObjectConfig) (bool, error) {
	_, signer, err := g.GetSignature().Signer()
	if err != nil {
		return false, err
	}
	return g.validateSigner(signer.String(), cfg) == nil, nil
}

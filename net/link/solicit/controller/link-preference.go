package link_solicit_controller

import (
	"bytes"

	"github.com/s4wave/spacewave/net/link"
)

// readyLinkLocked reports whether ls has completed a mutually acknowledged
// offer exchange, so its bilateral pairs are live and it can open a match
// another link would duplicate. Caller must hold Controller.bcast.
func readyLinkLocked(ls *linkState) bool {
	return ls.controlStreams > 0 &&
		ls.localExchange != nil && ls.remoteExchange != nil &&
		exchangesAcknowledged(ls.localExchange, ls.remoteExchange)
}

// linkCarriesMatch reports whether ls's acknowledged exchanges offer match's
// exact bilateral incarnation pair on both sides. Caller must hold
// Controller.bcast.
func linkCarriesMatch(ls *linkState, match solicitationMatch) bool {
	// Only a ready link can open the pair it carries.
	if !readyLinkLocked(ls) {
		return false
	}

	// Find the local offer incarnation paired against the remote's.
	if !match.incarnated {
		return false
	}
	for _, local := range ls.localExchange.offers {
		if !bytes.Equal(local.hash, match.hash) ||
			!bytes.Equal(local.incarnation, match.localIncarnation) {
			continue
		}
		for _, remote := range ls.remoteExchange.offers {
			if bytes.Equal(remote.hash, match.hash) &&
				bytes.Equal(remote.incarnation, match.remoteIncarnation) {
				return true
			}
		}
	}
	return false
}

// betterMatchLinkLocked returns a live link to ls's remote peer with a
// strictly higher path rank whose acknowledged exchanges carry match, or nil
// when ls should open the pair. Only incarnation-bound matches are outranked:
// a legacy pair opens on every link for the link's lifetime, and a suppressed
// legacy pair could never re-open. Caller must hold Controller.bcast.
func (c *Controller) betterMatchLinkLocked(ls *linkState, match solicitationMatch) *linkState {
	// Legacy hash-only matches always open on this link.
	if !match.incarnated {
		return nil
	}

	// Find a strictly better ready link carrying the same pair.
	remotePeer := ls.ml.GetRemotePeer()
	for _, other := range c.links {
		if other == ls || other.ml.GetRemotePeer() != remotePeer {
			continue
		}
		if link.PathRank(link.GetPath(other.ml)) <= link.PathRank(link.GetPath(ls.ml)) {
			continue
		}
		if linkCarriesMatch(other, match) {
			return other
		}
	}
	return nil
}

// resolveOutrankedMatches resolves the pending pairs of strictly-worse links
// to ls's remote peer that ls's acknowledged exchange carries, so those links
// never wait for streams that open here instead. Runs on each exchange
// evaluation, which is bounded by link-mount and offer-change events.
func (c *Controller) resolveOutrankedMatches(ls *linkState) {
	// Collect the resolved pairs and retired openings under the state lock.
	var canceled []solicitationOpenKey
	var resolved bool
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// A link still negotiating carries no pair to resolve for.
		if !readyLinkLocked(ls) {
			return
		}

		// Resolve each pending pair of a strictly-worse peer link that this
		// link carries.
		remotePeer := ls.ml.GetRemotePeer()
		for _, other := range c.links {
			if other == ls || other.ml.GetRemotePeer() != remotePeer {
				continue
			}
			if link.PathRank(link.GetPath(other.ml)) >= link.PathRank(link.GetPath(ls.ml)) {
				continue
			}
			if other.localExchange == nil || other.remoteExchange == nil {
				continue
			}
			for _, match := range findSolicitationMatches(other.localExchange, other.remoteExchange) {
				if !match.incarnated || !linkCarriesMatch(ls, match) {
					continue
				}
				matchKey := encodeSolicitationMatch(other, match)
				if other.matched[matchKey] {
					continue
				}
				other.matched[matchKey] = true
				resolved = true
				openKey := solicitationOpenKey{
					linkUUID: other.ml.GetLinkUUID(),
					match:    matchKey,
				}
				if _, exists := c.opens[openKey]; exists {
					delete(c.opens, openKey)
					canceled = append(canceled, openKey)
				}
			}
		}

		// Wake the settlement report for the resolved pairs.
		if resolved {
			broadcast()
		}
	})

	// Cancel retired openings outside the state lock.
	for _, key := range canceled {
		c.openRoutines.RemoveKey(key)
	}
}

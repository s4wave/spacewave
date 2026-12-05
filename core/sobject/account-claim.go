package sobject

// AccountClaimHolder returns the storage peer that already holds claim's
// account in cfg, or empty when no other storage peer does. A nil claim
// conflicts with nothing.
//
// The first storage peer to claim an account keeps it. Its session peers
// record the same storage peer, so a member that redeems again from a new
// session finds only its own claim.
func AccountClaimHolder(cfg *SharedObjectConfig, claim *SOAccountClaim) string {
	if claim.GetAccountId() == "" {
		return ""
	}
	for _, p := range cfg.GetParticipants() {
		held := p.GetAccountClaim()
		if held.GetAccountId() == claim.GetAccountId() && held.GetStoragePeerId() != claim.GetStoragePeerId() {
			return held.GetStoragePeerId()
		}
	}
	return ""
}

// DisputedAccountClaims returns the accounts that name no single member in
// participants, or nil when every account does. An account is disputed when
// more than one storage peer claims it, or when a claim names an entity that
// a provider proves. An entity alone may span many peers.
func DisputedAccountClaims(participants []*SOParticipantConfig) map[string]bool {
	// Collect the entities a provider proves.
	entities := make(map[string]bool)
	for _, p := range participants {
		if id := p.GetEntityId(); id != "" {
			entities[id] = true
		}
	}

	// Mark each claim on a proven entity or held by a second storage peer.
	storage := make(map[string]string)
	var disputed map[string]bool
	for _, p := range participants {
		held := p.GetAccountClaim()
		id := held.GetAccountId()
		if id == "" {
			continue
		}
		first, ok := storage[id]
		if !ok {
			storage[id] = held.GetStoragePeerId()
		}
		if entities[id] || (ok && first != held.GetStoragePeerId()) {
			if disputed == nil {
				disputed = make(map[string]bool)
			}
			disputed[id] = true
		}
	}
	return disputed
}

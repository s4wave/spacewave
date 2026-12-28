package sobject

// QuorumRecoveryResult reports the outcome of a Shamir quorum recovery attempt.
type QuorumRecoveryResult struct {
	// Recovered reports whether quorum recovery committed a new config.
	Recovered bool
	// SharesAvailable is the number of valid shares supplied.
	SharesAvailable uint32
	// SharesNeeded is the threshold number of shares required.
	SharesNeeded uint32
	// ConfigChainSeqno is the sequence number of the recovery config change.
	ConfigChainSeqno uint64
}

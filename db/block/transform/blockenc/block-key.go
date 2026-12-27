package transform_blockenc

import (
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/s4wave/spacewave/db/util/blockenc"
)

// BlockKeyStep returns the index and the config of conf's authenticated
// encryption step, which holds its block key, or -1 and nil when it has none.
func BlockKeyStep(conf *block_transform.Config) (int, *Config) {
	for i, step := range conf.GetSteps() {
		if step.GetId() != ConfigID {
			continue
		}
		enc := &Config{}
		if err := block_transform.UnmarshalStepConfig(step.GetConfig(), enc); err != nil {
			continue
		}
		switch enc.GetBlockEnc() {
		case blockenc.BlockEnc_BlockEnc_XCHACHA20_POLY1305,
			blockenc.BlockEnc_BlockEnc_SECRET_BOX,
			blockenc.BlockEnc_BlockEnc_AES_256_GCM:
			return i, enc
		}
	}
	return -1, nil
}

// SameBlockKey reports whether a and b both encrypt with one block key. Their
// other steps may differ.
func SameBlockKey(a, b *block_transform.Config) bool {
	_, aEnc := BlockKeyStep(a)
	_, bEnc := BlockKeyStep(b)
	return aEnc != nil && bEnc != nil && aEnc.EqualVT(bEnc)
}

// ReplacesBlockKey reports whether next's block key comes from a key epoch and
// prev's does not, or comes from an earlier one of the same scope. A
// participant removed before next's epoch may hold prev's key but not next's.
func ReplacesBlockKey(prev, next *block_transform.Config) bool {
	// Only a key of an epoch replaces another.
	_, nextEnc := BlockKeyStep(next)
	origin := nextEnc.GetKeyOrigin()
	if origin.GetEpoch() == 0 {
		return false
	}

	// Epochs of two scopes do not compare.
	_, prevEnc := BlockKeyStep(prev)
	was := prevEnc.GetKeyOrigin()
	return prevEnc != nil && (was.GetEpoch() == 0 || (was.GetScope() == origin.GetScope() && was.GetEpoch() < origin.GetEpoch()))
}

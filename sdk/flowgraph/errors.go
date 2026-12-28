package s4wave_flowgraph

import "github.com/pkg/errors"

var (
	// ErrChangelogDisabled is returned when restoring an earlier Flowgraph
	// revision in a Space whose World changelog is turned off.
	ErrChangelogDisabled = errors.New(
		"this Space does not keep a changelog, so earlier Flowgraph revisions cannot be restored; " +
			"turn it on with: spacewave space settings --changelog on",
	)
)

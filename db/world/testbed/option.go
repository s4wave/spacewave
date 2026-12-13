package testbed

import "github.com/sirupsen/logrus"

// Option is an option passed to NewTestbed.
type Option any

type withWorldVerbose struct{ verbose bool }

// WithWorldVerbose logs all world engine operations.
func WithWorldVerbose(verbose bool) Option {
	return &withWorldVerbose{verbose: verbose}
}

type withChangelog struct{}

// WithChangelog records the World changelog, the history of the keys and quads
// each revision changed.
func WithChangelog() Option {
	return &withChangelog{}
}

type withLogger struct{ le *logrus.Entry }

// WithLogger passes an explicit logger entry to Default or WithTestbedOptions
// without modifying its configured level.
func WithLogger(le *logrus.Entry) Option {
	return &withLogger{le: le}
}

// loggerFromOptions returns the last non-nil WithLogger entry in opts, or a
// fresh default logger when no explicit logger was supplied.
func loggerFromOptions(opts []Option) *logrus.Entry {
	// Scan options so an explicit caller logger always wins over the default.
	var explicit *logrus.Entry
	for _, opt := range opts {
		if o, ok := opt.(*withLogger); ok && o.le != nil {
			explicit = o.le
		}
	}
	if explicit != nil {
		return explicit
	}

	return NewDefaultLogger()
}

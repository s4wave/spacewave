package sandbox_s4fsns

// SetHostCheck replaces the host readiness probe for external tests. Nil
// skips the probe.
func SetHostCheck(rt *Runtime, fn func() error) {
	rt.hostCheck = fn
}

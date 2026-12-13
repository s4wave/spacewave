//go:build !linux

package guest

// uinputDevice is unavailable on non-Linux hosts.
type uinputDevice struct{}

// openUInputDevice returns nil on non-Linux targets.
func openUInputDevice() *uinputDevice { return nil }

// MoveAbsolute is a no-op on non-Linux targets.
func (*uinputDevice) MoveAbsolute(float64, float64) error { return nil }

// SetKey is a no-op on non-Linux targets.
func (*uinputDevice) SetKey(int32, bool) error { return nil }

// Close is a no-op on non-Linux targets.
func (*uinputDevice) Close() error { return nil }

//go:build !linux

package wifiaware

import (
	"context"
	"net"

	"github.com/sirupsen/logrus"
)

// unsupportedDriver is the compile-time stub Driver for platforms without
// native Wi-Fi Aware support (macOS, Windows, js/wasm, tinygo, etc.).
type unsupportedDriver struct{}

// NewDefaultDriver returns the platform default Wi-Fi Aware driver. On
// non-Linux platforms it returns a stub whose methods return ErrUnsupported
// immediately without blocking SessionTransport.Ready().
func NewDefaultDriver(_ *logrus.Entry) Driver {
	return unsupportedDriver{}
}

// Available always returns ErrUnsupported on non-NAN platforms.
func (unsupportedDriver) Available(context.Context) error {
	return ErrUnsupported
}

// Start always returns ErrUnsupported on non-NAN platforms.
func (unsupportedDriver) Start(context.Context) (net.PacketConn, error) {
	return nil, ErrUnsupported
}

// Publish always returns ErrUnsupported on non-NAN platforms.
func (unsupportedDriver) Publish(context.Context, ServiceSpec) (func(), error) {
	return nil, ErrUnsupported
}

// Subscribe always returns ErrUnsupported on non-NAN platforms.
func (unsupportedDriver) Subscribe(context.Context, string, func(DiscoveredPeer)) (func(), error) {
	return nil, ErrUnsupported
}

// OpenDataPath always returns ErrUnsupported on non-NAN platforms.
func (unsupportedDriver) OpenDataPath(context.Context, string) (net.Addr, error) {
	return nil, ErrUnsupported
}

// ResolveAddr always returns ErrUnsupported on non-NAN platforms.
func (unsupportedDriver) ResolveAddr(string) (net.Addr, error) {
	return nil, ErrUnsupported
}

// Close is a no-op for the unsupported stub driver.
func (unsupportedDriver) Close() error {
	return nil
}

// _ is a type assertion.
var _ Driver = unsupportedDriver{}

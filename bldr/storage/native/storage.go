//go:build !js

package storage_native

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/s4wave/spacewave/bldr/storage"
)

// BuildStorage builds all available storage methods.
func BuildStorage(b bus.Bus, rootDir string) []storage.Storage {
	return defaultStorage(b, rootDir)
}

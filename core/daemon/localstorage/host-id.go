//go:build !js && !wasip1

package localstorage

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
)

// LocalHostID computes a stable, non-secret fingerprint for this local machine
// derived from hostname, OS/arch, and home directory path so SSH-forwarded
// sockets from another machine never pass same-host verification.
func LocalHostID() string {
	// Combine OS/arch, hostname, and home path into a stable machine fingerprint.
	h := sha256.New()
	_, _ = h.Write([]byte(runtime.GOOS + "/" + runtime.GOARCH + "\n"))
	if name, err := os.Hostname(); err == nil {
		_, _ = h.Write([]byte(name + "\n"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if abs, err := filepath.Abs(home); err == nil {
			_, _ = h.Write([]byte(abs + "\n"))
		}
	}

	// Return the truncated hex digest as the host identifier.
	return hex.EncodeToString(h.Sum(nil)[:16])
}

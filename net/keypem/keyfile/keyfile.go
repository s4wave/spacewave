package keyfile

import (
	"crypto/rand"
	"os"
	"path/filepath"

	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/sirupsen/logrus"
)

// OpenOrWritePrivKey opens or generates a private key at a path.
// Uses PEM format and ed25519 keys.
// Returns an error if the file exists but holds no key.
func OpenOrWritePrivKey(le *logrus.Entry, privKeyPath string) (crypto.PrivKey, error) {
	// Fail on stat errors other than a missing file, such as an unreadable
	// path component.
	_, statErr := os.Stat(privKeyPath)
	if statErr != nil && !os.IsNotExist(statErr) {
		return nil, statErr
	}

	// Load and parse the existing private-key file when present.
	if statErr == nil {
		dat, err := os.ReadFile(privKeyPath)
		if err != nil {
			return nil, err
		}
		privKey, err := keypem.ParsePrivKeyPem(dat)
		if err != nil {
			return nil, err
		}
		if privKey == nil {
			return nil, errors.Errorf("no private key in %s", privKeyPath)
		}
		return privKey, nil
	}

	// Generate a new key when the configured file is absent.
	le.Debug("generating priv key")
	privKey, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		return nil, err
	}

	// Store the key, and scrub this copy once the file holds it.
	dat, err := keypem.MarshalPrivKeyPem(privKey)
	if err != nil {
		return nil, err
	}
	defer scrub.Scrub(dat)
	if err := writeKeyFile(privKeyPath, dat); err != nil {
		return nil, err
	}
	le.Debug("wrote private key")
	return privKey, nil
}

// writeKeyFile writes dat to path, readable only by the current user. A crash
// leaves either the complete file or none.
func writeKeyFile(path string, dat []byte) (err error) {
	// Create a private temporary file beside path, removed on failure.
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()

	// Store the complete key before giving it its final name.
	if _, err := f.Write(dat); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

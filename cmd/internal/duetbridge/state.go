package duetbridge

import (
	"os"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/cmd/internal/duetmail"
)

// readState parses the state file at path. It returns nil for a missing file.
func readState(path string) (*fastjson.Value, error) {
	// Read the file, which only its owner may open.
	data, err := duetmail.ReadPrivateFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	// A damaged file stops the service, since starting empty would forget the
	// read position or a used nonce.
	var parser fastjson.Parser
	v, err := parser.ParseBytes(data)
	if err != nil {
		return nil, errors.Wrapf(err, "parse %s", path)
	}
	return v, nil
}

// writeState replaces the state file at path with v.
func writeState(path string, v *fastjson.Value) error {
	return duetmail.WriteFileAtomic(path, append(v.MarshalTo(nil), '\n'))
}

package packmove

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// TestPackLogCutsGarbageLength checks that a log whose torn tail names an
// impossible payload length opens with every frame before the tail, instead of
// allocating that length or refusing to open.
func TestPackLogCutsGarbageLength(t *testing.T) {
	// Record one committed batch.
	batch := appendFrame(nil, frame{kind: framePending, through: []byte("k"), bytes: 3, entries: []logEntry{{key: []byte("k")}}})
	whole := appendFrame(batch, frame{kind: frameCommit})

	// Follow it with a frame whose length is garbage.
	for name, length := range map[string][]byte{
		"past the log":    binary.AppendUvarint(nil, 1<<40),
		"past int64":      binary.AppendUvarint(nil, math.MaxUint64),
		"no varint ends":  {0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
		"length cut off":  {0xff},
		"payload cut off": {5, 1, 2},
	} {
		t.Run(name, func(t *testing.T) {
			// Write the torn log.
			path := filepath.Join(t.TempDir(), "pack.log")
			torn := append(append(append([]byte(nil), whole...), framePending), length...)
			if err := os.WriteFile(path, torn, 0o600); err != nil {
				t.Fatal(err)
			}

			// Open it: the committed batch stays and the tail is cut.
			log, state, err := openPackLog(path)
			if err != nil {
				t.Fatal(err)
			}
			defer log.close()
			if state.blocks != 1 || state.pending != nil || state.validLen != int64(len(whole)) {
				t.Fatalf("log = %+v, want 1 block in %d bytes", state, len(whole))
			}
			if info, err := os.Stat(path); err != nil || info.Size() != int64(len(whole)) {
				t.Fatalf("log size = %v, %v; want %d", info.Size(), err, len(whole))
			}
		})
	}
}

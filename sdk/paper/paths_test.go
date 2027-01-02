package s4wave_paper

import (
	"testing"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/paper"
	paper_scanner "github.com/s4wave/spacewave/paper/scanner"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// TestPathMessage checks that a path says why it has no status only once its
// Device answered.
func TestPathMessage(t *testing.T) {
	shared := s4wave_device.Endpoint{PeerID: "device", ProtocolID: "paper"}
	found := &paper_scanner.Scanner{Identity: &paper.Identity{Id: "scanner"}}
	for name, test := range map[string]struct {
		path path[*paper_scanner.Scanner]
		want string
	}{
		"waiting":    {path[*paper_scanner.Scanner]{endpoint: shared}, ""},
		"found":      {path[*paper_scanner.Scanner]{endpoint: shared, answered: true, status: found}, ""},
		"not found":  {path[*paper_scanner.Scanner]{endpoint: shared, answered: true}, paper.ErrNotFound.Error()},
		"not shared": {path[*paper_scanner.Scanner]{answered: true}, ""},
		"failed":     {path[*paper_scanner.Scanner]{endpoint: shared, answered: true, err: errors.New("link closed")}, "link closed"},
	} {
		if got := test.path.message().GetError(); got != test.want {
			t.Errorf("%s: error = %q, want %q", name, got, test.want)
		}
	}
}

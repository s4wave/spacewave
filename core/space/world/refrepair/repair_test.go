//go:build !js

package refrepair

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/world/refwalk"
	"github.com/sirupsen/logrus"
)

// TestScanFate checks front-cause formatting for unreadable and unwalked blocks.
func TestScanFate(t *testing.T) {
	// Preserve both failure reasons when neither the typed read nor the scan succeeded.
	t.Run("includes both causes", func(t *testing.T) {
		ref, err := block.BuildBlockRef([]byte("failed scan fate"), nil)
		if err != nil {
			t.Fatal(err)
		}
		le := logrus.NewEntry(logrus.New())
		repair := &refRepair{
			le:      le,
			visited: refwalk.NewMemVisited(),
			unread:  make(map[string]string),
		}
		repair.res.Scan.On = true
		repair.res.Scan.Failed = make(map[string]string)
		for _, tc := range []struct {
			why, failed, want string
		}{
			{"", "", "not reached"},
			{"untyped payload", "", "left, untyped payload"},
			{"", "not a message", "left, scanned and not a message"},
			{"untyped payload", "not a message", "left, untyped payload; scanned and not a message"},
		} {
			key := ref.MarshalString()
			delete(repair.unread, key)
			delete(repair.res.Scan.Failed, key)
			if tc.why != "" {
				repair.unread[key] = tc.why
			}
			if tc.failed != "" {
				repair.res.Scan.Failed[key] = tc.failed
			}
			if got := repair.scanFate(ref, nil, false); got != tc.want {
				t.Fatalf("scan fate = %q, want %q", got, tc.want)
			}
		}
	})

	// Name a root in a bucket the full walk never reached as lacking a transform source.
	t.Run("names a bucket without a transform source", func(t *testing.T) {
		ref, err := block.BuildBlockRef([]byte("unwalked bucket fate"), nil)
		if err != nil {
			t.Fatal(err)
		}
		repair := &refRepair{
			visited: refwalk.NewMemVisited(),
			walked:  map[string]struct{}{"walked": {}},
		}
		for _, tc := range []struct {
			bucket, want string
		}{
			{"walked", "not reached, under root walked head"},
			{"quiet", "not reached, no transform source: no replay cursor names the World of quiet, under root head"},
		} {
			root := &block_gc.FrontRoot{BucketID: tc.bucket, Name: "head"}
			if got := repair.scanFate(ref, root, true); got != tc.want {
				t.Fatalf("scan fate = %q, want %q", got, tc.want)
			}
		}
	})
}

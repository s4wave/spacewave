package tx_rpc_server

import (
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/tx"
)

// TestRoutesCloseWaitsForStreams checks that a transaction ends its operation
// streams, waits for each of them, and then refuses new ones.
func TestRoutesCloseWaitsForStreams(t *testing.T) {
	// Open two streams on one transaction and one on another.
	var routes Routes
	id, other := routes.Add(srpc.NewMux()), routes.Add(srpc.NewMux())
	ended := make(chan struct{}, 2)
	_, releaseFirst, err := routes.Acquire(id, func() { ended <- struct{}{} })
	if err != nil {
		t.Fatal(err)
	}
	_, releaseSecond, err := routes.Acquire(id, func() { ended <- struct{}{} })
	if err != nil {
		t.Fatal(err)
	}
	_, releaseOther, err := routes.Acquire(other, func() { t.Error("closing one transaction ended another's stream") })
	if err != nil {
		t.Fatal(err)
	}

	// Close the transaction and require it to end both streams.
	closed := make(chan struct{})
	go func() {
		routes.Close(id)
		close(closed)
	}()
	for range 2 {
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Fatal("Close did not end an active stream")
		}
	}

	// Releasing one stream twice must not count for the second stream.
	releaseFirst()
	releaseFirst()
	select {
	case <-closed:
		t.Fatal("Close returned while a stream was active")
	default:
	}
	releaseSecond()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return after the last stream ended")
	}

	// The closed transaction refuses streams and closes again without waiting.
	if _, _, err := routes.Acquire(id, nil); !errors.Is(err, tx.ErrDiscarded) {
		t.Fatalf("Acquire after Close = %v, want ErrDiscarded", err)
	}
	routes.Close(id)

	// The other transaction still accepts streams.
	_, release, err := routes.Acquire(other, nil)
	if err != nil {
		t.Fatal(err)
	}
	release()
	releaseOther()
}

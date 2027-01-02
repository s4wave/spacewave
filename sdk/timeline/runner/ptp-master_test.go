package s4wave_timeline_runner

import (
	"context"
	"testing"
	"time"

	"gotest.tools/v3/assert"
)

// TestPTPMasterSurvivesMalformedDatagram verifies that a datagram that is not a
// PTP packet does not end the master's responder.
func TestPTPMasterSurvivesMalformedDatagram(t *testing.T) {
	// Serve delay requests over an in-memory transport.
	zero := func() int64 { return 0 }
	masterTx, slaveTx := newInjectedPTPPair(zero, zero, zero, zero)
	master := NewPTPMaster(PTPMasterConfig{})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- master.ServeDelayRequests(ctx, masterTx, nil) }()

	// Send garbage, then a valid request.
	assert.NilError(t, slaveTx.SendEvent(ctx, []byte("garbage"), nil))
	req, err := EncodePTPPacket(PTPMessage{Type: PTPMessageDelayReq, SequenceID: 7})
	assert.NilError(t, err)
	assert.NilError(t, slaveTx.SendEvent(ctx, req, nil))

	// Receive the answer to the valid one.
	select {
	case pkt := <-slaveTx.rxGeneral:
		resp, err := DecodePTPPacket(pkt.data)
		assert.NilError(t, err)
		assert.Equal(t, resp.SequenceID, uint16(7))
	case err := <-served:
		t.Fatalf("the responder ended: %v", err)
	}
}

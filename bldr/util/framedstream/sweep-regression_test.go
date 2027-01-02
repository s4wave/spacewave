package framedstream

import (
	"bytes"
	"io"
	"testing"
)

func TestSendRawRefusesOversizedBeforeHeader(t *testing.T) {
	t.Parallel()

	// Send a payload larger than MaxMessageSize and confirm no header bytes hit the wire.
	rwc := &loopBufferRWC{}
	s := New(t.Context(), rwc)
	oversized := make([]byte, int(MaxMessageSize)+1)
	if err := s.SendRaw(oversized); err != io.ErrShortBuffer {
		t.Fatalf("SendRaw oversized err = %v, want io.ErrShortBuffer", err)
	}
	if rwc.Len() != 0 {
		t.Fatalf("SendRaw oversized wrote %d bytes before failing, want 0", rwc.Len())
	}
}

func TestRecvRawShrinksReadBufferAfterLargeFrame(t *testing.T) {
	t.Parallel()

	// Write one large frame above the 64 KiB retained capacity ceiling, then read it back.
	const capCeiling = 64 * 1024
	rwc := &loopBufferRWC{}
	s := New(t.Context(), rwc)
	large := bytes.Repeat([]byte("a"), capCeiling*2)
	if err := s.SendRaw(large); err != nil {
		t.Fatalf("SendRaw large: %v", err)
	}
	got, err := s.RecvRaw()
	if err != nil {
		t.Fatalf("RecvRaw large: %v", err)
	}
	if !bytes.Equal(got, large) {
		t.Fatalf("RecvRaw large payload mismatch")
	}

	// Confirm the drained stream released the oversized read buffer backing array.
	if s.readBuf.Cap() > capCeiling {
		t.Fatalf("readBuf.Cap() = %d after draining large frame, want <= %d", s.readBuf.Cap(), capCeiling)
	}
}

package framedstream

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"testing"
)

type loopBufferRWC struct {
	bytes.Buffer
}

func (l *loopBufferRWC) Close() error { return nil }

func TestSendRecvRaw(t *testing.T) {
	t.Parallel()
	rwc := &loopBufferRWC{}
	s := New(context.Background(), rwc)

	payloads := [][]byte{
		[]byte("hello"),
		[]byte(""),
		bytes.Repeat([]byte("abc123"), 1024),
	}
	for _, p := range payloads {
		if err := s.SendRaw(p); err != nil {
			t.Fatalf("SendRaw(%d bytes): %v", len(p), err)
		}
	}
	for i, want := range payloads {
		got, err := s.RecvRaw()
		if err != nil {
			t.Fatalf("RecvRaw[%d]: %v", i, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("RecvRaw[%d] len=%d, want len=%d", i, len(got), len(want))
		}
	}
}

func TestRecvRawExceedsMaxMessageSize(t *testing.T) {
	t.Parallel()
	rwc := &loopBufferRWC{}
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], MaxMessageSize+1)
	rwc.Write(hdr[:])
	s := New(context.Background(), rwc)
	if _, err := s.RecvRaw(); err != io.ErrShortBuffer {
		t.Fatalf("RecvRaw oversized err = %v, want io.ErrShortBuffer", err)
	}
}

type discardRWC struct{}

func (discardRWC) Read([]byte) (int, error)    { return 0, io.EOF }
func (discardRWC) Write(p []byte) (int, error) { return len(p), nil }
func (discardRWC) Close() error                { return nil }

type repeatFrameRWC struct {
	frame []byte
	off   int
}

func (r *repeatFrameRWC) Read(p []byte) (int, error) {
	if r.off >= len(r.frame) {
		r.off = 0
	}
	n := copy(p, r.frame[r.off:])
	r.off += n
	return n, nil
}
func (r *repeatFrameRWC) Write(p []byte) (int, error) { return len(p), nil }
func (r *repeatFrameRWC) Close() error                { return nil }

var recvRawSink []byte

func BenchmarkStreamRaw(b *testing.B) {
	payload := bytes.Repeat([]byte("x"), 256)
	b.Run("SendRaw", func(b *testing.B) {
		s := New(context.Background(), discardRWC{})
		b.ReportAllocs()
		for b.Loop() {
			if err := s.SendRaw(payload); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("RecvRaw", func(b *testing.B) {
		frame := make([]byte, 4+len(payload))
		binary.LittleEndian.PutUint32(frame[:4], uint32(len(payload)))
		copy(frame[4:], payload)
		s := New(context.Background(), &repeatFrameRWC{frame: frame})
		b.ReportAllocs()
		for b.Loop() {
			got, err := s.RecvRaw()
			if err != nil {
				b.Fatal(err)
			}
			recvRawSink = got
		}
	})
}

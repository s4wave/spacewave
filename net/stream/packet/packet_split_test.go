package stream_packet

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"runtime"
	"sync"
	"testing"

	protobuf_go_lite "github.com/aperturerobotics/protobuf-go-lite"
	"github.com/aperturerobotics/protobuf-go-lite/encoding/protowire"
)

// framedMsg is a test message with a varint field before its bytes payload and
// one after it, so a split encoding has both a head and a tail.
type framedMsg struct {
	Lead    uint64
	Payload []byte
	Trail   uint64
}

// encode returns the protobuf encoding with fields in ascending number order.
func (m *framedMsg) encode() []byte {
	return m.appendTo(nil)
}

// appendTo appends the encoding to out.
func (m *framedMsg) appendTo(out []byte) []byte {
	// Append each field that is set, in field number order.
	if m.Lead != 0 {
		out = protowire.AppendVarint(protowire.AppendTag(out, 1, protowire.VarintType), m.Lead)
	}
	if len(m.Payload) != 0 {
		out = protowire.AppendBytes(protowire.AppendTag(out, 2, protowire.BytesType), m.Payload)
	}
	if m.Trail != 0 {
		out = protowire.AppendVarint(protowire.AppendTag(out, 3, protowire.VarintType), m.Trail)
	}
	return out
}

// SizeVT returns the encoded size without encoding the payload.
func (m *framedMsg) SizeVT() int {
	// Add the size of each field the encoding contains.
	n := 0
	if m.Lead != 0 {
		n += protowire.SizeTag(1) + protowire.SizeVarint(m.Lead)
	}
	if len(m.Payload) != 0 {
		n += protowire.SizeTag(2) + protowire.SizeBytes(len(m.Payload))
	}
	if m.Trail != 0 {
		n += protowire.SizeTag(3) + protowire.SizeVarint(m.Trail)
	}
	return n
}

// MarshalVT returns the encoding.
func (m *framedMsg) MarshalVT() ([]byte, error) { return m.encode(), nil }

// MarshalToSizedBufferVT copies the encoding into dAtA.
func (m *framedMsg) MarshalToSizedBufferVT(dAtA []byte) (int, error) {
	return len(m.appendTo(dAtA[:0])), nil
}

// Reset clears the message.
func (m *framedMsg) Reset() { *m = framedMsg{} }

// UnmarshalVT decodes the encoding, copying the payload.
func (m *framedMsg) UnmarshalVT(data []byte) error {
	m.Reset()
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return protowire.ParseError(n)
		}
		data = data[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			v, n := protowire.ConsumeVarint(data)
			if n < 0 {
				return protowire.ParseError(n)
			}
			m.Lead, data = v, data[n:]
		case num == 2 && typ == protowire.BytesType:
			v, n := protowire.ConsumeBytes(data)
			if n < 0 {
				return protowire.ParseError(n)
			}
			m.Payload, data = append([]byte(nil), v...), data[n:]
		case num == 3 && typ == protowire.VarintType:
			v, n := protowire.ConsumeVarint(data)
			if n < 0 {
				return protowire.ParseError(n)
			}
			m.Trail, data = v, data[n:]
		default:
			return errors.New("unexpected field")
		}
	}
	return nil
}

// plainMsg hides the SplitMessage methods, so the session copies the payload.
type plainMsg struct{ *framedMsg }

// splitMsg is framedMsg with the SplitMessage methods.
type splitMsg struct{ *framedMsg }

// PayloadVT returns the payload field value.
func (m splitMsg) PayloadVT() []byte { return m.Payload }

// AppendSplitVT appends the head and the tail without the payload.
func (m splitMsg) AppendSplitVT(dst []byte) ([]byte, int, error) {
	// Append the lead field and the payload's tag and length.
	start := len(dst)
	if m.Lead != 0 {
		dst = protowire.AppendVarint(protowire.AppendTag(dst, 1, protowire.VarintType), m.Lead)
	}
	if len(m.Payload) != 0 {
		dst = protowire.AppendVarint(protowire.AppendTag(dst, 2, protowire.BytesType), uint64(len(m.Payload)))
	}

	// Append the trailing field after the payload's place.
	headLen := len(dst) - start
	if m.Trail != 0 {
		dst = protowire.AppendVarint(protowire.AppendTag(dst, 3, protowire.VarintType), m.Trail)
	}
	return dst, headLen, nil
}

// badSplitMsg reports a split that does not add up to its size.
type badSplitMsg struct{ splitMsg }

// AppendSplitVT appends one byte too many.
func (m badSplitMsg) AppendSplitVT(dst []byte) ([]byte, int, error) {
	dst, headLen, err := m.splitMsg.AppendSplitVT(dst)
	return append(dst, 0), headLen, err
}

// writeLog is a stream that keeps every Write call's bytes and slice identity.
type writeLog struct {
	bytes.Buffer
	calls [][]byte
}

// Write records the call and appends to the buffer.
func (w *writeLog) Write(p []byte) (int, error) {
	w.calls = append(w.calls, p)
	return w.Buffer.Write(p)
}

// Close does nothing.
func (w *writeLog) Close() error { return nil }

// discardRWC discards writes.
type discardRWC struct{}

// Read returns EOF.
func (discardRWC) Read([]byte) (int, error) { return 0, io.EOF }

// Write discards p.
func (discardRWC) Write(p []byte) (int, error) { return len(p), nil }

// Close does nothing.
func (discardRWC) Close() error { return nil }

// testPayload returns n bytes derived from seed.
func testPayload(n int, seed byte) []byte {
	p := make([]byte, n)
	for i := range p {
		p[i] = seed + byte(i*7) //nolint:gosec // the pattern wraps on purpose.
	}
	return p
}

// wireOf returns the reference framing: a little-endian length, then MarshalVT.
func wireOf(t testing.TB, msgs ...protobuf_go_lite.Message) []byte {
	// Frame each message's MarshalVT encoding.
	t.Helper()
	var out []byte
	for _, msg := range msgs {
		enc, err := msg.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		out = binary.LittleEndian.AppendUint32(out, uint32(len(enc))) //nolint:gosec // test sizes are small.
		out = append(out, enc...)
	}
	return out
}

// TestSendMsgsSplitWireCompat checks the bytes on the wire against the reference
// framing, and that RecvMsg decodes them, for single messages and batches.
func TestSendMsgsSplitWireCompat(t *testing.T) {
	// Cover empty messages and payloads either side of the split threshold.
	sizes := []int{0, 1, minSplitPayloadBytes - 1, minSplitPayloadBytes, 64 << 10, 256 << 10}
	var batch []protobuf_go_lite.Message
	for _, size := range sizes {
		t.Run(fmt.Sprintf("single-%d", size), func(t *testing.T) {
			// Send one message in each of its forms and compare the wire bytes.
			for _, mk := range []func(*framedMsg) protobuf_go_lite.Message{
				func(m *framedMsg) protobuf_go_lite.Message { return plainMsg{m} },
				func(m *framedMsg) protobuf_go_lite.Message { return splitMsg{m} },
			} {
				src := &framedMsg{Lead: 300, Payload: testPayload(size, 1), Trail: 70000}
				buf := &writeLog{}
				sess := NewSession(buf, 1<<20)
				if err := sess.SendMsg(mk(src)); err != nil {
					t.Fatal(err)
				}
				if want := wireOf(t, src); !bytes.Equal(buf.Bytes(), want) {
					t.Fatalf("wire differs from the reference framing (%d vs %d bytes)", buf.Len(), len(want))
				}

				// Decode the framing back into the same fields.
				got := &framedMsg{}
				if err := sess.RecvMsg(got); err != nil {
					t.Fatal(err)
				}
				if got.Lead != src.Lead || got.Trail != src.Trail || !bytes.Equal(got.Payload, src.Payload) {
					t.Fatal("round trip mismatch")
				}
			}
		})
		batch = append(batch, splitMsg{&framedMsg{Lead: 1, Payload: testPayload(size, byte(size)), Trail: 2}})
	}

	// A batch mixing every size, plus an empty message, matches the reference framing.
	batch = append(batch, splitMsg{&framedMsg{}}, plainMsg{&framedMsg{Lead: 5, Payload: testPayload(40<<10, 9)}})
	buf := &writeLog{}
	sess := NewSession(buf, 1<<20)
	if err := sess.SendMsgs(batch...); err != nil {
		t.Fatal(err)
	}
	if want := wireOf(t, batch...); !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("batch wire differs from the reference framing (%d vs %d bytes)", buf.Len(), len(want))
	}

	// RecvMsg reads every message of the batch back in order.
	for i, msg := range batch {
		got := &framedMsg{}
		if err := sess.RecvMsg(got); err != nil {
			t.Fatal(err)
		}
		want := msg.(interface{ MarshalVT() ([]byte, error) })
		wantEnc, _ := want.MarshalVT()
		if gotEnc, _ := got.MarshalVT(); !bytes.Equal(gotEnc, wantEnc) {
			t.Fatalf("batch message %d mismatch", i)
		}
	}
}

// TestSendMsgsSplitWritesPayloadFromCallerSlice checks that a split payload
// reaches the stream as the caller's own slice, uncopied and unmodified.
func TestSendMsgsSplitWritesPayloadFromCallerSlice(t *testing.T) {
	// Send one large split message and a plain one of the same size.
	payload := testPayload(256<<10, 3)
	sum := crc32.ChecksumIEEE(payload)
	buf := &writeLog{}
	sess := NewSession(buf, 1<<20)
	if err := sess.SendMsg(splitMsg{&framedMsg{Lead: 9, Payload: payload, Trail: 11}}); err != nil {
		t.Fatal(err)
	}

	// The writes are the head, the caller's payload slice, then the tail.
	if len(buf.calls) != 3 {
		t.Fatalf("writes: got %d want 3", len(buf.calls))
	}
	if &buf.calls[1][0] != &payload[0] || len(buf.calls[1]) != len(payload) {
		t.Fatal("payload was copied: the write does not alias the caller's slice")
	}
	if len(buf.calls[0])+len(buf.calls[2]) > 32 {
		t.Fatalf("head and tail are %d bytes, want only framing and metadata", len(buf.calls[0])+len(buf.calls[2]))
	}
	if crc32.ChecksumIEEE(payload) != sum {
		t.Fatal("session modified the caller's payload")
	}

	// A plain message still goes out in one write.
	buf = &writeLog{}
	if err := NewSession(buf, 1<<20).SendMsg(plainMsg{&framedMsg{Payload: payload}}); err != nil {
		t.Fatal(err)
	}
	if len(buf.calls) != 1 {
		t.Fatalf("plain writes: got %d want 1", len(buf.calls))
	}
}

// TestSendMsgsSplitRejectsWrongSize checks that a message whose split does not
// add up to its size is refused before anything is written.
func TestSendMsgsSplitRejectsWrongSize(t *testing.T) {
	// Send a split message that appends an extra byte.
	buf := &writeLog{}
	sess := NewSession(buf, 1<<20)
	msg := badSplitMsg{splitMsg{&framedMsg{Payload: testPayload(minSplitPayloadBytes, 1)}}}
	if err := sess.SendMsg(msg); err == nil {
		t.Fatal("expected an error")
	}

	// Nothing reached the stream.
	if buf.Len() != 0 {
		t.Fatalf("wrote %d bytes of a bad message", buf.Len())
	}
}

// TestSendMsgsSplitAllocsIndependentOfPayload checks that sending a large
// payload allocates a few bytes, not an amount that grows with the payload.
func TestSendMsgsSplitAllocsIndependentOfPayload(t *testing.T) {
	// Measure allocations and bytes allocated per send at three payload sizes.
	const sends = 200
	for _, size := range []int{minSplitPayloadBytes, 64 << 10, 256 << 10} {
		sess := NewSession(discardRWC{}, 1<<20)
		msg := splitMsg{&framedMsg{Lead: 1, Payload: testPayload(size, 1), Trail: 2}}
		send := func() {
			if err := sess.SendMsg(msg); err != nil {
				t.Fatal(err)
			}
		}
		allocs := testing.AllocsPerRun(sends, send)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		for range sends {
			send()
		}
		runtime.ReadMemStats(&after)
		bytesPerSend := (after.TotalAlloc - before.TotalAlloc) / sends
		t.Logf("%d KiB payload: %.1f allocs/send, %d bytes/send", size>>10, allocs, bytesPerSend)

		// A pool miss (the race detector forces some) costs a few KiB of scratch,
		// far below the payload, which is never copied.
		if allocs > 4 || bytesPerSend > 8<<10 {
			t.Fatalf("%d KiB payload: %.1f allocs/send, %d bytes/send", size>>10, allocs, bytesPerSend)
		}
	}
}

// TestSendMsgsConcurrentFramesDoNotInterleave checks that concurrent senders
// each produce whole frames, and that the pooled buffers are not shared.
func TestSendMsgsConcurrentFramesDoNotInterleave(t *testing.T) {
	// Run senders that each fill their messages with their own byte pattern.
	const senders, rounds = 8, 20
	buf := &writeLog{}
	sess := NewSession(buf, 1<<20)
	var wg sync.WaitGroup
	for id := range senders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range rounds {
				payload := bytes.Repeat([]byte{byte(id + 1)}, 20<<10+r*100)
				err := sess.SendMsgs(
					splitMsg{&framedMsg{Lead: uint64(id + 1), Payload: payload, Trail: uint64(r + 1)}},
					plainMsg{&framedMsg{Lead: uint64(id + 1), Payload: payload[:100], Trail: uint64(r + 1)}},
				)
				if err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()

	// Every frame decodes and carries one sender's pattern; each sender's pair stays adjacent in its order.
	for range senders * rounds * 2 {
		got := &framedMsg{}
		if err := sess.RecvMsg(got); err != nil {
			t.Fatal(err)
		}
		if got.Lead == 0 || len(got.Payload) == 0 {
			t.Fatal("empty frame")
		}
		for _, b := range got.Payload {
			if uint64(b) != got.Lead {
				t.Fatalf("frame from sender %d holds byte %d: frames interleaved", got.Lead, b)
			}
		}
	}
	if buf.Len() != 0 {
		t.Fatalf("%d unread bytes after every frame", buf.Len())
	}
}

// BenchmarkSendMsgs compares sending a payload through the copying path (plain)
// with the uncopied path (split).
func BenchmarkSendMsgs(b *testing.B) {
	for _, size := range []int{minSplitPayloadBytes, 64 << 10, 256 << 10} {
		payload := testPayload(size, 1)
		for name, msg := range map[string]protobuf_go_lite.Message{
			"plain": plainMsg{&framedMsg{Lead: 1, Payload: payload, Trail: 2}},
			"split": splitMsg{&framedMsg{Lead: 1, Payload: payload, Trail: 2}},
		} {
			b.Run(fmt.Sprintf("%s/%dKiB", name, size>>10), func(b *testing.B) {
				sess := NewSession(discardRWC{}, 1<<20)
				b.SetBytes(int64(size))
				b.ReportAllocs()
				for b.Loop() {
					if err := sess.SendMsg(msg); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

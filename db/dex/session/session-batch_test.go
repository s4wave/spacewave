package dex_session

import (
	"bytes"
	"strconv"
	"testing"
)

// TestSendBlockMessages checks that batching keeps the message sequence: an
// init carrying the size, then chunks of the chunk size, the last one complete.
func TestSendBlockMessages(t *testing.T) {
	const batch = sendBatchBytes
	for _, size := range []int{
		0, 1, defaultChunkSize, defaultChunkSize + 1,
		batch - 2*defaultChunkSize, batch - defaultChunkSize, batch, 2*batch + 1,
	} {
		t.Run("size="+strconv.Itoa(size), func(t *testing.T) {
			// Send the block through a paired session.
			sender, receiver := newTestPair()
			defer sender.Close()
			defer receiver.Close()
			data, ref := buildTestData(t, size)
			errCh := make(chan error, 1)
			go func() { errCh <- sender.SendBlock(7, ref, data) }()

			// Require the init before any data.
			init, err := receiver.ReadMessage()
			if err != nil {
				t.Fatal(err)
			}
			if init.GetRequestId() != 7 || !init.GetRef().EqualVT(ref) ||
				init.GetTotalSize() != uint64(size) || len(init.GetData()) != 0 || init.GetComplete() {
				t.Fatalf("unexpected init: %v", init)
			}

			// Collect the chunks, each full except the last.
			var got []byte
			for complete := false; !complete; {
				msg, err := receiver.ReadMessage()
				if err != nil {
					t.Fatal(err)
				}
				complete = msg.GetComplete()
				if n := len(msg.GetData()); n > defaultChunkSize || (!complete && n != defaultChunkSize) {
					t.Fatalf("chunk holds %d bytes, complete=%v", n, complete)
				}
				if msg.GetRequestId() != 7 || !msg.GetRef().GetEmpty() {
					t.Fatalf("unexpected chunk: %v", msg)
				}
				got = append(got, msg.GetData()...)
			}
			if !bytes.Equal(got, data) {
				t.Fatal("chunks do not add up to the block")
			}
			if err := <-errCh; err != nil {
				t.Fatal(err)
			}
		})
	}
}

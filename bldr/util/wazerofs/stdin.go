package wazerofs

import (
	"io"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/linkedlist"
	wazero_exp_sys "github.com/tetratelabs/wazero/experimental/sys"
)

// StdinBuffer is the buffer for stdin.
// The zero value is valid.
type StdinBuffer struct {
	// bcast guards the fields below.
	bcast broadcast.Broadcast
	// readQueue is the queued data to read.
	readQueue linkedlist.LinkedList[[]byte]
	// readQueueSize is the queued data size in bytes.
	readQueueSize int
	// readQueueOffset is the offset read through in the first queue entry.
	readQueueOffset int
	// closed causes Read to return eof once readQueue is empty.
	closed bool
	// readBytes counts total bytes consumed by Read.
	readBytes uint64
	// writeSeq increments on every Write or Close so waiters detect new input.
	writeSeq uint64
}

// Read reads from the buffer.
func (b *StdinBuffer) Read(p []byte) (n int, err error) {
	b.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		// Handle empty stdin reads using the queue terminal state.
		readn := len(p)
		if readn == 0 {
			n = 0
			if b.readQueueSize == 0 && b.closed {
				err = io.EOF
			} else {
				err = nil
			}
			return
		}

		// An empty queue would block Read.
		// Read has no EAGAIN, so return 0, nil.
		// Returning 0, nil works ONLY with wazero as implemented.
		// Returning 0, nil is unconventional in Go but works in this context.
		// IsNonblock always returns false.
		// See internal/sys/stdio.go -> noopStdioFile.
		if b.readQueueSize == 0 {
			n = 0
			err = nil
			return
		}

		// Read data to p.
		nextEntry, nextEntryOk := b.readQueue.Peek()
		if !nextEntryOk {
			// Should not happen since we checked readQueueSize > 0
			n = 0
			err = nil
			return
		}

		// Copy the next stdin queue entry and account for consumed bytes.
		n = copy(p, nextEntry[b.readQueueOffset:])
		b.readQueueOffset += n
		b.readQueueSize -= n
		b.readBytes += uint64(n) // #nosec G115 -- copy returns non-negative n.

		// If all data from the first entry has been read, remove the entry
		// and reset the offset.
		if b.readQueueOffset >= len(nextEntry) {
			_, _ = b.readQueue.Pop()
			b.readQueueOffset = 0
		}

		// Check if Read should return EOF
		if b.readQueueSize == 0 && b.closed {
			err = io.EOF
		} else {
			err = nil
		}

		// done with Read
	})
	return
}

// Write writes data to the buffer to be read later.
func (b *StdinBuffer) Write(p []byte) (n int, err error) {
	if len(p) == 0 {
		return 0, nil
	}

	b.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		// Reject queued stdin writes after the buffer closes.
		if b.closed {
			err = io.ErrClosedPipe
			return
		}

		// Make a copy of the data to store in the queue
		data := make([]byte, len(p))
		copy(data, p)

		// Add to the read queue
		b.readQueue.Push(data)
		b.readQueueSize += len(data)
		b.writeSeq++
		n = len(p)

		// Notify any waiting readers
		broadcast()
	})

	return
}

// Close closes the buffer, causing Read to return EOF once all data is consumed.
func (b *StdinBuffer) Close() error {
	b.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		b.closed = true
		b.writeSeq++
		// Notify any waiting readers
		broadcast()
	})
	return nil
}

// ReadProgress reports total bytes consumed by Read, whether the buffer is
// closed, and how many unread bytes remain queued.
func (b *StdinBuffer) ReadProgress() (readBytes uint64, closed bool, queued int) {
	b.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		readBytes = b.readBytes
		closed = b.closed
		queued = b.readQueueSize
	})
	return
}

// CheckReadyState checks whether stdin has data or EOF to process. When
// waitForWrite is true, ready is reported only after writeSeq advances past
// lastWriteSeq, preventing busy-spins when a poll did not consume queued data.
func (b *StdinBuffer) CheckReadyState(
	waitForWrite bool,
	lastWriteSeq uint64,
) (ready bool, readBytes uint64, writeSeq uint64, closed bool, waitCh <-chan struct{}) {
	b.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		// Snapshot counters and report readiness against any prior stall watermark.
		readBytes = b.readBytes
		writeSeq = b.writeSeq
		closed = b.closed
		hasWork := b.readQueueSize > 0 || b.closed
		if waitForWrite {
			ready = hasWork && b.writeSeq != lastWriteSeq
		} else {
			ready = hasWork
		}
		if !ready {
			waitCh = getWaitCh()
		}
	})
	return
}

// CheckReady checks if data is available and returns a wait channel if not.
// Returns (ready, waitCh) where:
// - ready=true means data is available now, waitCh should be ignored.
// - ready=false means no data, wait on waitCh for notification.
func (b *StdinBuffer) CheckReady() (ready bool, waitCh <-chan struct{}) {
	b.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		ready = b.readQueueSize > 0 || b.closed
		if !ready {
			waitCh = getWaitCh()
		}
	})
	return
}

// Poll checks if there is available data to read.
func (b *StdinBuffer) Poll(flag wazero_exp_sys.Pflag, timeoutMillis int32) (ready bool, errno wazero_exp_sys.Errno) {
	// wait once only
	var waited bool
	for {
		// Check if the buffer has data to read.
		var waitCh <-chan struct{}
		b.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
			// Ready if the buffer has data to read or is closed
			ready = b.readQueueSize > 0 || b.closed
			errno = 0

			if !waited && !ready {
				waitCh = getWaitCh()
				waited = true
			}
		})
		if waitCh == nil {
			return
		}

		// If timeout is 0, return immediately (non-blocking poll)
		if timeoutMillis == 0 {
			return
		}

		// Wait for either waitCh or timeoutMillis
		select {
		case <-waitCh:
		//gostyle:timer deadline
		case <-time.After(time.Millisecond * time.Duration(timeoutMillis)):
		}
	}
}

// _ is a type assertion
var (
	_ io.ReadWriter           = (*StdinBuffer)(nil)
	_ io.Closer               = (*StdinBuffer)(nil)
	_ wazero_exp_sys.Pollable = (*StdinBuffer)(nil)
)

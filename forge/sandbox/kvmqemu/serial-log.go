package sandbox_kvmqemu

import (
	"io"
	"os"
	"sync"
)

// defaultSerialRingBytes bounds the in-memory serial console ring buffer.
const defaultSerialRingBytes = 256 << 10

// SerialLog captures guest serial console and QEMU stderr output in a bounded
// ring buffer and also reads the durable serial.log file so crash logs survive
// abrupt SIGKILL termination.
type SerialLog struct {
	// filePath is the durable serial.log file written by QEMU (-serial file:...).
	filePath string
	// maxBytes is the maximum retained ring buffer size in memory.
	maxBytes int
	// mtx guards buf.
	mtx sync.Mutex
	// buf holds the most recent maxBytes written directly to SerialLog.
	buf []byte
}

// NewSerialLog constructs a SerialLog backed by filePath with a bounded
// in-memory ring buffer.
func NewSerialLog(filePath string, maxBytes int) *SerialLog {
	if maxBytes <= 0 {
		maxBytes = defaultSerialRingBytes
	}
	return &SerialLog{
		filePath: filePath,
		maxBytes: maxBytes,
	}
}

// Write appends p to the bounded in-memory ring buffer.
func (s *SerialLog) Write(p []byte) (int, error) {
	// Append p under the lock and trim any bytes exceeding maxBytes.
	if len(p) == 0 {
		return 0, nil
	}
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if len(p) >= s.maxBytes {
		s.buf = append(s.buf[:0], p[len(p)-s.maxBytes:]...)
		return len(p), nil
	}
	s.buf = append(s.buf, p...)
	if excess := len(s.buf) - s.maxBytes; excess > 0 {
		s.buf = append(s.buf[:0], s.buf[excess:]...)
	}
	return len(p), nil
}

// Snapshot returns the retained serial log bytes, preferring the durable
// serial.log file when non-empty and falling back to the in-memory ring buffer.
func (s *SerialLog) Snapshot() []byte {
	// Read the durable serial.log file first when available.
	if s == nil {
		return nil
	}
	if s.filePath != "" {
		if data, err := readFileTail(s.filePath, s.maxBytes); err == nil && len(data) > 0 {
			return data
		}
	}

	// Fall back to a copy of the in-memory ring buffer.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return append([]byte(nil), s.buf...)
}

// readFileTail returns the last maxBytes of the file at filePath, or all of a
// shorter one. The guest decides how long its serial log grows.
func readFileTail(filePath string, maxBytes int) ([]byte, error) {
	// Measure the file.
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}

	// Read its end as of now, though the guest may still append to it.
	length := min(size, int64(maxBytes))
	return io.ReadAll(io.NewSectionReader(f, size-length, length))
}

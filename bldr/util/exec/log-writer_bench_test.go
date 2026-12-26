package exec

import (
	"bytes"
	"io"
	"testing"

	"github.com/sirupsen/logrus"
)

func BenchmarkLogWriterWrite(b *testing.B) {
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	logger.SetLevel(logrus.ErrorLevel) // filter out InfoLevel so we measure LogWriter overhead directly
	entry := logrus.NewEntry(logger)
	chunk := bytes.Repeat([]byte("compiler step finished in 4ms\r\n"), 32)

	b.ReportAllocs()
	w := NewLogWriter(entry, logrus.InfoLevel)
	for b.Loop() {
		if _, err := w.Write(chunk); err != nil {
			b.Fatal(err)
		}
	}
}

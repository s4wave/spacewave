package packcopy

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/sirupsen/logrus"
)

// secretFailingSource is a test Source holding credential-like fields that
// always fails reads.
type secretFailingSource struct {
	// Password mimics a stored transport password.
	Password string
	// secretKey mimics a stored S3 secret key.
	secretKey string
}

// GetStoredBlock always returns a read failure without touching credentials.
func (s *secretFailingSource) GetStoredBlock(context.Context, *block.BlockRef) (*block.StoredBlock, error) {
	return nil, errors.New("backend unavailable")
}

// String returns the secret fields to prove logging never formats the value.
func (s *secretFailingSource) String() string {
	return s.Password + ":" + s.secretKey
}

// TestReadErrorLogsTypeWithoutFormattingValue verifies that readFrom and
// classifyRead log only the source's concrete type name via reflect.TypeOf
// without formatting the source value or leaking credential fields.
func TestReadErrorLogsTypeWithoutFormattingValue(t *testing.T) {
	// Capture standard logrus output and reset the package error log budget.
	var buf bytes.Buffer
	origOut := logrus.StandardLogger().Out
	origCount := readErrorsLogged.Swap(0)
	logrus.SetOutput(&buf)
	defer func() {
		logrus.SetOutput(origOut)
		readErrorsLogged.Store(origCount)
	}()

	// Exercise both readFrom and classifyRead against a source carrying secrets.
	src := &secretFailingSource{Password: "s3cr3t-password", secretKey: "s3cr3t-key"}
	blk := newTestBlock(t, "secret-source-block")
	if got := sourceTypeName(nil); got != "<nil>" {
		t.Fatalf("sourceTypeName(nil) = %q, want <nil>", got)
	}
	if got := sourceTypeName(src); got != "*packcopy.secretFailingSource" {
		t.Fatalf("sourceTypeName(src) = %q, want *packcopy.secretFailingSource", got)
	}
	stored, reason, err := readFrom(t.Context(), src, blk.ref)
	if err != nil || stored != nil || reason != ReasonError {
		t.Fatalf("readFrom: got (%v, %q, %v), want (nil, %q, nil)", stored, reason, err, ReasonError)
	}
	stored, reason, err = classifyRead(t.Context(), src, blk.ref, nil, errors.New("batch unavailable"))
	if err != nil || stored != nil || reason != ReasonError {
		t.Fatalf("classifyRead: got (%v, %q, %v), want (nil, %q, nil)", stored, reason, err, ReasonError)
	}

	// Verify the log records the concrete type name and never exposes secret values.
	logged := buf.String()
	if !strings.Contains(logged, "*packcopy.secretFailingSource") {
		t.Fatalf("expected type name in log output, got %q", logged)
	}
	if strings.Contains(logged, src.Password) || strings.Contains(logged, src.secretKey) {
		t.Fatalf("secret leaked into log output: %q", logged)
	}
}

package provider_spacewave

import (
	"bytes"
	"testing"

	"filippo.io/age"
)

// TestUnwrapPemWithPinRejectsOversizedPayload verifies UnwrapPemWithPin bounds
// the decrypted stream size instead of reading unbounded bytes into memory.
func TestUnwrapPemWithPinRejectsOversizedPayload(t *testing.T) {
	// Encrypt a payload larger than maxWrappedPemBytes using low scrypt work factor.
	r, err := age.NewScryptRecipient("1234")
	if err != nil {
		t.Fatal(err)
	}
	r.SetWorkFactor(10)
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(bytes.Repeat([]byte("A"), 1<<20+64)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	// UnwrapPemWithPin must refuse the oversized decrypted payload.
	if _, err := UnwrapPemWithPin(buf.Bytes(), "1234"); err == nil {
		t.Fatal("UnwrapPemWithPin accepted payload exceeding maxWrappedPemBytes")
	}
}

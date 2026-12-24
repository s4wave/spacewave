package os_image_sign

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	forge_target "github.com/s4wave/spacewave/forge/target"
	"github.com/s4wave/spacewave/net/hash"
)

// TestSignInputsOptionalRehearsal verifies that signInputs includes rehearsed
// only when the optional rehearsed input is wired.
func TestSignInputsOptionalRehearsal(t *testing.T) {
	// Omit rehearsed when only image is wired.
	inputs, hasRehearsed := signInputs(forge_target.InputMap{
		InputImage: nil,
	})
	if hasRehearsed {
		t.Fatalf("expected hasRehearsed=false when rehearsed input is omitted")
	}
	if !slices.Equal(inputs, []string{InputImage}) {
		t.Fatalf("unexpected inputs %v", inputs)
	}

	// Include rehearsed when both image and rehearsed are wired, and keep the
	// optional human approval gate out of directory checkout.
	inputs, hasRehearsed = signInputs(forge_target.InputMap{
		InputImage:     nil,
		InputRehearsed: nil,
		InputApproved:  nil,
	})
	if !hasRehearsed {
		t.Fatalf("expected hasRehearsed=true when rehearsed input is wired")
	}
	if !slices.Equal(inputs, []string{InputImage, InputRehearsed}) {
		t.Fatalf("unexpected inputs %v", inputs)
	}
}

// TestVerifyRehearsedRoot verifies that a wired rehearsal receipt must match
// the built image root.
func TestVerifyRehearsedRoot(t *testing.T) {
	// Construct two distinct block refs to test matching and mismatched receipts.
	wantHash, err := hash.Sum(hash.HashType_HashType_SHA256, []byte("image-root-want"))
	if err != nil {
		t.Fatal(err)
	}
	otherHash, err := hash.Sum(hash.HashType_HashType_SHA256, []byte("image-root-other"))
	if err != nil {
		t.Fatal(err)
	}
	want := &block.BlockRef{Hash: wantHash}
	other := &block.BlockRef{Hash: otherHash}

	// Accept a receipt whose root matches the built image.
	matchDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(matchDir, "root"), []byte(want.MarshalString()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyRehearsedRoot(matchDir, want); err != nil {
		t.Fatalf("expected matching receipt to pass: %v", err)
	}

	// Refuse a receipt whose root names a different image.
	mismatchDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(mismatchDir, "root"), []byte(other.MarshalString()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = verifyRehearsedRoot(mismatchDir, want)
	if err == nil || !strings.Contains(err.Error(), "not the image's root") {
		t.Fatalf("expected root mismatch error, got %v", err)
	}

	// Refuse a receipt that links to a file outside the input.
	linkDir := t.TempDir()
	if err := os.Symlink(filepath.Join(matchDir, "root"), filepath.Join(linkDir, "root")); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	if err := verifyRehearsedRoot(linkDir, want); err == nil {
		t.Fatal("accepted a receipt that links out of its input")
	}
}

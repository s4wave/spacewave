package os_space

import (
	"strings"
	"testing"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/net/hash"
)

// TestValidateObjectKey checks that only clean Space World keys pass, so no
// service can be steered to a host path.
func TestValidateObjectKey(t *testing.T) {
	// Surrounding whitespace is trimmed from an otherwise clean key.
	if key, err := ValidateObjectKey(" os/sources/skiffos "); err != nil || key != "os/sources/skiffos" {
		t.Fatalf("clean key = %q, %v", key, err)
	}

	// Every host path, URI, control character and traversal form is refused.
	for _, raw := range []string{
		"", " ", "/etc/passwd", "~/x", "./x", "../x", "a/../b", "a//b", "a/",
		"C:/x", `a\b`, "file:x", "https://x", "a\x00b", "a\tb", "a\nb", "a\x7fb",
	} {
		if key, err := ValidateObjectKey(raw); !errors.Is(err, ErrHostPathDenied) {
			t.Errorf("ValidateObjectKey(%q) = %q, %v, want ErrHostPathDenied", raw, key, err)
		}
	}
}

// TestBlockRefPin checks which pin spellings validate and match a root ref.
func TestBlockRefPin(t *testing.T) {
	// Build the root ref every pin below is compared with.
	sum, err := hash.Sum(hash.HashType_HashType_BLAKE3, []byte("tree"))
	if err != nil {
		t.Fatal(err)
	}
	ref := block.NewBlockRef(sum)
	canonical := ref.MarshalString()

	// The canonical string validates and matches itself.
	if pin, err := ValidateBlockRefPin(" " + canonical + " "); err != nil || pin != canonical {
		t.Fatalf("canonical pin = %q, %v", pin, err)
	}
	if got, ok := MatchBlockRefPin(canonical, ref); !ok || got != canonical {
		t.Fatalf("match canonical = %q, %v", got, ok)
	}

	// A digest for other content is well formed but matches nothing.
	other := strings.Repeat("ab", 32)
	if _, err := ValidateBlockRefPin(other); err != nil {
		t.Fatal(err)
	}
	if got, ok := MatchBlockRefPin(other, ref); ok {
		t.Fatalf("foreign digest matched %q", got)
	}
	if _, ok := MatchBlockRefPin(canonical, nil); ok {
		t.Fatal("pin matched a nil ref")
	}

	// A missing pin and a malformed pin report different errors.
	if _, err := ValidateBlockRefPin(" "); !errors.Is(err, ErrUnpinnedSource) {
		t.Fatalf("empty pin = %v, want ErrUnpinnedSource", err)
	}
	for _, raw := range []string{"main", "a b", "a/b", "a@b", "a\nb", strings.Repeat("ab", 15)} {
		if _, err := ValidateBlockRefPin(raw); !errors.Is(err, ErrSourcePinMismatch) {
			t.Errorf("ValidateBlockRefPin(%q) = %v, want ErrSourcePinMismatch", raw, err)
		}
	}
}

// TestIsUnixFSType checks that a live host volume, which has no immutable root,
// is not accepted as a pinned tree.
func TestIsUnixFSType(t *testing.T) {
	if !IsUnixFSType(unixfs_block.FSNodeTypeID) || !IsUnixFSType(unixfs_block.FSObjectTypeID) {
		t.Fatal("content-addressed UnixFS types must be accepted")
	}
	if IsUnixFSType(unixfs_block.FSHostVolumeTypeID) || IsUnixFSType("") {
		t.Fatal("live host volumes and untyped objects must be refused")
	}
}

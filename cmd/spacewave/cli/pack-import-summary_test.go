//go:build !js

package spacewave_cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
)

// TestPackImportSummaryFailsPartialImport checks that a pack import whose
// Space took fewer operations than the pack carries exits nonzero after
// printing its summary, so the user keeps the source, and that a complete
// import succeeds.
func TestPackImportSummaryFailsPartialImport(t *testing.T) {
	// A partial import prints the count and fails.
	manifest := &sobject.SOSneakernetPackManifest{OpCount: 640}
	var out bytes.Buffer
	err := printPackImportSummary(&out, "space", "a.swpack", manifest, 3, 511)
	if err == nil || !strings.Contains(err.Error(), "511 of 640") {
		t.Fatalf("partial import returned %v, want an error naming 511 of 640", err)
	}
	if !strings.Contains(out.String(), "ops=511 of 640") {
		t.Fatalf("partial import printed %q", out.String())
	}

	// A complete import succeeds.
	out.Reset()
	if err := printPackImportSummary(&out, "space", "a.swpack", manifest, 3, 640); err != nil {
		t.Fatalf("complete import returned %v", err)
	}
}

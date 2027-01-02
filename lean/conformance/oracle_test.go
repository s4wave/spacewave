//go:build !windows

package conformance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCallReadsDiagnosticsWhileOracleWrites(t *testing.T) {
	// Start an oracle that ends its responses and keeps writing diagnostics.
	oracle := filepath.Join(t.TempDir(), "oracle")
	script := `#!/bin/sh
read request
echo "invalid request" >&2
exec 1>&-
i=0
while [ $i -lt 20000 ]; do echo "detail $i" >&2; i=$((i+1)); done
cat >/dev/null
exit 3
`
	if err := os.WriteFile(oracle, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(oracle)
	if err != nil {
		t.Fatal(err)
	}

	// Collect diagnostics for failed calls while the process is still writing.
	for range 50 {
		if _, err := client.Call([]byte(`{}`)); err == nil {
			t.Fatal("call succeeded without a response")
		}
	}

	// Once the process exits, its error carries what it reported.
	if err := client.Close(); err == nil || !strings.Contains(err.Error(), "invalid request") {
		t.Fatalf("close error = %v, want the oracle's diagnostics", err)
	}
}

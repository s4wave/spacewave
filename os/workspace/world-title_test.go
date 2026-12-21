package os_workspace

import (
	"testing"

	"github.com/s4wave/spacewave/db/world"
)

// TestWorldTitle checks that listings show an OS Config's name, and its key
// when it has none.
func TestWorldTitle(t *testing.T) {
	if got := world.BlockTitle(&SkiffOSWorkspace{Name: "Lab image"}); got != "Lab image" {
		t.Fatalf("title = %q, want the OS Config name", got)
	}
	if got := world.BlockTitle(&SkiffOSWorkspace{}); got != "" {
		t.Fatalf("title = %q, want empty to show the key", got)
	}
}

package execution_controller

import (
	"os"
	"testing"
)

// TestMain runs lease waits on Go timers, which follow synctest's fake clock.
func TestMain(m *testing.M) {
	waitDeadline = waitTimer
	os.Exit(m.Run())
}

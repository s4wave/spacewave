//go:build !js

package kernel

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/plugin/wasivm/kernel/engine/native"
)

// TestRunInteractiveStopsForwarding checks the goroutine that forwards SIGINT
// ends with the program.
func TestRunInteractiveStopsForwarding(t *testing.T) {
	// Run a program that fails to start.
	ctx := t.Context()
	rt := native.New(ctx, nil)
	defer rt.Close(ctx)
	k, err := New(ctx, rt, &Config{Stdin: strings.NewReader("")})
	if err != nil {
		t.Fatal(err)
	}
	if err := k.RunInteractive(context.Background(), []byte("not a program"), "bad"); err == nil {
		t.Fatal("ran a program that is not one")
	}

	// Wait for its goroutine to end.
	deadline := time.Now().Add(5 * time.Second)
	for {
		buf := make([]byte, 1<<20)
		if !strings.Contains(string(buf[:runtime.Stack(buf, true)]), "RunInteractive.func") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the signal goroutine outlived the program")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

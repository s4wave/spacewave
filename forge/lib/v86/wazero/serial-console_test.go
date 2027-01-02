package v86_wazero

import (
	"bytes"
	"context"
	"io"
	"testing"
	"testing/synctest"

	"github.com/tetratelabs/wazero"
)

func TestGuestHaltDetectingWriterSplitMarker(t *testing.T) {
	// Create a serial writer that detects guest halt markers across writes.
	var out bytes.Buffer
	w := &guestHaltDetectingWriter{dst: &out}

	// Feed a guest halt marker split across consecutive serial writes.
	for _, chunk := range []string{
		"Requesting system poweroff\r\n",
		"reboot: Power off not available: System ",
		"halted instead\r\n",
	} {
		if _, err := w.Write([]byte(chunk)); err != nil {
			t.Fatalf("write chunk: %v", err)
		}
	}

	// Verify the serial writer detects the halt and forwards the full output.
	if !w.Halted() {
		t.Fatal("expected split System halted marker to stop the serial console")
	}
	if got := out.String(); !bytes.Contains([]byte(got), []byte("System halted")) {
		t.Fatalf("expected writer to forward serial output, got %q", got)
	}
}

// TestSerialConsoleStopsReadingInput ends the console on an error while input is
// waiting. Nothing may keep reading the input after that.
func TestSerialConsoleStopsReadingInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Fail the first tick, since the guest module has no main loop.
		ctx := context.Background()
		rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter())
		defer func() { _ = rt.Close(ctx) }()
		mod, err := rt.Instantiate(ctx, []byte{0, 'a', 's', 'm', 1, 0, 0, 0})
		if err != nil {
			t.Fatal(err)
		}
		h := &HostRuntime{machineBus: newMachineBus()}
		h.Module = mod
		if err := h.RunSerialConsole(ctx, &endlessReader{}, io.Discard); err == nil {
			t.Fatal("a guest without a main loop ran")
		}

		// Require the input goroutine to end although ctx goes on. The bubble
		// reports one that stays blocked.
		synctest.Wait()
	})
}

// endlessReader is console input that never ends.
type endlessReader struct{}

// Read returns one key press.
func (*endlessReader) Read(p []byte) (int, error) {
	p[0] = 'x'
	return 1, nil
}

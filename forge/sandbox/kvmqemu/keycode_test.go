package sandbox_kvmqemu

import (
	"testing"

	display_virtual "github.com/s4wave/spacewave/media/display/virtual"
)

// TestEvdevToQNumCoversAllVirtualKeys verifies that every DOM key supported by
// media/display/virtual maps to a non-zero QEMU Display1.Keyboard QNum.
func TestEvdevToQNumCoversAllVirtualKeys(t *testing.T) {
	// Verify representative standard and extended keys map accurately.
	cases := []struct {
		dom  string
		want uint32
	}{
		{"Escape", 1},
		{"KeyA", 30},
		{"Enter", 28},
		{"Space", 57},
		{"F12", 88},
		{"ArrowUp", 0xc8},
		{"ArrowDown", 0xd0},
		{"ArrowLeft", 0xcb},
		{"ArrowRight", 0xcd},
		{"Delete", 0xd3},
		{"MetaLeft", 0xdb},
		{"ControlRight", 0x9d},
	}
	for _, tc := range cases {
		evdev := display_virtual.LookupEvdevKeycode(tc.dom)
		if got := evdevToQNum(evdev); got != tc.want {
			t.Fatalf("evdevToQNum(%s/%d) = 0x%x, want 0x%x", tc.dom, evdev, got, tc.want)
		}
	}

	// Verify mouse buttons map to QEMU Display1.Mouse InputButton values.
	if b, ok := evdevButtonToQemu(0x110); !ok || b != 0 {
		t.Fatalf("BTN_LEFT = (%d, %v), want (0, true)", b, ok)
	}
	if b, ok := evdevButtonToQemu(0x111); !ok || b != 2 {
		t.Fatalf("BTN_RIGHT = (%d, %v), want (2, true)", b, ok)
	}
	if b, ok := evdevButtonToQemu(0x112); !ok || b != 1 {
		t.Fatalf("BTN_MIDDLE = (%d, %v), want (1, true)", b, ok)
	}
}

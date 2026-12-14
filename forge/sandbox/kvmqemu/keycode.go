package sandbox_kvmqemu

// evdevExtendedToQNum maps Linux evdev keycodes >= 96 to QEMU QNum (AT Set 1
// extended scancodes encoded with 0x80 | code, matching QEMU's
// qemu_input_key_number_to_linux table used by org.qemu.Display1.Keyboard).
var evdevExtendedToQNum = map[int32]uint32{
	96:  0x9c, // KEY_KPENTER -> NumpadEnter
	97:  0x9d, // KEY_RIGHTCTRL -> ControlRight
	98:  0xb5, // KEY_KPSLASH -> NumpadDivide
	99:  0xb7, // KEY_SYSRQ -> PrintScreen
	100: 0xb8, // KEY_RIGHTALT -> AltRight
	102: 0xc7, // KEY_HOME -> Home
	103: 0xc8, // KEY_UP -> ArrowUp
	104: 0xc9, // KEY_PAGEUP -> PageUp
	105: 0xcb, // KEY_LEFT -> ArrowLeft
	106: 0xcd, // KEY_RIGHT -> ArrowRight
	107: 0xcf, // KEY_END -> End
	108: 0xd0, // KEY_DOWN -> ArrowDown
	109: 0xd1, // KEY_PAGEDOWN -> PageDown
	110: 0xd2, // KEY_INSERT -> Insert
	111: 0xd3, // KEY_DELETE -> Delete
	125: 0xdb, // KEY_LEFTMETA -> MetaLeft
	126: 0xdc, // KEY_RIGHTMETA -> MetaRight
	127: 0xdd, // KEY_COMPOSE -> ContextMenu
}

// evdevToQNum converts a Linux evdev keycode (uapi/linux/input-event-codes.h)
// into a QEMU Display1.Keyboard QNum scancode, returning 0 when unmapped.
func evdevToQNum(evdev int32) uint32 {
	if evdev >= 1 && evdev <= 88 {
		return uint32(evdev)
	}
	return evdevExtendedToQNum[evdev]
}

// evdevButtonToQemu converts a Linux BTN_* code into QEMU Display1.Mouse
// InputButton indices (0=left, 1=middle, 2=right, 5=side, 6=extra).
func evdevButtonToQemu(evdevButton int32) (uint32, bool) {
	switch evdevButton {
	case 0x110: // BTN_LEFT
		return 0, true
	case 0x112: // BTN_MIDDLE
		return 1, true
	case 0x111: // BTN_RIGHT
		return 2, true
	case 0x113: // BTN_SIDE
		return 5, true
	case 0x114: // BTN_EXTRA
		return 6, true
	default:
		return 0, false
	}
}

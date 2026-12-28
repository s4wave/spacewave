//go:build linux

package guest

import (
	"encoding/binary"
	"os"
	"sync"
	"syscall"
	"unsafe"
)

const (
	evSyn       uint16 = 0x00
	evKey       uint16 = 0x01
	evAbs       uint16 = 0x03
	synReport   uint16 = 0x00
	absX        uint16 = 0x00
	absY        uint16 = 0x01
	absMax      int32  = 32767
	btnLeft     uint16 = 0x110
	btnRight    uint16 = 0x111
	btnMiddle   uint16 = 0x112
	btnTouch    uint16 = 0x14a
	busVirtual  uint16 = 0x06
	propDirect  uint32 = 0x01
	maxEvdevKey uint16 = 248

	// Linux uinput ioctl numbers (x86_64/arm64 generic ABI).
	uiDevCreate  uintptr = 0x5501
	uiDevDestroy uintptr = 0x5502
	uiSetEvBit   uintptr = 0x40045564
	uiSetKeyBit  uintptr = 0x40045565
	uiSetAbsBit  uintptr = 0x40045567
	uiSetPropBit uintptr = 0x4004556e
)

// uinputUserDev matches Linux struct uinput_user_dev (1116 bytes) for legacy
// write-based device setup that works across all 5.x/6.x kernels without CGo.
type uinputUserDev struct {
	// Name is the null-terminated virtual device name.
	Name [80]byte
	// IDBusType is the input device bus type.
	IDBusType uint16
	// IDVendor is the input device vendor ID.
	IDVendor uint16
	// IDProduct is the input device product ID.
	IDProduct uint16
	// IDVersion is the input device version.
	IDVersion uint16
	// FFEffects is the maximum number of force-feedback effects.
	FFEffects uint32
	// AbsMax holds maximum values per absolute axis.
	AbsMax [64]int32
	// AbsMin holds minimum values per absolute axis.
	AbsMin [64]int32
	// AbsFuzz holds fuzz values per absolute axis.
	AbsFuzz [64]int32
	// AbsFlat holds flat values per absolute axis.
	AbsFlat [64]int32
}

// inputEvent matches Linux struct input_event on 64-bit architectures (24 bytes).
type inputEvent struct {
	// Sec is the event timestamp seconds.
	Sec int64
	// Usec is the event timestamp microseconds.
	Usec int64
	// Type is the Linux input event type code.
	Type uint16
	// Code is the axis, key, or button code.
	Code uint16
	// Value is the event payload value.
	Value int32
}

// uinputDevice owns one persistent /dev/uinput absolute tablet + keyboard
// virtual input device so Wayland compositors (kwin_wayland, labwc) receive
// exact 1:1 absolute pointer coordinates, drag, and full keyboard input with
// zero per-event process spawning.
type uinputDevice struct {
	// mtx serializes writes to the /dev/uinput file descriptor.
	mtx sync.Mutex
	// f is the open /dev/uinput handle.
	f *os.File
}

// openUInputDevice creates a persistent virtual absolute pointer and keyboard
// device via /dev/uinput, returning nil when /dev/uinput is unavailable.
func openUInputDevice() *uinputDevice {
	// Open /dev/uinput non-blocking; minimal sandboxes without /dev/uinput fall back cleanly.
	f, err := os.OpenFile("/dev/uinput", os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	fd := f.Fd()

	// Enable EV_KEY, EV_ABS, direct-input property, mouse buttons, and keyboard keys.
	if err := uinputIoctl(fd, uiSetEvBit, uintptr(evKey)); err != nil {
		_ = f.Close()
		return nil
	}
	if err := uinputIoctl(fd, uiSetEvBit, uintptr(evAbs)); err != nil {
		_ = f.Close()
		return nil
	}
	_ = uinputIoctl(fd, uiSetPropBit, uintptr(propDirect))
	for _, absCode := range []uint16{absX, absY} {
		if err := uinputIoctl(fd, uiSetAbsBit, uintptr(absCode)); err != nil {
			_ = f.Close()
			return nil
		}
	}
	for _, btn := range []uint16{btnLeft, btnRight, btnMiddle, btnTouch} {
		if err := uinputIoctl(fd, uiSetKeyBit, uintptr(btn)); err != nil {
			_ = f.Close()
			return nil
		}
	}
	for key := uint16(1); key <= maxEvdevKey; key++ {
		_ = uinputIoctl(fd, uiSetKeyBit, uintptr(key))
	}

	// Populate the uinput_user_dev identity fields.
	var dev uinputUserDev
	copy(dev.Name[:], "Spacewave Virtual Input")
	dev.IDBusType = busVirtual
	dev.IDVendor = 0x1d6b
	dev.IDProduct = 0x0104
	dev.IDVersion = 1

	// Configure [0, 32767] absolute X/Y axis bounds for 1:1 pointer mapping.
	dev.AbsMin[absX] = 0
	dev.AbsMax[absX] = absMax
	dev.AbsMin[absY] = 0
	dev.AbsMax[absY] = absMax

	// Register and create the virtual input device in the kernel.
	if err := binary.Write(f, binary.LittleEndian, &dev); err != nil {
		_ = f.Close()
		return nil
	}
	if err := uinputIoctl(fd, uiDevCreate, 0); err != nil {
		_ = f.Close()
		return nil
	}
	return &uinputDevice{f: f}
}

// MoveAbsolute moves the pointer to normalized [0, 1] x [0, 1] coordinates.
func (d *uinputDevice) MoveAbsolute(nx, ny float64) error {
	// Clamp normalized coordinates into [0, absMax] and emit EV_ABS + SYN_REPORT.
	ax := int32(max(0.0, min(1.0, nx)) * float64(absMax))
	ay := int32(max(0.0, min(1.0, ny)) * float64(absMax))
	d.mtx.Lock()
	defer d.mtx.Unlock()
	return d.emitLocked(
		inputEvent{Type: evAbs, Code: absX, Value: ax},
		inputEvent{Type: evAbs, Code: absY, Value: ay},
		inputEvent{Type: evSyn, Code: synReport, Value: 0},
	)
}

// SetKey emits a key or mouse button press/release event.
func (d *uinputDevice) SetKey(code int32, pressed bool) error {
	// Reject out-of-range evdev codes before writing to /dev/uinput.
	if code <= 0 || code > 0xffff {
		return nil
	}
	val := int32(0)
	if pressed {
		val = 1
	}
	d.mtx.Lock()
	defer d.mtx.Unlock()
	return d.emitLocked(
		inputEvent{Type: evKey, Code: uint16(code), Value: val},
		inputEvent{Type: evSyn, Code: synReport, Value: 0},
	)
}

// Close destroys and closes the virtual /dev/uinput device.
func (d *uinputDevice) Close() error {
	// Destroy the kernel device and close the file descriptor once.
	d.mtx.Lock()
	defer d.mtx.Unlock()
	if d.f == nil {
		return nil
	}
	_ = uinputIoctl(d.f.Fd(), uiDevDestroy, 0)
	err := d.f.Close()
	d.f = nil
	return err
}

// emitLocked writes events sequentially to /dev/uinput while holding d.mtx.
func (d *uinputDevice) emitLocked(events ...inputEvent) error {
	if d.f == nil {
		return nil
	}
	for _, ev := range events {
		buf := (*[unsafe.Sizeof(inputEvent{})]byte)(unsafe.Pointer(&ev))[:]
		if _, err := d.f.Write(buf); err != nil {
			return err
		}
	}
	return nil
}

// uinputIoctl invokes SYS_IOCTL on fd.
func uinputIoctl(fd, req, arg uintptr) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, arg)
	if errno != 0 {
		return errno
	}
	return nil
}

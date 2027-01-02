package v86_wazero

import (
	"context"
	"io"

	"github.com/pkg/errors"
)

const (
	uartDLAB                = 0x80
	uartIerMSI              = 0x08
	uartIerTHRI             = 0x02
	uartIerRDI              = 0x01
	uartIirMSI              = 0x00
	uartIirNoInt            = 0x01
	uartIirTHRI             = 0x02
	uartIirRDI              = 0x04
	uartIirCTI              = 0x0c
	uartMcrLoopback         = 0x10
	uartLsrDataReady        = 0x01
	uartLsrTXEmpty          = 0x20
	uartLsrTransmitterEmpty = 0x40
)

// uartDevice models a 16550A UART: divisor latch, line/modem registers,
// and input queue.
type uartDevice struct {
	bus             *machineBus
	log             *serialLog
	port            uint16
	irq             uint32
	ints            uint32
	baudRate        uint32
	lineControl     uint32
	lsr             uint32
	fifoControl     uint32
	ier             uint32
	iir             uint32
	modemControl    uint32
	modemStatus     uint32
	scratchRegister uint32
	input           []byte
}

// registerUART wires a COM port at port on its ISA interrupt line. COM1
// connects to the Host serial interface.
func (h *HostRuntime) registerUART(port uint16) {
	// Select the UART interrupt line from its COM port.
	irq := uint32(4)
	if port == 0x2f8 || port == 0x2e8 {
		irq = 3
	}

	// Initialize the UART with an empty transmitter and no active interrupt.
	u := &uartDevice{
		bus:  h.machineBus,
		log:  &h.serialLog,
		port: port,
		irq:  irq,
		ints: 1 << uartIirTHRI,
		lsr:  uartLsrTransmitterEmpty | uartLsrTXEmpty,
		iir:  uartIirNoInt,
	}

	// Connect COM1 to the Host serial interface and register the UART ports.
	if port == 0x3f8 {
		h.serial = u
	}
	u.register()
}

// register wires the eight UART register ports, including the DLAB-shared
// divisor latch ports.
func (u *uartDevice) register() {
	// Register UART data transfers and the low divisor latch.
	u.bus.RegisterIOWrite(u.port, 8, func(ctx context.Context, _ uint16, value uint32) {
		u.writeData(ctx, value)
	})
	u.bus.RegisterIOWrite(u.port, 16, func(ctx context.Context, _ uint16, value uint32) {
		u.writeData(ctx, value&0xff)
		u.writeData(ctx, value>>8)
	})
	u.bus.RegisterIORead(u.port, 8, func(ctx context.Context, _ uint16) uint32 {
		// Read the UART divisor latch when baud-rate programming is active.
		if u.lineControl&uartDLAB != 0 {
			return u.baudRate & 0xff
		}

		// Return an empty UART receive register when no input is queued.
		if len(u.input) == 0 {
			return 0
		}

		// Consume one UART input byte and clear receive interrupts when drained.
		data := u.input[0]
		u.input = u.input[1:]
		if len(u.input) == 0 {
			u.lsr &^= uartLsrDataReady
			u.clearInterrupt(ctx, uartIirCTI)
			u.clearInterrupt(ctx, uartIirRDI)
		}

		return uint32(data)
	})

	// Register the UART interrupt mask and high divisor latch.
	u.bus.RegisterIOWrite(u.port|1, 8, func(ctx context.Context, _ uint16, value uint32) {
		if u.lineControl&uartDLAB != 0 {
			u.baudRate = (u.baudRate & 0xff) | (value << 8)
			return
		}
		if u.ier&uartIerTHRI == 0 && value&uartIerTHRI != 0 {
			u.throwInterrupt(ctx, uartIirTHRI)
		}
		u.ier = value & 0xf
		u.checkInterrupt(ctx)
	})
	u.bus.RegisterIORead(u.port|1, 8, func(context.Context, uint16) uint32 {
		if u.lineControl&uartDLAB != 0 {
			return u.baudRate >> 8
		}
		return u.ier & 0xf
	})

	// Register UART interrupt acknowledgement and FIFO controls.
	u.bus.RegisterIORead(u.port|2, 8, func(ctx context.Context, _ uint16) uint32 {
		ret := u.iir & 0xf
		if u.iir == uartIirTHRI {
			u.clearInterrupt(ctx, uartIirTHRI)
		}
		if u.fifoControl&1 != 0 {
			ret |= 0xc0
		}
		return ret
	})
	u.bus.RegisterIOWrite(u.port|2, 8, func(_ context.Context, _ uint16, value uint32) {
		u.fifoControl = value
	})

	// Register UART line, modem, and transmitter status controls.
	u.bus.RegisterIORead(u.port|3, 8, func(context.Context, uint16) uint32 { return u.lineControl })
	u.bus.RegisterIOWrite(u.port|3, 8, func(_ context.Context, _ uint16, value uint32) { u.lineControl = value })
	u.bus.RegisterIORead(u.port|4, 8, func(context.Context, uint16) uint32 { return u.modemControl })
	u.bus.RegisterIOWrite(u.port|4, 8, func(_ context.Context, _ uint16, value uint32) { u.modemControl = value })
	u.bus.RegisterIORead(u.port|5, 8, func(context.Context, uint16) uint32 { return u.lsr })
	u.bus.RegisterIOWrite(u.port|5, 8, func(context.Context, uint16, uint32) {})

	// Register UART modem status acknowledgement and scratch storage.
	u.bus.RegisterIORead(u.port|6, 8, func(context.Context, uint16) uint32 {
		value := u.modemStatus
		u.modemStatus &= 0xf0
		return value
	})
	u.bus.RegisterIOWrite(u.port|6, 8, func(_ context.Context, _ uint16, value uint32) { u.setModemStatus(value) })
	u.bus.RegisterIORead(u.port|7, 8, func(context.Context, uint16) uint32 { return u.scratchRegister })
	u.bus.RegisterIOWrite(u.port|7, 8, func(_ context.Context, _ uint16, value uint32) { u.scratchRegister = value })
}

// writeData transmits one byte: in loopback mode the byte feeds the receiver.
func (u *uartDevice) writeData(ctx context.Context, value uint32) {
	// Program the low UART divisor byte while the latch is selected.
	if u.lineControl&uartDLAB != 0 {
		u.baudRate = (u.baudRate &^ 0xff) | (value & 0xff)
		return
	}

	// Signal UART transmitter readiness and route loopback bytes to input.
	u.throwInterrupt(ctx, uartIirTHRI)
	if u.modemControl&uartMcrLoopback != 0 {
		u.receive(ctx, byte(value)) //nolint:gosec // UART data registers are one byte wide.
		return
	}

	// Deliver the UART output byte to the Host buffer and attached sink.
	u.log.write(byte(value)) //nolint:gosec // UART data registers are one byte wide.
}

// receive queues an input byte and raises the data-ready interrupt.
func (u *uartDevice) receive(ctx context.Context, value byte) {
	u.input = append(u.input, value)
	u.lsr |= uartLsrDataReady
	if u.fifoControl&1 != 0 {
		u.throwInterrupt(ctx, uartIirCTI)
		return
	}
	u.throwInterrupt(ctx, uartIirRDI)
}

// checkInterrupt reevaluates the pending interrupt priority against the
// interrupt mask.
func (u *uartDevice) checkInterrupt(ctx context.Context) {
	switch {
	case u.ints&(1<<uartIirCTI) != 0 && u.ier&uartIerRDI != 0:
		u.iir = uartIirCTI
		_ = u.bus.raiseIRQ(ctx, u.irq)
	case u.ints&(1<<uartIirRDI) != 0 && u.ier&uartIerRDI != 0:
		u.iir = uartIirRDI
		_ = u.bus.raiseIRQ(ctx, u.irq)
	case u.ints&(1<<uartIirTHRI) != 0 && u.ier&uartIerTHRI != 0:
		u.iir = uartIirTHRI
		_ = u.bus.raiseIRQ(ctx, u.irq)
	case u.ints&(1<<uartIirMSI) != 0 && u.ier&uartIerMSI != 0:
		u.iir = uartIirMSI
		_ = u.bus.raiseIRQ(ctx, u.irq)
	default:
		u.iir = uartIirNoInt
		_ = u.bus.lowerIRQ(ctx, u.irq)
	}
}

// throwInterrupt marks an interrupt source pending.
func (u *uartDevice) throwInterrupt(ctx context.Context, line uint32) {
	u.ints |= 1 << line
	u.checkInterrupt(ctx)
}

// clearInterrupt marks an interrupt source resolved.
func (u *uartDevice) clearInterrupt(ctx context.Context, line uint32) {
	u.ints &^= 1 << line
	u.checkInterrupt(ctx)
}

// setModemStatus stores the modem status byte plus its delta bits.
func (u *uartDevice) setModemStatus(status uint32) {
	delta := (u.modemStatus ^ status) >> 4
	delta |= u.modemStatus & 0x0f
	u.modemStatus = status | delta
}

// WriteSerialInput queues bytes received by the COM1 UART.
func (h *HostRuntime) WriteSerialInput(ctx context.Context, data []byte) error {
	if h.serial == nil {
		return errors.New("v86 COM1 UART is not initialized")
	}
	for _, value := range data {
		h.serial.receive(ctx, value)
	}
	return nil
}

// SerialOutput returns the last serialLogSize bytes transmitted by the COM1 UART.
func (h *HostRuntime) SerialOutput() []byte {
	return h.serialLog.bytes()
}

// SetSerialSink installs a writer that receives each COM1 byte as the guest
// transmits it, in addition to the buffered SerialOutput. Writes happen on the
// goroutine that drives MainLoop, so the sink must not call back into the
// runtime. Pass nil to detach.
func (h *HostRuntime) SetSerialSink(w io.Writer) {
	h.serialLog.setSink(w)
}

// serialLogSize is how many of the last bytes a serialLog keeps.
const serialLogSize = 1 << 20

// serialLog is the last bytes the COM1 UART transmitted and the writer that also
// receives each one as it is sent.
type serialLog struct {
	// out ends with the bytes to keep. It holds up to twice as many, so that
	// dropping the older ones costs little per byte.
	out []byte
	// sink receives each byte as it is transmitted, or is nil.
	sink io.Writer
}

// write records one transmitted byte and passes it to the sink.
func (l *serialLog) write(value byte) {
	if len(l.out) == 2*serialLogSize {
		l.out = l.out[:copy(l.out, l.out[serialLogSize:])]
	}
	l.out = append(l.out, value)
	if l.sink != nil {
		_, _ = l.sink.Write([]byte{value})
	}
}

// setSink replaces the writer that receives each transmitted byte.
func (l *serialLog) setSink(w io.Writer) {
	l.sink = w
}

// bytes returns a copy of the last serialLogSize transmitted bytes.
func (l *serialLog) bytes() []byte {
	return append([]byte(nil), l.out[max(len(l.out)-serialLogSize, 0):]...)
}

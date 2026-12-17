//go:build !js || goscript

package kernel

import (
	"context"
	"slices"
	"testing"
)

// testHandlerWasm is this module, built with wat2wasm --debug-names:
//
//	(module
//	  (type (func (param i32)))
//	  (table 1 funcref)
//	  (global $__stack_pointer (mut i32) (i32.const 65536))
//	  (global (export "caught") (mut i32) (i32.const 0))
//	  (func $handler (param i32) (global.set 1 (local.get 0)))
//	  (elem (i32.const 0) $handler))
var testHandlerWasm = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, 0x01, 0x05, 0x01, 0x60,
	0x01, 0x7f, 0x00, 0x03, 0x02, 0x01, 0x00, 0x04, 0x04, 0x01, 0x70, 0x00,
	0x01, 0x06, 0x0d, 0x02, 0x7f, 0x01, 0x41, 0x80, 0x80, 0x04, 0x0b, 0x7f,
	0x01, 0x41, 0x00, 0x0b, 0x07, 0x0a, 0x01, 0x06, 0x63, 0x61, 0x75, 0x67,
	0x68, 0x74, 0x03, 0x01, 0x09, 0x07, 0x01, 0x00, 0x41, 0x00, 0x0b, 0x01,
	0x00, 0x0a, 0x08, 0x01, 0x06, 0x00, 0x20, 0x00, 0x24, 0x01, 0x0b, 0x00,
	0x2a, 0x04, 0x6e, 0x61, 0x6d, 0x65, 0x01, 0x0a, 0x01, 0x00, 0x07, 0x68,
	0x61, 0x6e, 0x64, 0x6c, 0x65, 0x72, 0x02, 0x03, 0x01, 0x00, 0x00, 0x07,
	0x12, 0x01, 0x00, 0x0f, 0x5f, 0x5f, 0x73, 0x74, 0x61, 0x63, 0x6b, 0x5f,
	0x70, 0x6f, 0x69, 0x6e, 0x74, 0x65, 0x72,
}

// TestPrepareGuest checks that a prepared guest exports its stack pointer and
// mutable globals and runs a handler from its table through the signal
// trampoline.
func TestPrepareGuest(t *testing.T) {
	// Prepare the guest.
	ctx := context.Background()
	prepared, err := prepareGuest(testHandlerWasm)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(prepared.globals, []string{guestStackPointer, "caught"}) {
		t.Fatalf("mutable globals %q, want the stack pointer and caught", prepared.globals)
	}

	// Instantiate it.
	mod, err := testRuntime(t, ctx).Compile(ctx, prepared.wasm)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := mod.Instantiate(ctx, "guest")
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Close(ctx)

	// The stack pointer is exported.
	sp := inst.ExportedGlobal(guestStackPointer)
	if sp == nil || sp.Get() != 65536 {
		t.Fatalf("stack pointer export: %v", sp)
	}

	// The trampoline calls handler 0 with the signal number.
	if _, err := inst.ExportedFunction(guestSignalTrampoline).Call(ctx, 0, 7); err != nil {
		t.Fatal(err)
	}
	if got := inst.ExportedGlobal("caught").Get(); got != 7 {
		t.Fatalf("handler got signal %d, want 7", got)
	}
}

// TestPrepareGuestIdempotent checks that preparing a prepared guest changes
// nothing.
func TestPrepareGuestIdempotent(t *testing.T) {
	// Prepare the guest twice.
	once, err := prepareGuest(testHandlerWasm)
	if err != nil {
		t.Fatal(err)
	}
	twice, err := prepareGuest(once.wasm)
	if err != nil {
		t.Fatal(err)
	}

	// Compare the results.
	if string(once.wasm) != string(twice.wasm) {
		t.Fatal("second prepare changed the guest")
	}
}

// testSigIgnWasm imports wasi-libc's __SIG_IGN and stores it in table 0 at
// slots 2 and 7; the global.get and declarative segments resolve no slot:
//
//	(module
//	  (import "env" "f" (func $f (param i32)))
//	  (import "env" "__SIG_IGN" (func $ign (param i32)))
//	  (import "env" "base" (global $base i32))
//	  (table 8 funcref)
//	  (func $h (param i32))
//	  (elem (i32.const 1) func $h $ign)
//	  (elem (table 0) (i32.const 5) funcref (ref.func $h) (ref.null func) (ref.func $ign))
//	  (elem (global.get $base) func $ign)
//	  (elem declare func $ign))
var testSigIgnWasm = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, 0x01, 0x05, 0x01, 0x60,
	0x01, 0x7f, 0x00, 0x02, 0x25, 0x03, 0x03, 0x65, 0x6e, 0x76, 0x01, 0x66,
	0x00, 0x00, 0x03, 0x65, 0x6e, 0x76, 0x09, 0x5f, 0x5f, 0x53, 0x49, 0x47,
	0x5f, 0x49, 0x47, 0x4e, 0x00, 0x00, 0x03, 0x65, 0x6e, 0x76, 0x04, 0x62,
	0x61, 0x73, 0x65, 0x03, 0x7f, 0x00, 0x03, 0x02, 0x01, 0x00, 0x04, 0x04,
	0x01, 0x70, 0x00, 0x08, 0x09, 0x22, 0x04, 0x00, 0x41, 0x01, 0x0b, 0x02,
	0x02, 0x01, 0x06, 0x00, 0x41, 0x05, 0x0b, 0x70, 0x03, 0xd2, 0x02, 0x0b,
	0xd0, 0x70, 0x0b, 0xd2, 0x01, 0x0b, 0x00, 0x23, 0x00, 0x0b, 0x01, 0x01,
	0x03, 0x00, 0x01, 0x01, 0x0a, 0x04, 0x01, 0x02, 0x00, 0x0b, 0x00, 0x1c,
	0x04, 0x6e, 0x61, 0x6d, 0x65, 0x01, 0x0c, 0x03, 0x00, 0x01, 0x66, 0x01,
	0x03, 0x69, 0x67, 0x6e, 0x02, 0x01, 0x68, 0x07, 0x07, 0x01, 0x00, 0x04,
	0x62, 0x61, 0x73, 0x65,
}

// TestPrepareGuestSigIgn checks that a wasi-libc guest's SIG_IGN is the table
// slots of its __SIG_IGN import and a musl guest's is 1.
func TestPrepareGuestSigIgn(t *testing.T) {
	// A guest importing __SIG_IGN passes its slots.
	prepared, err := prepareGuest(testSigIgnWasm)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(prepared.sigIgn, []uint32{2, 7}) {
		t.Fatalf("wasi-libc SIG_IGN %v, want [2 7]", prepared.sigIgn)
	}

	// Any other guest passes 1.
	prepared, err = prepareGuest(testHandlerWasm)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(prepared.sigIgn, []uint32{1}) {
		t.Fatalf("musl SIG_IGN %v, want [1]", prepared.sigIgn)
	}
}

// TestSigIgnTranslation checks that a guest's SIG_IGN is stored as ignore,
// read back as the guest's value, and that an ignored signal is discarded:
// it neither counts as caught or delivered nor ends the process, and setting
// SIG_IGN drops it while pending. Slot 1 stays a handler for a wasi-libc
// guest.
func TestSigIgnTranslation(t *testing.T) {
	// Run a process whose binary passes slot 32 for SIG_IGN.
	p := newSigTestProcess()
	p.module = &moduleRef{e: &moduleCacheEntry{sigIgn: []uint32{32}}}
	if got := p.handlerFromGuest(32); got != sigIgn {
		t.Fatalf("slot 32 stored as %d, want sigIgn", got)
	}
	if got := p.handlerFromGuest(1); got != 1 {
		t.Fatalf("slot 1 stored as %d, want the handler", got)
	}
	if got := p.handlerToGuest(sigIgn); got != 32 {
		t.Fatalf("sigIgn read back as %d, want 32", got)
	}

	// An ignored unblocked signal is discarded.
	canceled := false
	p.cancel = func() { canceled = true }
	p.setSigAction(SIGTERM, &sigAction{handler: p.handlerFromGuest(32)})
	p.deliverSignal(SIGTERM)
	if canceled || p.sigCaught != 0 || p.sigTerm != 0 || p.sigUnblockedDeliveries != 0 {
		t.Fatalf("ignored SIGTERM: canceled %v, caught %#x, sigTerm %d, deliveries %d",
			canceled, p.sigCaught, p.sigTerm, p.sigUnblockedDeliveries)
	}

	// Ignoring a pending signal drops it.
	p.setSigMask(sigSetmask, maskSet(SIGINT))
	p.deliverSignal(SIGINT)
	if p.sigPending != sigBit(SIGINT) {
		t.Fatalf("pending %#x, want SIGINT", p.sigPending)
	}
	p.setSigAction(SIGINT, &sigAction{handler: sigIgn})
	if p.sigPending != 0 {
		t.Fatalf("pending %#x after SIG_IGN, want none", p.sigPending)
	}
}

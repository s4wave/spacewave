package wasivm_plugin

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	db_world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_process "github.com/s4wave/spacewave/sdk/process"
	s4wave_vm "github.com/s4wave/spacewave/sdk/vm"
)

// executeStream hands each sent execution status to onSend.
type executeStream struct {
	srpc.Stream
	// ctx ends the execution.
	ctx context.Context
	// onSend handles each status.
	onSend func(*s4wave_process.ExecuteStatus) error
}

// Context returns the execution context.
func (s *executeStream) Context() context.Context { return s.ctx }

// Send hands status to onSend.
func (s *executeStream) Send(status *s4wave_process.ExecuteStatus) error { return s.onSend(status) }

// SendAndClose hands the last status to onSend.
func (s *executeStream) SendAndClose(status *s4wave_process.ExecuteStatus) error {
	return s.onSend(status)
}

// putVM creates the VM at key in one commit, deleting any VM already there,
// so each one starts at the same revision.
func putVM(t *testing.T, engine world.Engine, key string, vm *s4wave_vm.WasiVm) {
	t.Helper()
	if err := world.ExecTransaction(t.Context(), engine, true, func(ctx context.Context, ws world.WorldState) error {
		if _, err := ws.DeleteObject(ctx, key); err != nil {
			return err
		}
		obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
			bcs.SetBlock(vm, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		return err
	}); err != nil {
		t.Error(err)
	}
}

// TestExecuteFollowsReplacedVM replaces a VM while its execution reports
// the state of the first one. The execution must report the second one, then
// end once the VM is deleted.
func TestExecuteFollowsReplacedVM(t *testing.T) {
	// Bound the execution, which waits forever when it misses a change.
	wtb := db_world_testbed.MustDefault(t, t.Context())
	defer wtb.Release()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	// Execute a stopped VM and change the object under each report.
	const key = "vm/wasi/test"
	ws := world.NewEngineWorldState(wtb.Engine, true)
	putVM(t, wtb.Engine, key, &s4wave_vm.WasiVm{
		State:         s4wave_vm.VmState_VmState_STOPPED,
		ObservedState: s4wave_vm.VmState_VmState_STOPPED,
	})
	var got []s4wave_process.ExecutionState
	err := (&vmResource{objectKey: key, ws: ws}).Execute(nil, &executeStream{ctx: ctx, onSend: func(status *s4wave_process.ExecuteStatus) error {
		got = append(got, status.GetState())
		if len(got) > 1 {
			_, err := ws.DeleteObject(ctx, key)
			return err
		}
		putVM(t, wtb.Engine, key, &s4wave_vm.WasiVm{
			State:         s4wave_vm.VmState_VmState_RUNNING,
			ObservedState: s4wave_vm.VmState_VmState_ERROR,
			RunGeneration: 1,
			ErrorMessage:  "no image",
		})
		return nil
	}})

	// Every state was reported, and the deletion ended the execution.
	if err != nil {
		t.Errorf("execution ended with %v, want nil after the deletion", err)
	}
	if want := []s4wave_process.ExecutionState{
		s4wave_process.ExecutionState_ExecutionState_STOPPED,
		s4wave_process.ExecutionState_ExecutionState_ERROR,
	}; !slices.Equal(got, want) {
		t.Errorf("reported %v, want %v", got, want)
	}
}

package s4wave_vm_world

import (
	"context"
	"errors"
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

// putV86 creates the VM at key in one commit, deleting any VM already there,
// so each one starts at the same revision.
func putV86(t *testing.T, engine world.Engine, key string, vm *s4wave_vm.VmV86) {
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

// TestV86ExecuteFollowsReplacedVM replaces a VM while its execution reports
// the state of the first one. The execution must report the second one, then
// end once the VM is deleted.
func TestV86ExecuteFollowsReplacedVM(t *testing.T) {
	// Bound the execution, which waits forever when it misses a change.
	wtb := db_world_testbed.MustDefault(t, t.Context())
	defer wtb.Release()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	// Execute a stopped VM and change the object under each report.
	const key = "vm/v86/test"
	ws := world.NewEngineWorldState(wtb.Engine, true)
	putV86(t, wtb.Engine, key, &s4wave_vm.VmV86{
		State:         s4wave_vm.VmState_VmState_STOPPED,
		ObservedState: s4wave_vm.VmState_VmState_STOPPED,
	})
	var got []s4wave_process.ExecutionState
	err := newV86Resource(nil, key, ws, nil, nil, nil).Execute(nil, &executeStream{ctx: ctx, onSend: func(status *s4wave_process.ExecuteStatus) error {
		got = append(got, status.GetState())
		if len(got) > 1 {
			_, err := ws.DeleteObject(ctx, key)
			return err
		}
		putV86(t, wtb.Engine, key, &s4wave_vm.VmV86{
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

// lostWorld is a World whose connection is lost once a caller waits on it. An
// RPC client reports the loss as context.Canceled.
type lostWorld struct {
	world.WorldState
}

// WaitObjectRoot loses the connection.
func (w *lostWorld) WaitObjectRoot(context.Context, *world.ObjectRootRef) error {
	return context.Canceled
}

// GetObject returns an object whose waits lose the connection too.
func (w *lostWorld) GetObject(ctx context.Context, key string) (world.ObjectState, bool, error) {
	obj, found, err := w.WorldState.GetObject(ctx, key)
	if err != nil || !found {
		return obj, found, err
	}
	return &lostObject{ObjectState: obj}, true, nil
}

// lostObject is an object of a lostWorld.
type lostObject struct {
	world.ObjectState
}

// WaitRev loses the connection.
func (o *lostObject) WaitRev(context.Context, uint64, bool) (uint64, error) {
	return 0, context.Canceled
}

// TestV86ExecuteReportsLostWorld loses the World under a running execution,
// which must fail instead of ending as if the VM had finished.
func TestV86ExecuteReportsLostWorld(t *testing.T) {
	// Create a stopped VM.
	wtb := db_world_testbed.MustDefault(t, t.Context())
	defer wtb.Release()
	const key = "vm/v86/test"
	putV86(t, wtb.Engine, key, &s4wave_vm.VmV86{
		State:         s4wave_vm.VmState_VmState_STOPPED,
		ObservedState: s4wave_vm.VmState_VmState_STOPPED,
	})

	// Execute it until the World is lost.
	ws := &lostWorld{WorldState: world.NewEngineWorldState(wtb.Engine, true)}
	err := newV86Resource(nil, key, ws, nil, nil, nil).Execute(nil, &executeStream{
		ctx:    t.Context(),
		onSend: func(*s4wave_process.ExecuteStatus) error { return nil },
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("execution ended with %v, want the lost connection", err)
	}
}

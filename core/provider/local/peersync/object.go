package peersync

import (
	"context"

	"github.com/aperturerobotics/util/routine"
)

// Object is the work that keeps one listed object in sync.
type Object struct {
	// Sync exchanges the object's state with its peers. RestartObject restarts
	// it alone.
	Sync *routine.RoutineContainer
	// Workers runs beside Sync.
	Workers []*routine.RoutineContainer
	// Release runs once every routine exited.
	Release func()

	// cancel ends the object's context.
	cancel context.CancelFunc
}

// start runs the object's routines on ctx, which cancel ends.
func (o *Object) start(ctx context.Context, cancel context.CancelFunc) {
	o.cancel = cancel
	for _, worker := range o.routines() {
		worker.SetContext(ctx, false)
	}
}

// restart restarts the object's sync routine alone.
func (o *Object) restart() bool {
	return o.Sync.RestartRoutine()
}

// routines returns every routine of the object.
func (o *Object) routines() []*routine.RoutineContainer {
	return append([]*routine.RoutineContainer{o.Sync}, o.Workers...)
}

// stopObjects cancels the objects, waits until their routines and workers
// exited, and then calls release before each object's own.
func stopObjects(objects []*Object, workers []*routine.RoutineContainer, release func()) {
	// Cancel everything first, so the routines exit together.
	for _, object := range objects {
		object.cancel()
		workers = append(workers, object.routines()...)
	}
	exits := make([]<-chan struct{}, 0, len(workers))
	for _, worker := range workers {
		if exited, _ := worker.SetRoutine(nil); exited != nil {
			exits = append(exits, exited)
		}
	}

	// Release what they used once the last one exited.
	for _, exited := range exits {
		<-exited
	}
	release()
	for _, object := range objects {
		object.Release()
	}
}

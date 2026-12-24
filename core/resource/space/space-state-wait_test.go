package resource_space

import (
	"context"
	"errors"
	"testing"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/world"
)

// rootWaitState is a WorldState whose object root wait runs wait.
type rootWaitState struct {
	world.WorldState
	wait func(ctx context.Context) error
}

// WaitObjectRoot runs the wait of the test.
func (s *rootWaitState) WaitObjectRoot(ctx context.Context, _ *world.ObjectRootRef) error {
	return s.wait(ctx)
}

// namedSnapshot is a SharedObject state told apart by its address.
type namedSnapshot struct {
	sobject.SharedObjectStateSnapshot
	name string
}

// TestWaitSpaceStateChange checks which end of the two waits is a change and
// which is an error. A closed World cancels the settings wait while the
// watch's own context lives, and reporting that as no change would repeat the
// wait without pause.
func TestWaitSpaceStateChange(t *testing.T) {
	// Name the seen SharedObject state and the one that follows it.
	seen := sobject.SharedObjectStateSnapshot(&namedSnapshot{name: "seen"})
	next := sobject.SharedObjectStateSnapshot(&namedSnapshot{name: "next"})
	block := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	broken := errors.New("broken World")

	// End one wait or the context in each case.
	for name, tc := range map[string]struct {
		// current is the SharedObject state during the wait.
		current sobject.SharedObjectStateSnapshot
		wait    func(ctx context.Context) error
		// ended cancels the watch's context before the wait.
		ended   bool
		changed bool
		want    error
	}{
		"settings changed": {current: seen, wait: func(context.Context) error { return nil }, changed: true},
		"state changed":    {current: next, wait: block},
		"world closed":     {current: seen, wait: func(context.Context) error { return context.Canceled }, want: context.Canceled},
		"world failed":     {current: seen, wait: func(context.Context) error { return broken }, want: broken},
		"watch ended":      {current: seen, wait: block, ended: true, want: context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			// Start from a live or an ended watch.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.ended {
				cancel()
			}

			// Compare the outcome.
			changed, err := waitSpaceStateChange(ctx, &rootWaitState{wait: tc.wait}, &world.ObjectRootRef{}, ccontainer.NewCContainer(tc.current), seen)
			if changed != tc.changed || !errors.Is(err, tc.want) {
				t.Fatalf("got %v, %v, want %v, %v", changed, err, tc.changed, tc.want)
			}
		})
	}
}

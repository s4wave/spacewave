package resource_command

import (
	"sync"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	resource_server "github.com/s4wave/spacewave/resource/server"
	s4wave_command "github.com/s4wave/spacewave/sdk/command"
	s4wave_command_registry "github.com/s4wave/spacewave/sdk/command/registry"
)

type racingAddResourceClient struct {
	*fakeAttachedResourceClient
	wg sync.WaitGroup
}

func (r *racingAddResourceClient) AddResource(_ srpc.Invoker, releaseFn func()) (uint32, error) {
	started := make(chan struct{})
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		close(started)
		releaseFn()
	}()
	<-started
	return 42, nil
}

func TestRegisterCommandConcurrentReleaseNoDataRace(t *testing.T) {
	mgr := NewCommandsManager()
	for range 50 {
		client := &racingAddResourceClient{
			fakeAttachedResourceClient: newFakeAttachedResourceClient(t),
		}
		ctx := resource_server.WithResourceClientContext(t.Context(), client)
		_, _ = mgr.RegisterCommand(ctx, &s4wave_command_registry.RegisterCommandRequest{
			Command: &s4wave_command.Command{CommandId: "test.cmd", Label: "test.cmd"},
			Surface: s4wave_command.CommandSurface_COMMAND_SURFACE_WEB,
		})
		client.wg.Wait()
	}

	// Also prove an immediate release during AddResource does not leave an
	// orphaned registration behind in mgr.registrations.
	syncClient := &syncReleaseAddResourceClient{
		fakeAttachedResourceClient: newFakeAttachedResourceClient(t),
	}
	ctx := resource_server.WithResourceClientContext(t.Context(), syncClient)
	_, err := mgr.RegisterCommand(ctx, &s4wave_command_registry.RegisterCommandRequest{
		Command: &s4wave_command.Command{CommandId: "test.sync", Label: "test.sync"},
		Surface: s4wave_command.CommandSurface_COMMAND_SURFACE_WEB,
	})
	if err == nil {
		t.Fatal("RegisterCommand succeeded after releaseFn already ran during AddResource")
	}
	var count int
	mgr.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		count = len(mgr.registrations)
	})
	if count != 0 {
		t.Fatalf("RegisterCommand leaked %d registration(s) after immediate release", count)
	}
}

type syncReleaseAddResourceClient struct {
	*fakeAttachedResourceClient
}

func (s *syncReleaseAddResourceClient) AddResource(_ srpc.Invoker, releaseFn func()) (uint32, error) {
	releaseFn()
	return 99, nil
}

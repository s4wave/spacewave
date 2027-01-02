package cdn_world_controller

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/cdn"
	"github.com/sirupsen/logrus"
)

func TestCloseConcurrentWithMountedExecuteNoRace(t *testing.T) {
	// Serve a root pointer for a valid empty head through the test CDN transport.
	const spaceID = "01kpfrace0000000000000001"
	pointer := encodeRootPointer(t, &cdn.CdnRootPointer{
		SpaceId:    spaceID,
		Checkpoint: testHeadCheckpoint(t, spaceID),
	})
	cdnURL := serveTestCDN(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(pointer)
	}))

	// Mount the CDN world engine, then race Close() directly against Execute teardown.
	le := logrus.NewEntry(logrus.New())
	for range 5 {
		ctrl := NewController(le, nil, NewConfig("race-world", spaceID, cdnURL))
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- ctrl.Execute(ctx)
		}()

		waitCtx, waitCancel := context.WithTimeout(t.Context(), 5*time.Second)
		_, err := ctrl.GetWorldEngine(waitCtx)
		waitCancel()
		if err != nil {
			cancel()
			<-done
			t.Fatalf("GetWorldEngine failed: %v", err)
		}

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = ctrl.Close()
		}()
		cancel()
		wg.Wait()
		<-done
	}
}

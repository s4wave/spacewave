package cdn_writer_test

import (
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/cdn/hosting/writer/writertest"
	"github.com/s4wave/spacewave/net/peer"
)

// TestPostQuantumWriterUploadsKeyOnMiss checks that a post-quantum writer,
// which signs by peer ID alone, publishes after one key upload, again after
// the writer restarts and forgets the key, and that a post-quantum stranger
// cannot place its key in the writer's cache.
func TestPostQuantumWriterUploadsKeyOnMiss(t *testing.T) {
	// Make a post-quantum session key.
	ctx := t.Context()
	r := writertest.NewRig(t)
	sigPriv, kemPriv, bundle, pid, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatal(err)
	}
	pq := peer.WrapBundlePrivKey(sigPriv, kemPriv, bundle)

	// A stranger's upload is refused, so its push fails without a write.
	err = push(ctx, r.Client(pq), newPack(t, 512))
	if err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("stranger push: %v, want forbidden", err)
	}

	// An admitted writer uploads its key on the first miss and pushes.
	admit := func() {
		if err := r.Writer.Admit(writertest.Space, pid, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	admit()
	if err := push(ctx, r.Client(pq), newPack(t, 512)); err != nil {
		t.Fatalf("admitted push: %v", err)
	}

	// A restarted writer forgets the key; the writer uploads it again.
	r.Restart()
	admit()
	if err := push(ctx, r.Client(pq), newPack(t, 512)); err != nil {
		t.Fatalf("push after restart: %v", err)
	}
}

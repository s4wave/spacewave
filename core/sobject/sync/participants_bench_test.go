//go:build !goscript

package sobject_sync

import (
	"context"
	"fmt"
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
)

// pruneCounter tracks a fixed set of peers and reports each prune.
type pruneCounter struct {
	PeerObserver
	// tracked holds the peers the observer asks about.
	tracked []string
	// kept receives the number of peers each prune keeps.
	kept chan int
}

// PrunePeers asks keep about every tracked peer.
func (p *pruneCounter) PrunePeers(keep func(peerID string) bool) {
	kept := 0
	for _, id := range p.tracked {
		if keep(id) {
			kept++
		}
	}
	p.kept <- kept
}

// BenchmarkWatchParticipants times one held state with a new operation in a
// Space of n participants whose health tracks every one of them.
func BenchmarkWatchParticipants(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			// Build the config and a tracked peer per participant.
			config := &sobject.SharedObjectConfig{ConfigChainHash: []byte("head")}
			observer := &pruneCounter{kept: make(chan int)}
			for i := range n {
				id := fmt.Sprintf("12D3KooWParticipantPeerIdentifier%018d", i)
				observer.tracked = append(observer.tracked, id)
				config.Participants = append(config.Participants, &sobject.SOParticipantConfig{
					PeerId: id, Role: sobject.SOParticipantRole_SOParticipantRole_READER,
				})
			}

			// Watch the Space until the benchmark ends.
			host, states := newMemHost("bench", &sobject.SOState{Config: config})
			syncer := &SOSync{soHost: host}
			ctx, cancel := context.WithCancel(b.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				syncer.watchParticipants(ctx, observer)
			}()
			defer func() {
				cancel()
				<-done
			}()
			<-observer.kept

			// Publish one new operation per iteration under the same config.
			for i := 0; b.Loop(); i++ {
				states.SetValue(&sobject.SOState{Config: config, Ops: []*sobject.SOOperation{{Inner: fmt.Append(nil, i)}}})
				if kept := <-observer.kept; kept != n {
					b.Fatalf("kept %d peers, want %d", kept, n)
				}
			}
		})
	}
}

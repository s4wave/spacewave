package statusprojector

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
)

type fakeSession struct {
	session.Session
	acc provider.ProviderAccount
}

func (f *fakeSession) GetProviderAccount() provider.ProviderAccount {
	return f.acc
}

type blockingWatchable struct {
	ccontainer.Watchable[*sobject.SharedObjectList]
	started chan struct{}
	exited  atomic.Bool
}

func (b *blockingWatchable) GetValue() *sobject.SharedObjectList {
	return &sobject.SharedObjectList{}
}

func (b *blockingWatchable) WaitValueChange(ctx context.Context, _ *sobject.SharedObjectList, _ <-chan error) (*sobject.SharedObjectList, error) {
	close(b.started)
	<-ctx.Done()
	time.Sleep(25 * time.Millisecond)
	b.exited.Store(true)
	return nil, ctx.Err()
}

type blockingSOProviderAccount struct {
	provider.ProviderAccount
	sobject.SharedObjectProvider
	watch     *blockingWatchable
	onRelease func()
}

func (b *blockingSOProviderAccount) GetProviderAccountFeature(
	_ context.Context,
	_ provider.ProviderFeature,
) (provider.ProviderAccountFeature, error) {
	return b, nil
}

func (b *blockingSOProviderAccount) AccessSharedObjectList(
	_ context.Context,
	_ func(),
) (ccontainer.Watchable[*sobject.SharedObjectList], func(), error) {
	return b.watch, b.onRelease, nil
}

func TestSnapshotSessionSpacesCancelsAndJoinsWatcherBeforeRelease(t *testing.T) {
	bw := &blockingWatchable{started: make(chan struct{})}
	var exitedBeforeRelease atomic.Bool
	acc := &blockingSOProviderAccount{
		watch: bw,
		onRelease: func() {
			exitedBeforeRelease.Store(bw.exited.Load())
		},
	}
	sess := &fakeSession{acc: acc}

	_, _, releases, err := snapshotSessionSpaces(t.Context(), sess)
	if err != nil {
		t.Fatal(err)
	}
	<-bw.started
	releaseAll(releases)

	if !exitedBeforeRelease.Load() {
		t.Fatal("releaseList ran before watchWatchableChange goroutine exited")
	}
}

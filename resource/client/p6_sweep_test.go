package resource_client

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/s4wave/spacewave/resource"
)

type failingAttachStream struct {
	resource.SRPCResourceService_ResourceAttachClient
	sendErr error
	closed  atomic.Bool
}

func (f *failingAttachStream) Send(*resource.ResourceAttachRequest) error {
	return f.sendErr
}

func (f *failingAttachStream) Close() error {
	f.closed.Store(true)
	return nil
}

type failingAttachService struct {
	resource.SRPCResourceServiceClient
	strm *failingAttachStream
}

func (f *failingAttachService) ResourceAttach(context.Context) (resource.SRPCResourceService_ResourceAttachClient, error) {
	return f.strm, nil
}

func TestOpenAttachSessionClosesStreamOnError(t *testing.T) {
	strm := &failingAttachStream{sendErr: errors.New("send failed")}
	c := &Client{
		service:        &failingAttachService{strm: strm},
		attachCtx:      t.Context(),
		clientHandleID: 1,
	}
	if _, err := c.openAttachSession(); err == nil {
		t.Fatal("expected openAttachSession error")
	}
	if !strm.closed.Load() {
		t.Fatal("openAttachSession leaked ResourceAttach stream without calling Close on error")
	}
}

func BenchmarkAcknowledgeControlScaling(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			for b.Loop() {
				b.StopTimer()
				l := &resourceLifetime{
					controlIDCtr:   uint32(n),
					controlWaiters: make(map[uint32]chan struct{}, n),
				}
				for i := uint32(1); i <= uint32(n); i++ {
					l.controlWaiters[i] = make(chan struct{})
				}
				b.StartTimer()
				for i := uint32(1); i <= uint32(n); i++ {
					if err := l.acknowledgeControl(i); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

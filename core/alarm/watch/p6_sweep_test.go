package core_alarm_watch

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	alarm_watch "github.com/s4wave/spacewave/sdk/alarm/watch"
	s4wave_prom "github.com/s4wave/spacewave/sdk/prom"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	objecttype_controller "github.com/s4wave/spacewave/sdk/world/objecttype/controller"
	"github.com/sirupsen/logrus"
)

type failingPromServer struct {
	s4wave_prom.SRPCPromQueryResourceServiceServer
}

func (s *failingPromServer) WatchTargets(
	_ *s4wave_prom.WatchTargetsRequest,
	_ s4wave_prom.SRPCPromQueryResourceService_WatchTargetsStream,
) error {
	return errors.New("stream closed")
}

type delayWarnHook struct {
	enteredOnce sync.Once
	entered     chan struct{}
	finished    atomic.Bool
}

func (h *delayWarnHook) Levels() []logrus.Level { return []logrus.Level{logrus.WarnLevel} }

func (h *delayWarnHook) Fire(_ *logrus.Entry) error {
	h.enteredOnce.Do(func() { close(h.entered) })
	time.Sleep(50 * time.Millisecond)
	h.finished.Store(true)
	return nil
}

func TestSourceCloseJoinsFollowBeforeCleanup(t *testing.T) {
	ctx := t.Context()
	wtb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer wtb.Release()

	const sourceKey = "prom-source"
	const typeID = "test/prom-source"
	tx, err := wtb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	obj, _, err := world.CreateWorldObject(ctx, tx, sourceKey, func(_ *block.Cursor) error { return nil })
	world.ReleaseObjectState(obj)
	if err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, tx, sourceKey, typeID); err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		tx.Discard()
		t.Fatal(err)
	}

	hook := &delayWarnHook{entered: make(chan struct{})}
	logger := logrus.New()
	logger.AddHook(hook)
	srv := &failingPromServer{}
	var followFinishedBeforeCleanup atomic.Bool
	objType := objecttype.NewObjectType(typeID, func(
		context.Context, *logrus.Entry, bus.Bus, world.Engine, world.WorldState, string,
	) (srpc.Invoker, func(), error) {
		mux := srpc.NewMux()
		if err := s4wave_prom.SRPCRegisterPromQueryResourceService(mux, srv); err != nil {
			return nil, nil, err
		}
		return mux, func() {
			followFinishedBeforeCleanup.Store(hook.finished.Load())
		}, nil
	})
	relCtrl, err := wtb.Bus.AddController(ctx, objecttype_controller.NewController(func(_ context.Context, id string) (objecttype.ObjectType, error) {
		if id == typeID {
			return objType, nil
		}
		return nil, nil
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relCtrl()

	busEng := world.NewBusEngine(nil, wtb.Bus, wtb.EngineID)
	busEng.SetContext(ctx)
	src := newSource(&Controller{
		le:     logrus.NewEntry(logger),
		b:      wtb.Bus,
		engine: busEng,
		conf:   &alarm_watch.Config{SourceKey: sourceKey},
	})
	_, closeFn, _, err := src.open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	<-hook.entered
	closeFn()

	if !followFinishedBeforeCleanup.Load() {
		t.Fatal("cleanup ran before follow goroutine exited")
	}
}

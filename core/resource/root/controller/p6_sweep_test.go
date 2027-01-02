package resource_root_controller

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/sirupsen/logrus"
)

type failThirdAddBus struct {
	bus.Bus
	adds     atomic.Int32
	released atomic.Int32
}

func (f *failThirdAddBus) AddController(_ context.Context, _ controller.Controller, _ func(error)) (func(), error) {
	if f.adds.Add(1) == 3 {
		return nil, errors.New("third controller add failed")
	}
	return func() {
		f.released.Add(1)
	}, nil
}

func (f *failThirdAddBus) AddDirective(context.Context, directive.Directive, directive.ReferenceHandler) (directive.Instance, directive.Reference, error) {
	return nil, nil, errors.New("not implemented")
}

func TestExecuteReleasesEarlierControllersWhenObjectTypeAddFails(t *testing.T) {
	fb := &failThirdAddBus{}
	factory := NewFactory(fb)
	ctrl, err := factory.Construct(t.Context(), factory.ConstructConfig(), controller.ConstructOpts{
		Logger: logrus.NewEntry(logrus.New()),
	})
	if err != nil {
		t.Fatal(err)
	}

	err = ctrl.Execute(t.Context())
	if err == nil {
		t.Fatal("expected Execute to fail when 3rd AddController fails")
	}
	if got := fb.released.Load(); got != 2 {
		t.Fatalf("Execute leaked earlier child controllers on 3rd AddController error: released=%d, want 2", got)
	}
}

package valuelist

import (
	"context"
	"strconv"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/sirupsen/logrus"
)

// benchBurstDirective requests n values emitted together before send drains.
type benchBurstDirective struct {
	n int
}

func (d *benchBurstDirective) Validate() error { return nil }
func (d *benchBurstDirective) GetValueOptions() directive.ValueOptions {
	return directive.ValueOptions{}
}
func (d *benchBurstDirective) IsEquivalent(o directive.Directive) bool {
	od, ok := o.(*benchBurstDirective)
	return ok && od.n == d.n
}
func (d *benchBurstDirective) Superceeds(directive.Directive) bool { return false }
func (d *benchBurstDirective) GetName() string                     { return "bench-burst" }
func (d *benchBurstDirective) GetDebugVals() directive.DebugValues { return nil }

// benchBurstController emits n values synchronously inside Resolve.
type benchBurstController struct{}

func (c *benchBurstController) GetControllerInfo() *controller.Info {
	return controller.NewInfo("bench-burst", controller.MustParseVersion("0.0.1"), "bench")
}
func (c *benchBurstController) Execute(context.Context) error { return nil }
func (c *benchBurstController) Close() error                  { return nil }
func (c *benchBurstController) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	d, ok := di.GetDirective().(*benchBurstDirective)
	if !ok {
		return nil, nil
	}
	return directive.R(directive.NewFuncResolver(func(_ context.Context, h directive.ResolverHandler) error {
		for i := range d.n {
			_, _ = h.AddValue(i)
		}
		return nil
	}), nil)
}

// benchResp implements WatchDirectiveResponse[int].
type benchResp struct {
	id      uint32
	idle    uint32
	removed bool
	val     int
}

func (r *benchResp) GetValueId() uint32   { return r.id }
func (r *benchResp) GetIdle() uint32      { return r.idle }
func (r *benchResp) GetRemoved() bool     { return r.removed }
func (r *benchResp) GetValue() int        { return r.val }
func (r *benchResp) SetValueId(id uint32) { r.id = id }
func (r *benchResp) SetIdle(idle uint32)  { r.idle = idle }
func (r *benchResp) SetRemoved(rem bool)  { r.removed = rem }
func (r *benchResp) SetValue(val int)     { r.val = val }

func BenchmarkWatchDirectiveQueueCoalesceScale(b *testing.B) {
	for _, n := range []int{200, 2000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			log := logrus.New()
			log.SetLevel(logrus.ErrorLevel)
			le := logrus.NewEntry(log)
			b.ReportAllocs()
			for b.Loop() {
				ctx, cancel := context.WithCancel(b.Context())
				cb, _, err := core.NewCoreBus(ctx, le)
				if err != nil {
					b.Fatal(err)
				}
				rel, err := cb.AddController(ctx, &benchBurstController{}, nil)
				if err != nil {
					b.Fatal(err)
				}

				seen := 0
				_ = WatchDirective[int, *benchResp](
					ctx,
					cb,
					&benchBurstDirective{n: n},
					func() *benchResp { return &benchResp{} },
					func(msg *benchResp) error {
						if msg.GetValueId() != 0 {
							seen++
							if seen >= n {
								cancel()
							}
						}
						return nil
					},
					nil,
				)
				rel()
				cancel()
			}
		})
	}
}

var (
	_ directive.Directive         = (*benchBurstDirective)(nil)
	_ controller.Controller       = (*benchBurstController)(nil)
	_ WatchDirectiveResponse[int] = (*benchResp)(nil)
	_ bus.Bus                     = (bus.Bus)(nil)
)

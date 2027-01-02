package valuelist

import (
	"context"
	"runtime"
	"strconv"
	"testing"
	"time"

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

// idleToggleController exposes its ResolverHandler so tests can drive
// repeated idle toggles for ValueId 0 while send() is stalled.
type idleToggleController struct {
	handlerCh chan directive.ResolverHandler
}

func (c *idleToggleController) GetControllerInfo() *controller.Info {
	return controller.NewInfo("idle-toggle", controller.MustParseVersion("0.0.1"), "test")
}
func (c *idleToggleController) Execute(context.Context) error { return nil }
func (c *idleToggleController) Close() error                  { return nil }
func (c *idleToggleController) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	if _, ok := di.GetDirective().(*benchBurstDirective); !ok {
		return nil, nil
	}
	return directive.R(directive.NewFuncResolver(func(ctx context.Context, h directive.ResolverHandler) error {
		_, _ = h.AddValue(1)
		select {
		case c.handlerCh <- h:
		default:
		}
		<-ctx.Done()
		return context.Canceled
	}), nil)
}

func TestWatchDirectiveRepeatedSameIDUpdatesStayBoundedUnderBlockedSend(t *testing.T) {
	// Start a bus and controller whose resolver emits one value so send() blocks.
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	cb, _, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatalf("NewCoreBus: %v", err)
	}
	defer cb.Close()

	ctrl := &idleToggleController{handlerCh: make(chan directive.ResolverHandler, 1)}
	rel, err := cb.AddController(ctx, ctrl, nil)
	if err != nil {
		t.Fatalf("AddController: %v", err)
	}
	defer rel()

	// Stall send() on the first message so all subsequent idle toggles accumulate in sendQueue.
	sendEntered := make(chan struct{}, 1)
	unblockSend := make(chan struct{})
	watchDone := make(chan error, 1)
	go func() {
		watchDone <- WatchDirective[int, *benchResp](
			ctx,
			cb,
			&benchBurstDirective{n: 1},
			func() *benchResp { return &benchResp{} },
			func(msg *benchResp) error {
				select {
				case sendEntered <- struct{}{}:
				default:
				}
				<-unblockSend
				return context.Canceled
			},
			nil,
		)
	}()

	// Wait for send() to stall and grab the resolver handler.
	var h directive.ResolverHandler
	select {
	case h = <-ctrl.handlerCh:
	case <-time.After(2 * time.Second):
		close(unblockSend)
		t.Fatal("timed out waiting for resolver handler")
	}
	select {
	case <-sendEntered:
	case <-time.After(2 * time.Second):
		close(unblockSend)
		t.Fatal("timed out waiting for send() to stall")
	}

	// Snapshot live heap, then toggle idle 150,000 times for ValueId 0 while send() is stalled.
	runtime.GC()
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	const toggles = 150_000
	for i := range toggles {
		h.MarkIdle(i%2 == 0)
	}

	// Confirm live retained heap stays far below the ~2.4 MiB an uncompacted
	// 150,000-entry tombstone slice retains.
	runtime.GC()
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	close(unblockSend)
	<-watchDone

	var retained int64
	if after.HeapAlloc > before.HeapAlloc {
		retained = int64(after.HeapAlloc - before.HeapAlloc)
	}
	const maxRetainedBytes = 512 * 1024
	if retained > maxRetainedBytes {
		t.Fatalf("sendQueue retained %d bytes across %d same-ID updates under blocked send, want <= %d", retained, toggles, maxRetainedBytes)
	}
}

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

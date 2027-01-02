package desktop_tray

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	resource_server "github.com/s4wave/spacewave/resource/server"
)

type stubTrayClientCtx struct {
	resource_server.ResourceClientContext
	nextID atomic.Uint32
}

func (c *stubTrayClientCtx) GetClientID() string { return "stub" }
func (c *stubTrayClientCtx) AddResourceValue(_ srpc.Invoker, _ any, _ func()) (uint32, error) {
	return c.nextID.Add(1), nil
}
func (c *stubTrayClientCtx) ReleaseResource(uint32) bool { return true }
func (c *stubTrayClientCtx) GetAttachedResource(uint32) (srpc.Client, error) {
	return nil, ErrDesktopTrayActionHandlerRequired
}

func TestDesktopTrayConcurrentInvokeAndSetEntryHasNoDataRace(t *testing.T) {
	t.Parallel()

	// Register one action entry and concurrently mutate and invoke it under -race.
	tray := NewDesktopTray()
	clientCtx := &stubTrayClientCtx{}
	ctx := resource_server.WithResourceClientContext(t.Context(), clientCtx)
	resp, err := tray.RegisterDesktopTrayEntry(ctx, &RegisterDesktopTrayEntryRequest{
		Entry: &DesktopTrayEntry{
			Id:      "item-1",
			Kind:    DesktopTrayEntryKind_DESKTOP_TRAY_ENTRY_KIND_ACTION,
			Enabled: true,
			Action:  &DesktopTrayAction{Kind: DesktopTrayActionKind_DESKTOP_TRAY_ACTION_KIND_ATTACHED_HANDLER},
		},
	})
	if err != nil {
		t.Fatalf("RegisterDesktopTrayEntry: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 200 {
			_ = tray.setEnabled(resp.GetResourceId(), i%2 == 0)
		}
	}()
	go func() {
		defer wg.Done()
		for range 200 {
			_, _ = tray.InvokeDesktopTrayEntry(t.Context(), &InvokeDesktopTrayEntryRequest{EntryId: "item-1"})
		}
	}()
	wg.Wait()
}

func BenchmarkDesktopTrayRegisterAndSnapshotScale(b *testing.B) {
	for _, n := range []int{100, 1000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				tray := NewDesktopTray()
				clientCtx := &stubTrayClientCtx{}
				ctx := resource_server.WithResourceClientContext(b.Context(), clientCtx)
				for i := range n {
					id := "entry-" + strconv.Itoa(i)
					if _, err := tray.RegisterDesktopTrayEntry(ctx, &RegisterDesktopTrayEntryRequest{
						Entry: &DesktopTrayEntry{
							Id:    id,
							Path:  []string{"root", "sub", id},
							Order: int32(i),
						},
					}); err != nil {
						b.Fatal(err)
					}
				}
				tray.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
					_ = tray.snapshotLocked()
				})
			}
		})
	}
}

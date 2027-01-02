package proxy

import (
	"context"
	"strconv"
	"testing"
)

func TestParseRuntimeTargetRejectsSSHOptionInjection(t *testing.T) {
	badTargets := []string{
		"ssh://-oProxyCommand=evil@host/sock",
		"ssh://-evilhost/sock",
		"ssh://user@-evilhost/sock",
	}
	for _, raw := range badTargets {
		if _, err := ParseRuntimeTarget(raw); err == nil {
			t.Fatalf("ParseRuntimeTarget(%q) succeeded, want error", raw)
		}
	}
	if _, err := dialSSHUnixSocket(t.Context(), "-oProxyCommand=evil", "/tmp/s.sock"); err == nil {
		t.Fatal("dialSSHUnixSocket accepted leading-dash host")
	}
	if _, err := dialSSHUnixSocket(t.Context(), "host", "-oProxyCommand=evil"); err == nil {
		t.Fatal("dialSSHUnixSocket accepted leading-dash socket path")
	}
}

func TestBlockCacheCompactsOrderOnEviction(t *testing.T) {
	cache := NewBlockCache(128)
	payload := make([]byte, 32)
	for i := range 1000 {
		cache.PutOwned("k-"+strconv.Itoa(i), payload)
	}
	cache.mtx.RLock()
	orderLen := len(cache.order)
	orderCap := cap(cache.order)
	cache.mtx.RUnlock()
	if orderLen > 256 || orderCap > 512 {
		t.Fatalf("BlockCache order leaked memory across evictions: len=%d cap=%d", orderLen, orderCap)
	}
}

func TestPluginAssetsControllerExecuteAndReadCtxNoRace(t *testing.T) {
	ctrl, err := NewPluginAssetsController(nil, "unix:///tmp/nonexistent-p6.sock", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- ctrl.Execute(ctx)
	}()
	// Trigger openPluginUnixFS concurrently while Execute stores c.ctx.
	callCtx, callCancel := context.WithCancel(t.Context())
	callCancel()
	_, _, _ = ctrl.openPluginUnixFS(callCtx, "plugin-assets/test", "plugin-assets/", "root", nil)
	cancel()
	<-done
}

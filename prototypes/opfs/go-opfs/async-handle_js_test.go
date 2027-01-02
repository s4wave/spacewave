//go:build js && wasm

package opfs

import (
	"syscall/js"
	"testing"

	"github.com/hack-pad/safejs"
)

func TestFailedWriteIsNotCommitted(t *testing.T) {
	// Open a stream whose write fails and which records how it ends.
	handle := js.Global().Call("eval", `(() => {
  const handle = { ended: '' }
  handle.createWritable = async () => ({
    async truncate() {},
    async write() { throw new DOMException('disk full', 'QuotaExceededError') },
    async close() { handle.ended += 'close' },
    async abort() { handle.ended += 'abort' },
  })
  return handle
})()`)
	ops := &asyncFileOps{fh: wrapFileHandle(safejs.Safe(handle), "file"), buf: []byte("data"), dirty: true}

	// The failed flush reports the error and leaves the file as it was.
	if err := ops.Flush(); err == nil {
		t.Fatal("flush reported success")
	}
	if got := handle.Get("ended").String(); got != "abort" {
		t.Fatalf("failed write ended its stream with %q, want abort", got)
	}
}

//go:build js && wasm

package store

import (
	"syscall/js"
	"testing"
)

// memoryStorageJS returns an in-memory navigator.storage. Calls to the method
// named by its failMethod reject the way a failing disk does.
const memoryStorageJS = `(() => {
  const storage = { failMethod: '' }
  const check = (method) => {
    if (storage.failMethod === method) throw new DOMException('disk failed', 'NotReadableError')
  }
  const missing = () => new DOMException('no such entry', 'NotFoundError')
  const file = () => {
    let data = new Uint8Array()
    return {
      kind: 'file',
      async getFile() {
        check('getFile')
        return { size: data.length, arrayBuffer: async () => data.slice().buffer }
      },
      async createWritable() {
        let next = new Uint8Array()
        return {
          async truncate() { next = new Uint8Array() },
          async write(chunk) { next = chunk.slice() },
          async close() { data = next },
          async abort() {},
        }
      },
    }
  }
  const directory = () => {
    const entries = new Map()
    const open = (kind, make) => async (name, { create }) => {
      check(kind)
      if (!entries.has(name)) {
        if (!create) throw missing()
        entries.set(name, make())
      }
      return entries.get(name)
    }
    return {
      kind: 'directory',
      getDirectoryHandle: open('getDirectoryHandle', directory),
      getFileHandle: open('getFileHandle', file),
      async removeEntry(name) {
        check('removeEntry')
        if (!entries.delete(name)) throw missing()
      },
      async *entries() { yield* [...entries] },
    }
  }
  const root = directory()
  storage.getDirectory = async () => root
  return storage
})()`

// useMemoryStorage replaces navigator.storage for the test and returns the
// replacement, so the test runs without a browser.
func useMemoryStorage(t *testing.T) js.Value {
	// Define the property on the navigator itself, over the browser's accessor.
	t.Helper()
	object, navigator := js.Global().Get("Object"), js.Global().Get("navigator")
	storage := js.Global().Call("eval", memoryStorageJS)
	object.Call("defineProperty", navigator, "storage", map[string]any{"value": storage, "configurable": true})

	// Deleting it uncovers the browser's own storage again.
	t.Cleanup(func() { js.Global().Get("Reflect").Call("deleteProperty", navigator, "storage") })
	return storage
}

package wasivm_plugin

import (
	"sync"

	"github.com/sirupsen/logrus"
)

// hostCache opens the process's compile cache on first use and keeps it for
// the life of the process; it is never closed, since runtimes of later
// controllers keep sharing it.
type hostCache struct {
	once  sync.Once
	cache compileCache
}

// get returns the compile cache, opening it on the first call.
func (h *hostCache) get(le *logrus.Entry) compileCache {
	h.once.Do(func() { h.cache = openHostCompileCache(le) })
	return h.cache
}

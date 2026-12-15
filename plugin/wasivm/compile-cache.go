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
	// prune marks the cache in use and starts a pruning pass, nil for none.
	prune func()
}

// open opens the compile cache on the first call and returns h.
func (h *hostCache) open(le *logrus.Entry) *hostCache {
	h.once.Do(func() { h.cache, h.prune = openHostCompileCache(le) })
	return h
}

// forKernel returns the compile cache for a kernel that is starting, nil when
// h is nil or holds none. Each kernel start marks the cache in use and starts
// a pruning pass, so the cache stays bounded in a long running process.
func (h *hostCache) forKernel() compileCache {
	if h == nil {
		return nil
	}
	if h.prune != nil {
		h.prune()
	}
	return h.cache
}

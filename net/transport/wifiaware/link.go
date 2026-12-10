package wifiaware

import (
	"sync"

	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/transport"
)

// localLink wraps a pconn link so it reports link.PathLocal instead of
// link.PathLAN for IPv6 link-local addresses carried over Wi-Fi Aware.
type localLink struct {
	link.Link
}

// GetPath reports link.PathLocal for every Wi-Fi Aware link.
func (*localLink) GetPath() link.Path {
	return link.PathLocal
}

// localMessageLink wraps a link that also implements link.MessageLink while
// reporting link.PathLocal.
type localMessageLink struct {
	link.MessageLink
}

// GetPath reports link.PathLocal for every Wi-Fi Aware message link.
func (*localMessageLink) GetPath() link.Path {
	return link.PathLocal
}

// wrapPathLocal wraps lnk in a link.PathLink reporting link.PathLocal while
// preserving link.MessageLink when present.
func wrapPathLocal(lnk link.Link) link.Link {
	if ml, ok := lnk.(link.MessageLink); ok {
		return &localMessageLink{MessageLink: ml}
	}
	return &localLink{Link: lnk}
}

// pathLocalHandler wraps a transport.TransportHandler so every link produced
// by pconn.Transport reports link.PathLocal and presents the exact same wrapper
// pointer to HandleLinkEstablished and HandleLinkLost.
type pathLocalHandler struct {
	inner transport.TransportHandler
	mtx   sync.Mutex
	links map[uint64]link.Link
}

// newPathLocalHandler builds a TransportHandler decorator reporting PathLocal.
func newPathLocalHandler(inner transport.TransportHandler) *pathLocalHandler {
	return &pathLocalHandler{
		inner: inner,
		links: make(map[uint64]link.Link),
	}
}

// lookupOrWrap returns the remembered PathLocal wrapper for lnk, creating and
// storing it if not yet registered.
func (h *pathLocalHandler) lookupOrWrap(lnk link.Link) link.Link {
	// Return an existing wrapper for this UUID or record a new one.
	h.mtx.Lock()
	defer h.mtx.Unlock()
	if existing, ok := h.links[lnk.GetUUID()]; ok {
		return existing
	}
	wrapped := wrapPathLocal(lnk)
	h.links[lnk.GetUUID()] = wrapped
	return wrapped
}

// HandleLinkEstablished wraps lnk as PathLocal, remembers the wrapper by UUID,
// and forwards it to the inner handler.
func (h *pathLocalHandler) HandleLinkEstablished(lnk link.Link) {
	// Wrap and record the link under the handler mutex.
	wrapped := h.lookupOrWrap(lnk)

	// Forward the PathLocal wrapper to the inner handler.
	if h.inner != nil {
		h.inner.HandleLinkEstablished(wrapped)
	}
}

// HandleLinkLost looks up the original PathLocal wrapper for lnk and forwards
// it to the inner handler.
func (h *pathLocalHandler) HandleLinkLost(lnk link.Link) {
	// Retrieve and remove the stored wrapper so pointer identity matches.
	h.mtx.Lock()
	wrapped, ok := h.links[lnk.GetUUID()]
	if ok {
		delete(h.links, lnk.GetUUID())
	}
	h.mtx.Unlock()
	if !ok {
		wrapped = wrapPathLocal(lnk)
	}

	// Forward link loss to the inner handler.
	if h.inner != nil {
		h.inner.HandleLinkLost(wrapped)
	}
}

var (
	// _ is a type assertion.
	_ link.PathLink = (*localLink)(nil)
	// _ is a type assertion.
	_ link.PathLink = (*localMessageLink)(nil)
	// _ is a type assertion.
	_ link.MessageLink = (*localMessageLink)(nil)
	// _ is a type assertion.
	_ transport.TransportHandler = (*pathLocalHandler)(nil)
)

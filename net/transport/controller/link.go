package transport_controller

import (
	"context"
	"io"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/sirupsen/logrus"
)

// registeredLink is an immutable index entry for a mounted link.
// The session owns the link, its stream dispatch and its directive demand.
type registeredLink struct {
	// lnk supplies connection identity to the controller's indexes.
	lnk link.Link
	// mlnk supplies protocol stream operations to link demand resolvers.
	mlnk link.MountedLink
	// session runs accepted streams and holds their link demand.
	session *establishedLink
}

// establishedLink is the worker that owns a mounted link. It accepts streams
// while the link's demand remains live, and it alone closes the link: when the
// demand ends, when the controller retires the link, or when accepting fails.
type establishedLink struct {
	// le is the log entry.
	le *logrus.Entry
	// handleStream negotiates and dispatches each accepted stream.
	handleStream func(context.Context, link.Link, stream.Stream, stream.OpenOpts)
	// lnk is the link.
	lnk link.Link
	// di is the directive instance whose demand the link serves.
	di directive.Instance
	// cancel ends the worker, which closes the link, and drops the worker's
	// directive dispose callback. It is safe to call more than once.
	cancel func()
	// onExit unregisters the link once its worker has exited.
	onExit func(*establishedLink)
}

// newEstablishedLink starts the worker of a link.
// The EstablishLink directive is fulfilled on the controller bus.
func newEstablishedLink(
	le *logrus.Entry,
	rctx context.Context,
	b bus.Bus,
	lnk link.Link,
	handleStream func(context.Context, link.Link, stream.Stream, stream.OpenOpts),
	onExit func(*establishedLink),
) (*establishedLink, error) {
	// Construct an EstablishLink directive.
	// The controller will match the directive to this link.
	// Note: the directive has an UnrefDisposeDur assigned: minimum hold-open time.
	di, dir, err := b.AddDirective(
		rctx,
		link.NewEstablishLinkWithPeer(lnk.GetLocalPeer(), lnk.GetRemotePeer()),
		nil,
	)
	if err != nil {
		return nil, err
	}

	// End the worker when the directive is disposed. The directive outlives the
	// link while anyone holds a link to the peer, so cancel drops the callback:
	// a callback left registered keeps the closed link and its connection
	// reachable for as long as the directive lives.
	ctx, ctxCancel := context.WithCancel(rctx)
	relDispose := di.AddDisposeCallback(ctxCancel)
	el := &establishedLink{
		le:  le.WithField("peer-id", lnk.GetRemotePeer().String()),
		lnk: lnk,
		di:  di,
		cancel: func() {
			relDispose()
			ctxCancel()
		},
		handleStream: handleStream,
		onExit:       onExit,
	}
	go el.execute(ctx)

	// Remove the directive instance immediately.
	//
	// The directive will enter the UnrefDisposeDur hold-open timer if there
	// were no other references, and AddDisposeCallback above will be called
	// only when the directive is removed after the dispose timeout.
	dir.Release()

	return el, nil
}

// execute accepts streams until ctx ends or the link closes, then closes the
// link and unregisters it.
func (e *establishedLink) execute(ctx context.Context) {
	// Close the link when ctx ends, which also unblocks the accept loop.
	closeLink := func() { _ = e.lnk.Close() }
	stopClose := context.AfterFunc(ctx, closeLink)
	e.acceptStreams(ctx)

	// Close a link whose accept loop ended first, then end its streams.
	if stopClose() {
		closeLink()
	}
	e.cancel()

	// Leave the shared peer directive to the controller: closing the link
	// reports it lost, and flushEstablishedLink ends unreferenced demand
	// only once the peer has no other link. A link lost before its mount
	// reports no later loss, so the exit also unregisters this entry.
	if e.onExit != nil {
		e.onExit(e)
	}
}

// acceptStreams dispatches each incoming stream until the link closes.
func (e *establishedLink) acceptStreams(ctx context.Context) {
	for {
		strm, strmOpts, err := e.lnk.AcceptStream()
		if err != nil {
			// A closed link ends the loop; report any other failure.
			if err != context.Canceled && err != io.EOF && ctx.Err() == nil {
				e.le.WithError(err).Warn("link accept stream errored")
			}
			return
		}
		if strm != nil {
			go e.serveStream(ctx, strm, strmOpts)
		}
	}
}

// serveStream dispatches one accepted stream while the link's demand is live.
func (e *establishedLink) serveStream(ctx context.Context, strm stream.Stream, strmOpts stream.OpenOpts) {
	// Hold the demand this link already serves, so that it outlasts the stream
	// negotiation. Asking the bus for the peer again could start a new demand
	// after this one ended, and with it a dial that nobody wants.
	ref := e.di.AddReference(ctx, nil, false)
	defer ref.Release()

	// Refuse a stream that outlived the link or its demand.
	if ctx.Err() != nil || e.di.GetContext().Err() != nil {
		_ = strm.Close()
		return
	}
	e.handleStream(ctx, e.lnk, strm, strmOpts)
}

// retire ends the worker and releases unreferenced peer demand.
// hasNextLink keeps the demand alive while the controller replaces a link.
func (e *establishedLink) retire(hasNextLink bool) {
	// End the worker, which closes the link outside the caller's index lock.
	e.cancel()

	// End unused demand immediately when this peer has no replacement link.
	if !hasNextLink {
		_ = e.di.CloseIfUnreferenced(false)
	}
}

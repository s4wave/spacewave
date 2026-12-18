package resource_session

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	stream_api "github.com/s4wave/spacewave/net/stream/api"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// checkPinnedPeerTransport verifies that a pinned non-host plugin caller bound
// to this Session's Space does not request host-wide peer transport options
// (serve_resources or UDP bindings). It returns the caller's pinned Space ID,
// or empty when the caller is not pinned.
func (r *SessionResource) checkPinnedPeerTransport(
	ctx context.Context,
	req *s4wave_session.AccessPeerTransportRequest,
) (string, error) {
	// Skip restrictions for native, host-set, and session-gateway callers.
	pinnedRef, pinned := r.pinnedCallerSpace(ctx)
	if !pinned {
		return "", nil
	}

	// Verify the caller's Space binding matches this Session's account.
	pinnedProv := pinnedRef.GetProviderResourceRef()
	sessProv := r.session.GetSessionRef().GetProviderResourceRef()
	if pinnedProv == nil || sessProv == nil ||
		pinnedProv.GetId() == "" ||
		pinnedProv.GetProviderId() != sessProv.GetProviderId() ||
		pinnedProv.GetProviderAccountId() != sessProv.GetProviderAccountId() {
		return "", errors.New("s4wave.session.SessionResourceService/AccessPeerTransport: plugin is not bound to this Session's Space")
	}

	// Refuse host-wide resource serving and UDP listener/peer bindings.
	if req.GetServeResources() || req.GetUdpListenAddr() != "" || len(req.GetUdpPeerAddrs()) > 0 {
		return "", errors.New("s4wave.session.SessionResourceService/AccessPeerTransport: serve_resources and UDP options are not available to a plugin outside the host set")
	}
	return pinnedProv.GetId(), nil
}

// pluginAllowsPeerProtocol reports whether protocolID is scoped to spaceID and
// safe for a non-host plugin bound to spaceID to accept or dial.
//
// Core Spacewave protocols (such as RemoteResourceProtocolID, remote shell, and
// sandbox terminals) never include a Space ID segment, while Space-scoped
// plugin protocols (such as glados/resource/<spaceID> and
// /glados/host-harness/1/<spaceID>) embed the owning Space ID as a full path
// segment.
func pluginAllowsPeerProtocol(spaceID, protocolID string) bool {
	if spaceID == "" || protocolID == "" || protocolID == string(s4wave_session.RemoteResourceProtocolID) {
		return false
	}
	for _, seg := range strings.Split(protocolID, "/") {
		if seg == spaceID {
			return true
		}
	}
	return false
}

// spaceScopedStreamService wraps stream_api.SRPCStreamServiceServer for a
// pinned non-host Space plugin, refusing host port forwarding/listening and
// restricting AcceptStream and DialStream to protocols scoped to spaceID.
type spaceScopedStreamService struct {
	// spaceID is the Space that owns the calling plugin.
	spaceID string
	// inner is the underlying account stream service.
	inner stream_api.SRPCStreamServiceServer
}

// ForwardStreams is refused to non-host plugins.
func (s *spaceScopedStreamService) ForwardStreams(
	_ *stream_api.ForwardStreamsRequest,
	_ stream_api.SRPCStreamService_ForwardStreamsStream,
) error {
	return errors.New("stream.api.StreamService/ForwardStreams: not available to a plugin outside the host set")
}

// ListenStreams is refused to non-host plugins.
func (s *spaceScopedStreamService) ListenStreams(
	_ *stream_api.ListenStreamsRequest,
	_ stream_api.SRPCStreamService_ListenStreamsStream,
) error {
	return errors.New("stream.api.StreamService/ListenStreams: not available to a plugin outside the host set")
}

// AcceptStream validates the initial accept protocol against s.spaceID before
// delegating to s.inner.
func (s *spaceScopedStreamService) AcceptStream(strm stream_api.SRPCStreamService_AcceptStreamStream) error {
	// Read the initial accept config and verify its protocol stays in s.spaceID.
	first, err := strm.Recv()
	if err != nil {
		return err
	}
	protoID := first.GetConfig().GetProtocolId()
	if !pluginAllowsPeerProtocol(s.spaceID, protoID) {
		return errors.Errorf("stream protocol %q is not scoped to Space %q", protoID, s.spaceID)
	}

	// Replay the validated first message into the inner stream service.
	return s.inner.AcceptStream(&replayAcceptStream{
		SRPCStreamService_AcceptStreamStream: strm,
		first:                                first,
	})
}

// DialStream validates the initial dial protocol against s.spaceID before
// delegating to s.inner.
func (s *spaceScopedStreamService) DialStream(strm stream_api.SRPCStreamService_DialStreamStream) error {
	// Read the initial dial config and verify its protocol stays in s.spaceID.
	first, err := strm.Recv()
	if err != nil {
		return err
	}
	protoID := first.GetConfig().GetProtocolId()
	if !pluginAllowsPeerProtocol(s.spaceID, protoID) {
		return errors.Errorf("stream protocol %q is not scoped to Space %q", protoID, s.spaceID)
	}

	// Replay the validated first message into the inner stream service.
	return s.inner.DialStream(&replayDialStream{
		SRPCStreamService_DialStreamStream: strm,
		first:                              first,
	})
}

// replayAcceptStream replays the already-inspected initial AcceptStreamRequest
// once, then delegates subsequent reads directly to the underlying stream.
type replayAcceptStream struct {
	stream_api.SRPCStreamService_AcceptStreamStream
	first *stream_api.AcceptStreamRequest
}

// Recv returns the buffered initial request on the first call, then delegates.
func (r *replayAcceptStream) Recv() (*stream_api.AcceptStreamRequest, error) {
	if r.first != nil {
		msg := r.first
		r.first = nil
		return msg, nil
	}
	return r.SRPCStreamService_AcceptStreamStream.Recv()
}

// RecvTo copies the buffered initial request into m on the first call, then delegates.
func (r *replayAcceptStream) RecvTo(m *stream_api.AcceptStreamRequest) error {
	if r.first != nil {
		m.Reset()
		m.Config = r.first.GetConfig()
		m.Data = r.first.GetData()
		r.first = nil
		return nil
	}
	return r.SRPCStreamService_AcceptStreamStream.RecvTo(m)
}

// replayDialStream replays the already-inspected initial DialStreamRequest
// once, then delegates subsequent reads directly to the underlying stream.
type replayDialStream struct {
	stream_api.SRPCStreamService_DialStreamStream
	first *stream_api.DialStreamRequest
}

// Recv returns the buffered initial request on the first call, then delegates.
func (r *replayDialStream) Recv() (*stream_api.DialStreamRequest, error) {
	if r.first != nil {
		msg := r.first
		r.first = nil
		return msg, nil
	}
	return r.SRPCStreamService_DialStreamStream.Recv()
}

// RecvTo copies the buffered initial request into m on the first call, then delegates.
func (r *replayDialStream) RecvTo(m *stream_api.DialStreamRequest) error {
	if r.first != nil {
		m.Reset()
		m.Config = r.first.GetConfig()
		m.Data = r.first.GetData()
		r.first = nil
		return nil
	}
	return r.SRPCStreamService_DialStreamStream.RecvTo(m)
}

// _ is a type assertion
var _ stream_api.SRPCStreamServiceServer = (*spaceScopedStreamService)(nil)

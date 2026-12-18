package resource_session

import (
	"io"
	"strings"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	stream_api "github.com/s4wave/spacewave/net/stream/api"
	stream_api_accept "github.com/s4wave/spacewave/net/stream/api/accept"
	stream_api_dial "github.com/s4wave/spacewave/net/stream/api/dial"
	stream_api_rpc "github.com/s4wave/spacewave/net/stream/api/rpc"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

func TestPluginAllowsPeerProtocol(t *testing.T) {
	const spaceA = "01m7vm8qnw4f13sqjpvk0r6crw"
	const spaceB = "01ma15hrnb6rcqxwc0dych8a09"

	// Space-scoped plugin protocols carry the owning Space ID as a full path segment.
	allowed := []string{
		"glados/resource/" + spaceA,
		"/glados/host-harness/1/" + spaceA,
		"space/" + spaceA + "/custom",
	}
	for _, protoID := range allowed {
		if !pluginAllowsPeerProtocol(spaceA, protoID) {
			t.Errorf("pluginAllowsPeerProtocol(%q, %q) = false, want true", spaceA, protoID)
		}
	}

	// Host protocols, empty protocols, partial substrings, and other Spaces are refused.
	refused := []string{
		"",
		string(s4wave_session.RemoteResourceProtocolID),
		"glados/resource/" + spaceB,
		"/glados/host-harness/1/" + spaceB,
		"glados/resource/" + spaceA + "extra",
		"alpha/sandbox/terminal/1/box",
		"s4wave/remote-shell/1",
	}
	for _, protoID := range refused {
		if pluginAllowsPeerProtocol(spaceA, protoID) {
			t.Errorf("pluginAllowsPeerProtocol(%q, %q) = true, want false", spaceA, protoID)
		}
	}
}

type fakeStreamService struct {
	acceptMsgs []*stream_api.AcceptStreamRequest
	dialMsgs   []*stream_api.DialStreamRequest
}

func (f *fakeStreamService) ForwardStreams(*stream_api.ForwardStreamsRequest, stream_api.SRPCStreamService_ForwardStreamsStream) error {
	return nil
}

func (f *fakeStreamService) ListenStreams(*stream_api.ListenStreamsRequest, stream_api.SRPCStreamService_ListenStreamsStream) error {
	return nil
}

func (f *fakeStreamService) AcceptStream(strm stream_api.SRPCStreamService_AcceptStreamStream) error {
	for {
		msg, err := strm.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		f.acceptMsgs = append(f.acceptMsgs, msg)
	}
}

func (f *fakeStreamService) DialStream(strm stream_api.SRPCStreamService_DialStreamStream) error {
	for {
		msg, err := strm.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		f.dialMsgs = append(f.dialMsgs, msg)
	}
}

type fakeAcceptStream struct {
	srpc.Stream
	msgs []*stream_api.AcceptStreamRequest
	idx  int
}

func (f *fakeAcceptStream) Send(*stream_api.AcceptStreamResponse) error         { return nil }
func (f *fakeAcceptStream) SendAndClose(*stream_api.AcceptStreamResponse) error { return nil }
func (f *fakeAcceptStream) RecvTo(*stream_api.AcceptStreamRequest) error        { return io.EOF }
func (f *fakeAcceptStream) Recv() (*stream_api.AcceptStreamRequest, error) {
	if f.idx >= len(f.msgs) {
		return nil, io.EOF
	}
	msg := f.msgs[f.idx]
	f.idx++
	return msg, nil
}

type fakeDialStream struct {
	srpc.Stream
	msgs []*stream_api.DialStreamRequest
	idx  int
}

func (f *fakeDialStream) Send(*stream_api.DialStreamResponse) error         { return nil }
func (f *fakeDialStream) SendAndClose(*stream_api.DialStreamResponse) error { return nil }
func (f *fakeDialStream) RecvTo(*stream_api.DialStreamRequest) error        { return io.EOF }
func (f *fakeDialStream) Recv() (*stream_api.DialStreamRequest, error) {
	if f.idx >= len(f.msgs) {
		return nil, io.EOF
	}
	msg := f.msgs[f.idx]
	f.idx++
	return msg, nil
}

func TestSpaceScopedStreamService(t *testing.T) {
	const spaceA = "01m7vm8qnw4f13sqjpvk0r6crw"
	const spaceB = "01ma15hrnb6rcqxwc0dych8a09"

	inner := &fakeStreamService{}
	srv := &spaceScopedStreamService{spaceID: spaceA, inner: inner}

	// Host forwarding and listening are refused.
	if err := srv.ForwardStreams(&stream_api.ForwardStreamsRequest{}, nil); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("ForwardStreams err = %v, want not available", err)
	}
	if err := srv.ListenStreams(&stream_api.ListenStreamsRequest{}, nil); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("ListenStreams err = %v, want not available", err)
	}

	// Cross-Space and host-resource protocols are refused on AcceptStream and DialStream.
	if err := srv.AcceptStream(&fakeAcceptStream{msgs: []*stream_api.AcceptStreamRequest{
		{Config: &stream_api_accept.Config{ProtocolId: "glados/resource/" + spaceB}},
	}}); err == nil || !strings.Contains(err.Error(), "not scoped to Space") {
		t.Fatalf("AcceptStream other Space err = %v, want not scoped to Space", err)
	}
	if err := srv.DialStream(&fakeDialStream{msgs: []*stream_api.DialStreamRequest{
		{Config: &stream_api_dial.Config{ProtocolId: string(s4wave_session.RemoteResourceProtocolID)}},
	}}); err == nil || !strings.Contains(err.Error(), "not scoped to Space") {
		t.Fatalf("DialStream RemoteResourceProtocolID err = %v, want not scoped to Space", err)
	}

	// Own-Space protocols pass through and replay the first message before data packets.
	acceptIn := []*stream_api.AcceptStreamRequest{
		{Config: &stream_api_accept.Config{ProtocolId: "glados/resource/" + spaceA}},
		{Data: &stream_api_rpc.Data{Data: []byte("hello")}},
	}
	if err := srv.AcceptStream(&fakeAcceptStream{msgs: acceptIn}); err != nil {
		t.Fatalf("AcceptStream own Space: %v", err)
	}
	if len(inner.acceptMsgs) != 2 || inner.acceptMsgs[0].GetConfig().GetProtocolId() != "glados/resource/"+spaceA || string(inner.acceptMsgs[1].GetData().GetData()) != "hello" {
		t.Fatalf("replayed acceptMsgs = %+v, want config + data", inner.acceptMsgs)
	}

	dialIn := []*stream_api.DialStreamRequest{
		{Config: &stream_api_dial.Config{ProtocolId: "/glados/host-harness/1/" + spaceA}},
		{Data: &stream_api_rpc.Data{Data: []byte("world")}},
	}
	if err := srv.DialStream(&fakeDialStream{msgs: dialIn}); err != nil {
		t.Fatalf("DialStream own Space: %v", err)
	}
	if len(inner.dialMsgs) != 2 || inner.dialMsgs[0].GetConfig().GetProtocolId() != "/glados/host-harness/1/"+spaceA || string(inner.dialMsgs[1].GetData().GetData()) != "world" {
		t.Fatalf("replayed dialMsgs = %+v, want config + data", inner.dialMsgs)
	}
}

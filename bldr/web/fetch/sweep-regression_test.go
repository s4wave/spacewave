package web_fetch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
)

type stubFetchStream struct {
	SRPCFetchService_FetchStream
	ctx  context.Context
	pkts []*FetchRequest
	idx  int
}

func (s *stubFetchStream) Context() context.Context   { return s.ctx }
func (s *stubFetchStream) Send(*FetchResponse) error  { return nil }
func (s *stubFetchStream) MsgSend(srpc.Message) error { return nil }
func (s *stubFetchStream) MsgRecv(srpc.Message) error { return io.EOF }
func (s *stubFetchStream) CloseSend() error           { return nil }
func (s *stubFetchStream) Close() error               { return nil }
func (s *stubFetchStream) Recv() (*FetchRequest, error) {
	if s.idx >= len(s.pkts) {
		return nil, io.EOF
	}
	p := s.pkts[s.idx]
	s.idx++
	return p, nil
}
func (s *stubFetchStream) RecvTo(dst *FetchRequest) error {
	p, err := s.Recv()
	if err != nil {
		return err
	}
	*dst = *p
	return nil
}

func TestHandleFetchAndBodyReaderRejectWrongPacketKind(t *testing.T) {
	t.Parallel()

	// HandleFetch must reject a first packet that does not carry RequestInfo.
	strm := &stubFetchStream{
		ctx:  t.Context(),
		pkts: []*FetchRequest{{Body: &FetchRequest_RequestData{RequestData: &FetchRequestData{Done: true}}}},
	}
	called := false
	err := HandleFetch(strm, func(rw http.ResponseWriter, req *http.Request) {
		called = true
	})
	if err == nil || called {
		t.Fatalf("HandleFetch with non-RequestInfo first packet: err=%v called=%v, want error and no handler call", err, called)
	}

	// FetchBodyReader must reject a non-RequestData packet instead of looping past it.
	bodyStrm := &stubFetchStream{
		ctx: t.Context(),
		pkts: []*FetchRequest{
			{Body: &FetchRequest_RequestInfo{RequestInfo: &FetchRequestInfo{Method: "POST", Url: "http://example/"}}},
		},
	}
	reader := NewFetchBodyReader(bodyStrm)
	buf := make([]byte, 8)
	if _, err := reader.Read(buf); err == nil || errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("FetchBodyReader.Read on RequestInfo packet err = %v, want protocol error", err)
	}
}

type cancelRaceBody struct {
	cancel context.CancelFunc
}

func (b *cancelRaceBody) Read([]byte) (int, error) {
	b.cancel()
	return 0, errors.New("reader aborted by canceled context")
}

func (b *cancelRaceBody) Close() error { return nil }

type stubFetchClientStream struct {
	SRPCFetchService_FetchClient
	ctx context.Context
}

func (s *stubFetchClientStream) Context() context.Context { return s.ctx }
func (s *stubFetchClientStream) Send(*FetchRequest) error { return nil }
func (s *stubFetchClientStream) CloseSend() error         { return nil }
func (s *stubFetchClientStream) Close() error             { return nil }

func TestRequestBodySenderCancelBeforeStoppedRecordsContextCanceled(t *testing.T) {
	t.Parallel()

	// If body.Read observes context cancellation before AfterFunc sets s.stopped,
	// run must record ctx.Err() in sendErr rather than a spurious bodyErr.
	ctx, cancel := context.WithCancel(t.Context())
	s := &requestBodySender{
		strm: &stubFetchClientStream{ctx: ctx},
		body: &cancelRaceBody{cancel: cancel},
		done: make(chan struct{}),
	}
	s.run(ctx)
	if s.bodyErr != nil {
		t.Fatalf("bodyErr = %v, want nil when context was canceled", s.bodyErr)
	}
	if !errors.Is(s.sendErr, context.Canceled) {
		t.Fatalf("sendErr = %v, want context.Canceled", s.sendErr)
	}
}

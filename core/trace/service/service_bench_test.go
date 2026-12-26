package trace_service

import (
	"context"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	s4wave_trace "github.com/s4wave/spacewave/sdk/trace"
)

type benchMemProfileStream struct {
	srpc.Stream
	ctx   context.Context
	bytes int
}

func (s *benchMemProfileStream) Context() context.Context { return s.ctx }

func (s *benchMemProfileStream) Send(msg *s4wave_trace.CaptureMemoryProfileResponse) error {
	s.bytes += len(msg.GetData())
	return nil
}

func (s *benchMemProfileStream) SendAndClose(msg *s4wave_trace.CaptureMemoryProfileResponse) error {
	return s.Send(msg)
}

func BenchmarkCaptureMemoryProfile(b *testing.B) {
	svc := NewService()
	req := &s4wave_trace.CaptureMemoryProfileRequest{Profile: "heap", Debug: 0}
	strm := &benchMemProfileStream{ctx: context.Background()}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		strm.bytes = 0
		if err := svc.CaptureMemoryProfile(req, strm); err != nil {
			b.Fatal(err)
		}
		if strm.bytes == 0 {
			b.Fatal("empty profile")
		}
	}
}

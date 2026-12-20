package trace_service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"runtime"
	runtime_trace "runtime/trace"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/s4db"
	s4wave_trace "github.com/s4wave/spacewave/sdk/trace"
)

type blockingTraceStream struct {
	ctx       context.Context
	firstSent chan struct{}
	release   chan struct{}
	firstCopy []byte
	firstMsg  []byte
}

type testCPUProfileStream struct {
	ctx       context.Context
	sendErr   error
	byteCount int
}

func (s *testCPUProfileStream) Context() context.Context {
	if s.ctx == nil {
		return context.Background()
	}
	return s.ctx
}

func (s *testCPUProfileStream) MsgSend(msg srpc.Message) error {
	resp, ok := msg.(*s4wave_trace.CaptureCPUProfileResponse)
	if !ok {
		return errors.New("unexpected CPU profile response message")
	}
	return s.Send(resp)
}

func (s *testCPUProfileStream) MsgRecv(srpc.Message) error { return io.EOF }

func (s *testCPUProfileStream) CloseSend() error { return nil }

func (s *testCPUProfileStream) Close() error { return nil }

func (s *testCPUProfileStream) Send(resp *s4wave_trace.CaptureCPUProfileResponse) error {
	if s.sendErr != nil {
		return s.sendErr
	}
	s.byteCount += len(resp.GetData())
	return nil
}

func (s *testCPUProfileStream) SendAndClose(resp *s4wave_trace.CaptureCPUProfileResponse) error {
	if resp != nil {
		return s.Send(resp)
	}
	return nil
}

type testMemoryProfileStream struct {
	ctx     context.Context
	sendErr error
}

func (s *testMemoryProfileStream) Context() context.Context {
	if s.ctx == nil {
		return context.Background()
	}
	return s.ctx
}

func (s *testMemoryProfileStream) MsgSend(msg srpc.Message) error {
	resp, ok := msg.(*s4wave_trace.CaptureMemoryProfileResponse)
	if !ok {
		return errors.New("unexpected memory profile response message")
	}
	return s.Send(resp)
}

func (s *testMemoryProfileStream) MsgRecv(srpc.Message) error { return io.EOF }

func (s *testMemoryProfileStream) CloseSend() error { return nil }

func (s *testMemoryProfileStream) Close() error { return nil }

func (s *testMemoryProfileStream) Send(resp *s4wave_trace.CaptureMemoryProfileResponse) error {
	if s.sendErr != nil {
		return s.sendErr
	}
	return nil
}

func (s *testMemoryProfileStream) SendAndClose(resp *s4wave_trace.CaptureMemoryProfileResponse) error {
	if resp != nil {
		return s.Send(resp)
	}
	return nil
}

func newBlockingTraceStream(ctx context.Context) *blockingTraceStream {
	return &blockingTraceStream{
		ctx:       ctx,
		firstSent: make(chan struct{}),
		release:   make(chan struct{}),
	}
}

func (s *blockingTraceStream) Context() context.Context { return s.ctx }

func (s *blockingTraceStream) MsgSend(msg srpc.Message) error {
	resp, ok := msg.(*s4wave_trace.StopTraceResponse)
	if !ok {
		return errors.New("unexpected trace response message")
	}
	return s.Send(resp)
}

func (s *blockingTraceStream) MsgRecv(srpc.Message) error { return io.EOF }

func (s *blockingTraceStream) CloseSend() error { return nil }

func (s *blockingTraceStream) Close() error { return nil }

func (s *blockingTraceStream) Send(resp *s4wave_trace.StopTraceResponse) error {
	if s.firstMsg == nil {
		s.firstMsg = resp.GetData()
		s.firstCopy = bytes.Clone(s.firstMsg)
		close(s.firstSent)
		<-s.release
	}
	return nil
}

func (s *blockingTraceStream) SendAndClose(resp *s4wave_trace.StopTraceResponse) error {
	if resp != nil {
		return s.Send(resp)
	}
	return nil
}

func newTestTraceClient(t *testing.T, impl s4wave_trace.SRPCTraceServiceServer) s4wave_trace.SRPCTraceServiceClient {
	// Attribute trace client setup failures to the calling test.
	t.Helper()

	// Register the trace Service on an in-process RPC mux.
	mux := srpc.NewMux()
	if err := s4wave_trace.SRPCRegisterTraceService(mux, impl); err != nil {
		t.Fatal(err)
	}

	// Connect the trace client to its in-process RPC server.
	server := srpc.NewServer(mux)
	client := srpc.NewClient(srpc.NewServerPipe(server))
	return s4wave_trace.NewSRPCTraceServiceClient(client)
}

func TestTraceServiceSinglePlugin(t *testing.T) {
	// Connect an RPC client to an isolated trace Service.
	ctx := context.Background()
	client := newTestTraceClient(t, NewService())

	// Start runtime trace recording through the Service client.
	_, err := client.StartTrace(ctx, &s4wave_trace.StartTraceRequest{Label: "single-plugin"})
	if err != nil {
		t.Fatal(err)
	}

	// Record a task and region in the active runtime trace.
	traceCtx, task := runtime_trace.NewTask(ctx, "single-plugin-work")
	runtime_trace.Log(traceCtx, "phase", "single-plugin")
	runtime_trace.StartRegion(traceCtx, "single-plugin-region").End()
	task.End()

	// Stop the runtime trace and open its response stream.
	stopStrm, err := client.StopTrace(ctx, &s4wave_trace.StopTraceRequest{})
	if err != nil {
		t.Fatal(err)
	}

	// Collect all bytes returned by the trace response stream.
	var traceData []byte
	for {
		msg, err := stopStrm.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		traceData = append(traceData, msg.GetData()...)
	}

	// Require the recorded task to produce trace bytes.
	if len(traceData) == 0 {
		t.Fatal("expected non-empty trace data")
	}
}

func TestTraceServiceReplaceActive(t *testing.T) {
	// Wait for the remaining streaming calls.

	// Connect an RPC client to the trace replacement Service.
	ctx := context.Background()
	client := newTestTraceClient(t, NewService())

	// Start the first trace.
	_, err := client.StartTrace(ctx, &s4wave_trace.StartTraceRequest{Label: "first"})
	if err != nil {
		t.Fatal(err)
	}

	// Replace the first trace with a second trace without calling
	// StopTrace first.
	_, err = client.StartTrace(ctx, &s4wave_trace.StartTraceRequest{Label: "second"})
	if err != nil {
		t.Fatal(err)
	}

	// Emit work only under the second trace.
	traceCtx, task := runtime_trace.NewTask(ctx, "replace-work")
	runtime_trace.Log(traceCtx, "phase", "replace")
	task.End()

	// Stop the trace and collect its bytes.
	stopStrm, err := client.StopTrace(ctx, &s4wave_trace.StopTraceRequest{})
	if err != nil {
		t.Fatal(err)
	}

	// Collect all bytes returned by the replacement trace stream.
	var traceData []byte
	for {
		msg, err := stopStrm.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		traceData = append(traceData, msg.GetData()...)
	}

	// Require the replacement trace to contain recorded bytes.
	if len(traceData) == 0 {
		t.Fatal("expected non-empty trace data from replaced trace")
	}
}

func TestTraceServiceStopTraceOwnsStreamedBytes(t *testing.T) {
	// Wait for the remaining streaming calls.

	// Bound the lifetime of the Service and its blocked trace stream.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	service := NewService()

	// Populate the first runtime trace with task events.
	_, err := service.StartTrace(ctx, &s4wave_trace.StartTraceRequest{Label: "first"})
	if err != nil {
		t.Fatal(err)
	}
	traceCtx, task := runtime_trace.NewTask(ctx, "first-work")
	for range 256 {
		runtime_trace.Log(traceCtx, "phase", "first")
	}
	task.End()

	// Block the first trace response while retaining its original bytes.
	strm := newBlockingTraceStream(ctx)
	defer func() {
		select {
		case <-strm.release:
		default:
			close(strm.release)
		}
	}()
	errCh := make(chan error, 1)
	go func() {
		errCh <- service.StopTrace(&s4wave_trace.StopTraceRequest{}, strm)
	}()

	// Wait until the first trace response is available for comparison.
	select {
	case <-strm.firstSent:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// Record a replacement trace while the first response remains blocked.
	_, err = service.StartTrace(ctx, &s4wave_trace.StartTraceRequest{Label: "second"})
	if err != nil {
		t.Fatal(err)
	}
	secondCtx, secondTask := runtime_trace.NewTask(ctx, "second-work")
	for range 256 {
		runtime_trace.Log(secondCtx, "phase", "second")
	}
	secondTask.End()

	// Require the first response bytes to survive trace replacement.
	if !bytes.Equal(strm.firstMsg, strm.firstCopy) {
		t.Fatal("first streamed trace chunk mutated after starting replacement trace")
	}

	// Release the first trace response and require successful stream completion.
	close(strm.release)
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}

	// Drain the replacement trace through a Service RPC client.
	drain := newTestTraceClient(t, service)
	stopStrm, err := drain.StopTrace(ctx, &s4wave_trace.StopTraceRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for {
		_, err := stopStrm.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func skipTraceServicePprofOnJS(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "js" {
		t.Skip("runtime/pprof profiles are unsupported in GoScript")
	}
}

func TestTraceServiceCaptureCPUProfile(t *testing.T) {
	skipTraceServicePprofOnJS(t)
	// Require a runtime that supports streaming profile calls.

	// Connect an RPC client to an isolated profiling Service.
	ctx := context.Background()
	client := newTestTraceClient(t, NewService())

	// Request a bounded CPU profile through the Service client.
	strm, err := client.CaptureCPUProfile(ctx, &s4wave_trace.CaptureCPUProfileRequest{
		DurationMillis: 100,
		Label:          "cpu-profile-test",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Collect all bytes returned by the CPU profile stream.
	var profileData []byte
	for {
		msg, err := strm.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		profileData = append(profileData, msg.GetData()...)
	}

	// Require CPU capture to produce profile bytes.
	if len(profileData) == 0 {
		t.Fatal("expected non-empty CPU profile data")
	}
}

func TestTraceServiceRejectsBusyCPUProfile(t *testing.T) {
	// Model an existing CPU profile reservation in the Service.
	service := NewService()
	service.mtx.Lock()
	service.profileBusy = true
	service.mtx.Unlock()

	// Require the Service to reject a second CPU capture.
	err := service.CaptureCPUProfile(&s4wave_trace.CaptureCPUProfileRequest{DurationMillis: 1}, &testCPUProfileStream{})
	if err == nil || !strings.Contains(err.Error(), "already active") {
		t.Fatalf("expected busy CPU profile error, got %v", err)
	}

	// Verify that rejection preserves the existing CPU reservation.
	service.mtx.Lock()
	defer service.mtx.Unlock()
	if !service.profileBusy {
		t.Fatal("busy rejection cleared the active profile owner")
	}
	service.profileBusy = false
}

func TestTraceServiceCPUProfileCancelClearsBusy(t *testing.T) {
	skipTraceServicePprofOnJS(t)
	// Prepare a canceled context for the Service CPU capture.
	service := NewService()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Require CPU capture to return the stream cancellation error.
	err := service.CaptureCPUProfile(&s4wave_trace.CaptureCPUProfileRequest{DurationMillis: 1000}, &testCPUProfileStream{ctx: ctx})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context canceled, got %v", err)
	}

	// Verify that cancellation releases the Service CPU reservation.
	service.mtx.Lock()
	busy := service.profileBusy
	service.mtx.Unlock()
	if busy {
		t.Fatal("canceled CPU profile left profileBusy set")
	}

	// Verify that a new CPU capture succeeds after cancellation.
	strm := &testCPUProfileStream{}
	if err := service.CaptureCPUProfile(&s4wave_trace.CaptureCPUProfileRequest{DurationMillis: 1}, strm); err != nil {
		t.Fatal(err)
	}
	if strm.byteCount == 0 {
		t.Fatal("expected follow-up CPU profile bytes after cancellation cleanup")
	}
}

func TestTraceServiceCaptureMemoryProfile(t *testing.T) {
	skipTraceServicePprofOnJS(t)
	// Require a runtime that supports streaming profile calls.

	// Connect an RPC client to an isolated memory profiling Service.
	ctx := context.Background()
	client := newTestTraceClient(t, NewService())

	// Request the runtime allocation profile through the Service client.
	strm, err := client.CaptureMemoryProfile(ctx, &s4wave_trace.CaptureMemoryProfileRequest{
		Profile: "allocs",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Collect all bytes returned by the memory profile stream.
	var profileData []byte
	for {
		msg, err := strm.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		profileData = append(profileData, msg.GetData()...)
	}

	// Require memory capture to produce profile bytes.
	if len(profileData) == 0 {
		t.Fatal("expected non-empty memory profile data")
	}
}

func TestTraceServiceCaptureGoroutineProfile(t *testing.T) {
	skipTraceServicePprofOnJS(t)
	// Require a runtime that supports streaming profile calls.

	// Request the text goroutine dump through the Service client.
	ctx := context.Background()
	client := newTestTraceClient(t, NewService())
	strm, err := client.CaptureGoroutineProfile(ctx, &s4wave_trace.CaptureGoroutineProfileRequest{Debug: 1})
	if err != nil {
		t.Fatal(err)
	}
	var profileData []byte
	for {
		msg, err := strm.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		profileData = append(profileData, msg.GetData()...)
	}

	// Require the text dump header.
	if !strings.HasPrefix(string(profileData), "goroutine profile: total ") {
		t.Fatalf("unexpected goroutine profile header: %.40q", profileData)
	}

	// Reject a negative debug level.
	err = NewService().CaptureGoroutineProfile(&s4wave_trace.CaptureGoroutineProfileRequest{Debug: -1}, nil)
	if err == nil {
		t.Fatal("expected negative debug level to fail")
	}
}

func TestTraceServiceReturnsStreamingErrors(t *testing.T) {
	skipTraceServicePprofOnJS(t)
	sendErr := errors.New("send memory profile chunk")
	err := NewService().CaptureMemoryProfile(
		&s4wave_trace.CaptureMemoryProfileRequest{Profile: "allocs"},
		&testMemoryProfileStream{sendErr: sendErr},
	)
	if !errors.Is(err, sendErr) {
		t.Fatalf("expected streaming error, got %v", err)
	}
}

func TestTraceServiceGetCacheStats(t *testing.T) {
	// Give both shared caches budgets the response must report back.
	s4db.SetSharedCacheBytes(3 << 20)
	block.SetSharedDecodedBlockCacheMaxCost(5 << 20)

	// Read the process cache counters through the Service client.
	client := newTestTraceClient(t, NewService())
	resp, err := client.GetCacheStats(context.Background(), &s4wave_trace.GetCacheStatsRequest{})
	if err != nil {
		t.Fatal(err)
	}

	// Require each section to carry its cache's budget or valid counters.
	if got := resp.GetBlockCache().GetBudgetBytes(); got != 3<<20 {
		t.Fatalf("block cache budget = %d", got)
	}
	if got := resp.GetDecodedCache().GetMaxCost(); got != 5<<20 {
		t.Fatalf("decoded cache budget = %d", got)
	}
	if got := resp.GetObjectBodyCursor().GetMaxAggregateBytes(); got <= 0 {
		t.Fatalf("object body cursor max aggregate bytes = %d", got)
	}
	if got := resp.GetStage2Collector().GetActivePasses(); got < 0 {
		t.Fatalf("stage 2 collector active passes = %d", got)
	}
}

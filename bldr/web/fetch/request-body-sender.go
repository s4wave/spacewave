package web_fetch

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
)

// requestBodySender streams an HTTP request body onto a Fetch RPC stream in
// the background so roundTrip can receive early responses without blocking on
// a slow or stalled req.Body.
type requestBodySender struct {
	// strm is the Fetch client stream receiving request data packets.
	strm SRPCFetchService_FetchClient
	// body is the HTTP request body being streamed.
	body io.ReadCloser
	// done closes once the sender goroutine has exited and closed body.
	done chan struct{}
	// stopOnce ensures body is closed at most once by the sender.
	stopOnce sync.Once
	// stopped records whether stop intentionally closed body.
	stopped atomic.Bool
	// sendErr holds a stream send error observed before exit; readable after done closes.
	sendErr error
	// bodyErr holds a local body read error observed before stop; readable after done closes.
	bodyErr error
}

// startRequestBodySender launches a goroutine that streams body onto strm and
// closes body when done or when ctx cancels.
func startRequestBodySender(
	ctx context.Context,
	strm SRPCFetchService_FetchClient,
	body io.ReadCloser,
) *requestBodySender {
	s := &requestBodySender{
		strm: strm,
		body: body,
		done: make(chan struct{}),
	}
	stopAfter := context.AfterFunc(ctx, s.stop)
	go func() {
		defer close(s.done)
		defer stopAfter()
		defer s.stop()
		s.run(ctx)
	}()
	return s
}

// stop marks the sender stopped and closes the request body to unblock Read.
func (s *requestBodySender) stop() {
	s.stopped.Store(true)
	s.stopOnce.Do(func() {
		_ = s.body.Close()
	})
}

// stopAndWait stops the sender and waits for its goroutine to exit.
func (s *requestBodySender) stopAndWait() {
	s.stop()
	<-s.done
}

// run reads body chunks and sends them onto strm until EOF, cancellation, or error.
func (s *requestBodySender) run(ctx context.Context) {
	// Stream chunks up to the packet ceiling, marking the final packet done.
	buf := make([]byte, maxFetchRequestDataPacketBytes)
	for {
		if err := ctx.Err(); err != nil {
			s.sendErr = err
			return
		}
		n, err := s.body.Read(buf)
		if err != nil && err != io.EOF {
			// Check context cancellation before s.stopped so a body reader that
			// wakes from cancellation ahead of AfterFunc records cancellation
			// instead of a spurious body read error.
			if ctxErr := ctx.Err(); ctxErr != nil {
				s.sendErr = ctxErr
				return
			}
			if s.stopped.Load() {
				return
			}
			// Abort the stream on a local body read failure so both peers exit.
			s.bodyErr = err
			_ = s.strm.Close()
			return
		}
		isEOF := err == io.EOF
		if n != 0 || isEOF {
			if werr := s.strm.Send(NewFetchRequestWithData(buf[:n], isEOF)); werr != nil {
				s.sendErr = werr
				// Half-close the send side so a server waiting in Recv wakes up
				// if Send failed locally without closing the stream.
				_ = s.strm.CloseSend()
				return
			}
		}
		if isEOF {
			return
		}
	}
}

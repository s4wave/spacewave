package web_fetch

import (
	"context"
	"io"
	"net/http"
	"strconv"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
)

// maxFetchRequestDataPacketBytes bounds one request body data packet.
const maxFetchRequestDataPacketBytes = 16 * 1024

// Transport is an http.RoundTripper that sends each request over its own
// Fetch RPC stream. The request body streams concurrently with reading the
// response headers, and the transport does not carry protocol upgrades.
type Transport struct {
	// caller opens one Fetch stream per request.
	caller FetchCaller
}

// NewTransport constructs a Transport over a Fetch caller.
func NewTransport(caller FetchCaller) *Transport {
	return &Transport{caller: caller}
}

// RoundTrip sends req and returns once the response headers arrive. The
// response body reads the stream until its done packet. Closing the body
// closes the stream and any in-flight request body sender.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Close req.Body here when roundTrip did not transfer ownership to a sender.
	resp, err := roundTrip(req.Context(), t.caller, req)
	if req.Body != nil && (err != nil || req.Body == http.NoBody) {
		_ = req.Body.Close()
	}
	return resp, err
}

// roundTrip sends req on a new Fetch stream and returns the response whose
// body owns the stream.
func roundTrip(ctx context.Context, caller FetchCaller, req *http.Request) (*http.Response, error) {
	// Open the stream and send the request info before streaming any body.
	strm, err := caller(ctx)
	if err != nil {
		return nil, err
	}
	hasBody := req.Body != nil && req.Body != http.NoBody
	var infoSendErr error
	if err := strm.Send(NewFetchRequestWithInfo(req, "", hasBody)); err != nil {
		infoSendErr = err
		// Half-close the send side so a server waiting in Recv wakes up when
		// Send failed locally without closing the stream.
		_ = strm.CloseSend()
	}

	// Stream the request body concurrently so early responses (such as 403)
	// and context cancellation arrive even when req.Body is slow or stalled.
	var sender *requestBodySender
	if hasBody && infoSendErr == nil {
		sender = startRequestBodySender(ctx, strm, req.Body)
	}

	// Wait for the response info, joining any sender if receiving fails.
	fetchResp, err := strm.Recv()
	if err != nil {
		_ = strm.Close()
		sendErr := infoSendErr
		if sender != nil {
			sender.stopAndWait()
			if sender.bodyErr != nil {
				return nil, sender.bodyErr
			}
			if sendErr == nil {
				sendErr = sender.sendErr
			}
		}
		if sendErr != nil && (errors.Is(err, io.EOF) || errors.Is(err, srpc.ErrClosedBeforeCompletion)) {
			return nil, sendErr
		}
		return nil, err
	}
	info := fetchResp.GetResponseInfo()
	if info == nil {
		_ = strm.Close()
		sendErr := infoSendErr
		if sender != nil {
			sender.stopAndWait()
			if sender.bodyErr != nil {
				return nil, sender.bodyErr
			}
			if sendErr == nil {
				sendErr = sender.sendErr
			}
		}
		if sendErr != nil {
			return nil, sendErr
		}
		return nil, errors.New("expected response info as first packet")
	}

	// Build the response around the remaining data packets.
	statusCode := int(info.GetStatus())
	if statusCode == 0 {
		statusCode = http.StatusInternalServerError
	}
	header := make(http.Header)
	SetHeaders(info.GetHeaders(), header)
	contentLength := int64(-1)
	if n, err := strconv.ParseInt(header.Get("Content-Length"), 10, 64); err == nil {
		contentLength = n
	}
	return &http.Response{
		Status:        strconv.Itoa(statusCode) + " " + http.StatusText(statusCode),
		StatusCode:    statusCode,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        header,
		Body:          &fetchResponseBody{strm: strm, sender: sender},
		ContentLength: contentLength,
		Request:       req,
	}, nil
}

// fetchResponseBody reads response data packets until the done packet.
type fetchResponseBody struct {
	// strm is the Fetch stream the body owns.
	strm SRPCFetchService_FetchClient
	// sender is the background request-body sender, if the request had a body.
	sender *requestBodySender
	// buf holds unread bytes of the current packet.
	buf []byte
	// done is set once the done packet arrived.
	done bool
	// err is the sticky receive error.
	err error
}

// Read returns body bytes, io.EOF after the done packet, or
// io.ErrUnexpectedEOF when the stream ends before it.
func (b *fetchResponseBody) Read(p []byte) (int, error) {
	// Pull packets until one carries data or the body ends.
	for len(b.buf) == 0 {
		if b.done {
			return 0, io.EOF
		}
		if b.err == nil {
			b.err = b.recv()
		}
		if b.err != nil {
			return 0, b.err
		}
	}

	// Copy out of the current packet.
	n := copy(p, b.buf)
	b.buf = b.buf[n:]
	return n, nil
}

// recv receives the next data packet into buf.
func (b *fetchResponseBody) recv() error {
	// The remote always ends a complete body with a done packet.
	resp, err := b.strm.Recv()
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	if err != nil {
		return err
	}
	data, ok := resp.GetBody().(*FetchResponse_ResponseData)
	if !ok {
		return errors.New("unexpected non-data packet after info packet")
	}
	b.buf, b.done = data.ResponseData.GetData(), data.ResponseData.GetDone()
	if b.done && b.sender != nil {
		// Once the response is complete, stop any still-blocked request body read.
		b.sender.stop()
	}
	return nil
}

// Close closes the Fetch stream and waits for any request body sender to exit.
func (b *fetchResponseBody) Close() error {
	// Stop the sender first so any blocked req.Body.Read unblocks immediately.
	if b.sender != nil {
		b.sender.stop()
	}
	err := b.strm.Close()
	if b.sender != nil {
		b.sender.stopAndWait()
	}
	return err
}

// _ is a type assertion
var _ http.RoundTripper = (*Transport)(nil)

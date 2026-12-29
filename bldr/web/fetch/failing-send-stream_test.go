package web_fetch

// failingSendFetchStream wraps a Fetch client stream and fails one Send call
// with a local error without closing the underlying stream.
type failingSendFetchStream struct {
	// SRPCFetchService_FetchClient is the wrapped Fetch client stream.
	SRPCFetchService_FetchClient
	// failOn is the 1-based Send call index that returns failErr.
	failOn int
	// calls counts Send invocations so far.
	calls int
	// failErr is returned on the failOn-th Send call.
	failErr error
}

// Send returns failErr on the configured call without closing the stream.
func (s *failingSendFetchStream) Send(req *FetchRequest) error {
	s.calls++
	if s.calls == s.failOn {
		return s.failErr
	}
	return s.SRPCFetchService_FetchClient.Send(req)
}

// _ is a type assertion
var _ SRPCFetchService_FetchClient = (*failingSendFetchStream)(nil)

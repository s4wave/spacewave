package httpclient

import (
	"io"
	"net/http"
)

// maxDrainBytes is the most unread response data worth reading to keep the
// connection for another request.
const maxDrainBytes = 256 * 1024

// DrainAndCloseResponseBody drains up to maxDrainBytes of unread response data
// and closes the body. Draining the whole body lets the connection serve
// another request; a larger remainder ends the connection instead.
func DrainAndCloseResponseBody(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.CopyN(io.Discard, resp.Body, maxDrainBytes)
	_ = resp.Body.Close()
}

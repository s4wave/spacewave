// Package unixfs_oci mounts OCI/Docker image tar layers as unixfs.FSCursor
// trees over on-demand HTTP RANGE reads.
package unixfs_oci

import (
	"io"
	"net/http"
	"strconv"
	"sync/atomic"

	"github.com/pkg/errors"
)

// HTTPRangeReaderAt implements io.ReaderAt against an HTTP resource that
// supports byte Range requests, transferring only the requested byte ranges.
type HTTPRangeReaderAt struct {
	// client performs the underlying HTTP requests.
	client *http.Client
	// url is the target blob or layer URL.
	url string
	// size is the total byte length of the remote resource.
	size int64
	// headers carries optional request headers such as Authorization.
	headers http.Header
	// bytesFetched counts total response payload bytes read from the server.
	bytesFetched atomic.Int64
}

// NewHTTPRangeReaderAt constructs a range-reading io.ReaderAt for url with
// known byte length size.
func NewHTTPRangeReaderAt(client *http.Client, url string, size int64, headers http.Header) (*HTTPRangeReaderAt, error) {
	// Validate the target URL and non-negative size.
	if url == "" {
		return nil, errors.New("url is required")
	}
	if size < 0 {
		return nil, errors.New("size cannot be negative")
	}
	if client == nil {
		client = http.DefaultClient
	}

	// Copy caller headers so later mutations do not race with ReadAt.
	var hdr http.Header
	if len(headers) > 0 {
		hdr = headers.Clone()
	}
	return &HTTPRangeReaderAt{
		client:  client,
		url:     url,
		size:    size,
		headers: hdr,
	}, nil
}

// Size returns the total byte length of the remote resource.
func (r *HTTPRangeReaderAt) Size() int64 {
	return r.size
}

// BytesFetched returns the cumulative payload bytes transferred over HTTP.
func (r *HTTPRangeReaderAt) BytesFetched() int64 {
	return r.bytesFetched.Load()
}

// ReadAt reads len(p) bytes starting at byte offset off via an HTTP Range GET.
func (r *HTTPRangeReaderAt) ReadAt(p []byte, off int64) (int, error) {
	// Reject invalid offsets and handle empty or EOF reads without a round trip.
	if off < 0 {
		return 0, errors.New("negative read offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= r.size {
		return 0, io.EOF
	}

	// Clamp the requested range to the end of the remote resource.
	want := int64(len(p))
	shortEOF := false
	if off+want > r.size {
		want = r.size - off
		shortEOF = true
	}
	end := off + want - 1

	// Issue a byte-range GET request for [off, end].
	req, err := http.NewRequest(http.MethodGet, r.url, nil)
	if err != nil {
		return 0, err
	}
	for k, vals := range r.headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Range", "bytes="+strconv.FormatInt(off, 10)+"-"+strconv.FormatInt(end, 10))
	resp, err := r.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close() //nolint:errcheck

	// Accept 206 Partial Content, or 200 OK only when the full resource matches.
	fullOK := resp.StatusCode == http.StatusOK && off == 0 && want == r.size
	if resp.StatusCode != http.StatusPartialContent && !fullOK {
		return 0, errors.Errorf("range request %d-%d returned HTTP %d", off, end, resp.StatusCode)
	}

	// Read the exact requested span and record transferred bytes.
	n, err := io.ReadFull(resp.Body, p[:want])
	r.bytesFetched.Add(int64(n))
	if err != nil {
		return n, err
	}
	if shortEOF {
		return n, io.EOF
	}
	return n, nil
}

// _ is a type assertion.
var _ io.ReaderAt = (*HTTPRangeReaderAt)(nil)

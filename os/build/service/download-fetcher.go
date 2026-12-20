package os_build_service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/pkg/errors"
)

const (
	// maxDownloadArchiveBytes caps one fetched source archive at 512 MiB.
	maxDownloadArchiveBytes = 512 << 20
	// defaultDownloadTimeout bounds each upstream archive HTTP request.
	defaultDownloadTimeout = 2 * time.Minute
)

// DownloadFetcher retrieves raw archive bytes for one Buildroot DownloadRequirement
// outside the offline build sandbox.
type DownloadFetcher interface {
	// FetchArchive downloads one archive from req.GetUris() and returns its raw bytes.
	FetchArchive(ctx context.Context, req *DownloadRequirement) ([]byte, error)
}

// HTTPDownloadFetcher fetches missing source archives over HTTP(S) with bounded
// size and timeout, refusing non-HTTP(S) schemes.
type HTTPDownloadFetcher struct {
	// Client optionally overrides the HTTP client used for upstream archive fetches.
	Client *http.Client
}

// FetchArchive tries each declared HTTP(S) mirror URI until one succeeds.
func (f *HTTPDownloadFetcher) FetchArchive(ctx context.Context, req *DownloadRequirement) ([]byte, error) {
	// Validate the request and select an HTTP client with bounded timeout.
	if req == nil || len(req.GetUris()) == 0 {
		return nil, errors.Wrap(ErrDownloadFetchFailed, "no download URIs declared")
	}
	client := f.Client
	if client == nil {
		client = &http.Client{Timeout: defaultDownloadTimeout}
	}

	// Attempt each declared HTTP(S) URI in order.
	var lastErr error
	for _, rawURI := range req.GetUris() {
		uri := strings.TrimSpace(rawURI)
		if !strings.HasPrefix(uri, "https://") && !strings.HasPrefix(uri, "http://") {
			continue
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
		if err != nil {
			lastErr = err
			continue
		}
		resp, err := client.Do(httpReq)
		if err != nil {
			lastErr = err
			continue
		}
		data, rerr := readBoundedBody(resp.Body, maxDownloadArchiveBytes)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			lastErr = errors.Errorf("HTTP %d from %s", resp.StatusCode, uri)
			continue
		}
		if rerr != nil {
			lastErr = rerr
			continue
		}
		return data, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no valid http(s) URIs available")
	}
	return nil, errors.Wrapf(ErrDownloadFetchFailed, "archive %q: %v", req.GetFilename(), lastErr)
}

// readBoundedBody reads up to maxBytes from r, failing closed if the body exceeds maxBytes.
func readBoundedBody(r io.Reader, maxBytes int64) ([]byte, error) {
	// Read up to maxBytes+1 so oversized archives are detected and rejected cleanly.
	lr := io.LimitReader(r, maxBytes+1)
	data, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.Errorf("archive exceeds max size %d bytes", maxBytes)
	}
	return data, nil
}

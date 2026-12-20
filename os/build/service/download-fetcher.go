package os_build_service

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/pkg/errors"
)

const (
	// maxDownloadArchiveBytes caps one fetched source archive at 2 GiB
	// (linux-firmware tarballs exceed 640 MiB).
	maxDownloadArchiveBytes = 2 << 30
	// defaultDownloadTimeout bounds each upstream archive HTTP request.
	defaultDownloadTimeout = 10 * time.Minute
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

	// Attempt each declared HTTP(S) URI in order, falling back to the next mirror
	// when a mirror returns an HTTP error or a digest mismatch.
	expected := strings.ToLower(strings.TrimSpace(req.GetSha256()))
	checkDigest := isValidPinnedDigestHex(expected)
	var lastErr, corruptErr error
	for _, rawURI := range req.GetUris() {
		uri := NormalizeBuildrootDownloadURI(rawURI, req.GetFilename())
		if uri == "" {
			continue
		}
		data, err := fetchOneMirrorURI(ctx, client, uri)
		if err != nil {
			lastErr = err
			continue
		}
		if checkDigest {
			if actual, ok := verifyPinnedArchiveDigest(data, expected); !ok {
				corruptErr = errors.Wrapf(ErrCorruptDownload, "archive %q from %s expected digest %s, got %s", req.GetFilename(), uri, expected, actual)
				continue
			}
		}
		return data, nil
	}
	if corruptErr != nil {
		return nil, corruptErr
	}
	if lastErr == nil {
		lastErr = errors.New("no valid http(s) URIs available")
	}
	return nil, errors.Wrapf(ErrDownloadFetchFailed, "archive %q: %v", req.GetFilename(), lastErr)
}

// fetchOneMirrorURI fetches one normalized HTTP(S) URL with bounded size.
func fetchOneMirrorURI(ctx context.Context, client *http.Client, uri string) ([]byte, error) {
	// Perform the HTTP GET and enforce 200 OK and maxDownloadArchiveBytes.
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	data, rerr := readBoundedBody(resp.Body, maxDownloadArchiveBytes)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.Errorf("HTTP %d from %s", resp.StatusCode, uri)
	}
	return data, rerr
}

// NormalizeBuildrootDownloadURI converts either a direct http(s) archive URL or
// a Buildroot show-info URI ("https+https://...", "https|urlencode+https://...")
// into a concrete http(s) download URL for filename, returning "" for unsupported schemes.
func NormalizeBuildrootDownloadURI(rawURI, filename string) string {
	// Accept direct http(s) archive URLs as-is.
	trimmed := strings.TrimSpace(rawURI)
	if strings.HasPrefix(trimmed, "https://") || strings.HasPrefix(trimmed, "http://") {
		return trimmed
	}

	// Parse Buildroot "<scheme>[|<flags>]+<base-url>" declarations.
	plus := strings.IndexByte(trimmed, '+')
	if plus <= 0 || plus+1 >= len(trimmed) {
		return ""
	}
	prefix := strings.ToLower(trimmed[:plus])
	baseURL := strings.TrimSpace(trimmed[plus+1:])
	if !strings.HasPrefix(baseURL, "https://") && !strings.HasPrefix(baseURL, "http://") {
		return ""
	}
	if !strings.HasPrefix(prefix, "http") {
		return ""
	}

	// Append the archive filename when the Buildroot URI names a mirror directory.
	fname := path.Base(strings.TrimSpace(filename))
	if fname == "" || fname == "." || fname == "/" {
		return baseURL
	}
	if strings.Contains(prefix, "urlencode") {
		fname = url.PathEscape(fname)
	}
	if strings.HasSuffix(baseURL, "/"+fname) {
		return baseURL
	}
	return strings.TrimRight(baseURL, "/") + "/" + fname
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

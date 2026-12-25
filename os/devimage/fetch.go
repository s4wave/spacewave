package os_devimage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/os/container/egress"
)

const (
	// maxDownloadBytes bounds one download.
	maxDownloadBytes = 1 << 30
	// downloadAttempts is how often one download is tried before the build fails.
	downloadAttempts = 3
)

// FetchFunc opens the download at url. The caller closes it.
type FetchFunc func(ctx context.Context, url string) (io.ReadCloser, error)

// NewFetcher returns a FetchFunc over HTTPS. A lock comes from the Space, so the
// fetcher connects only to public addresses, never to the host or its private
// networks.
func NewFetcher() FetchFunc {
	client := &http.Client{Transport: &http.Transport{
		DialContext:       egress.DialPublic,
		ForceAttemptHTTP2: true,
	}}
	return func(ctx context.Context, url string) (io.ReadCloser, error) {
		// Request the download, and accept only a complete answer.
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req) //nolint:gosec // DialPublic confines the URL
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			return nil, errors.Errorf("GET %s: %s", url, resp.Status)
		}
		return resp.Body, nil
	}
}

// download writes the artifact to file, which it empties first, and checks its
// digest. A wrong digest fails at once, since another attempt would only fetch the
// same bytes.
func download(ctx context.Context, fetch FetchFunc, a *Artifact, file *os.File) error {
	// Retry a broken transfer.
	var sum string
	var err error
	for range downloadAttempts {
		sum, err = downloadOnce(ctx, fetch, a.GetUrl(), file)
		if err == nil || ctx.Err() != nil {
			break
		}
	}
	if err != nil {
		return errors.Wrapf(err, "download %s", a.GetName())
	}

	// Refuse any other file.
	if sum != a.GetSha256() {
		return errors.Errorf("download %s: sha256 is %s, not %s", a.GetName(), sum, a.GetSha256())
	}
	_, err = file.Seek(0, io.SeekStart)
	return err
}

// downloadOnce writes the download at url over file's contents and returns its
// SHA-256.
func downloadOnce(ctx context.Context, fetch FetchFunc, url string, file *os.File) (string, error) {
	// Drop what an earlier attempt or artifact wrote.
	if err := file.Truncate(0); err != nil {
		return "", err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}

	// Stream the download through the hash.
	body, err := fetch(ctx, url)
	if err != nil {
		return "", err
	}
	defer body.Close() //nolint:errcheck
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, sum), io.LimitReader(body, maxDownloadBytes+1))
	if err != nil {
		return "", err
	}
	if n > maxDownloadBytes {
		return "", errors.Errorf("%s is larger than %d bytes", url, maxDownloadBytes)
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

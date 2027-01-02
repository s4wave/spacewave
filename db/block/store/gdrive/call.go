package block_store_gdrive

import (
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/pkg/errors"
	"golang.org/x/time/rate"
)

const (
	// PacerInterval is the least time between two calls of one credential
	// once its burst is spent.
	PacerInterval = 100 * time.Millisecond
	// PacerBurst is the calls one credential may make at once.
	PacerBurst = 100
)

// errCallStalled ends an attempt Drive did not answer within the call timeout.
var errCallStalled = errors.New("google drive did not answer in time")

// callBody is an answer's body that ends its request's context on Close.
type callBody struct {
	io.ReadCloser
	// cancel ends the request's context.
	cancel context.CancelCauseFunc
}

// Close closes the body and ends the request.
func (b *callBody) Close() error {
	defer b.cancel(nil)
	return b.ReadCloser.Close()
}

// pacers holds the pacer of each credential.
var pacers sync.Map

// pacerFor returns the pacer of a credential, shared by its clients. An empty
// credential gets a pacer of its own.
func pacerFor(credential string) *rate.Limiter {
	// Give an unnamed credential its own pacer.
	if credential == "" {
		return rate.NewLimiter(rate.Every(PacerInterval), PacerBurst)
	}

	// Share the first pacer stored for the credential.
	p, _ := pacers.LoadOrStore(credential, rate.NewLimiter(rate.Every(PacerInterval), PacerBurst))
	return p.(*rate.Limiter)
}

// send makes one paced attempt at req. It returns a success answer open, and
// reads and closes an error answer into its typed error. An attempt without an
// answer after the client's call timeout fails as a transport error, which the
// caller retries. upload marks an upload, whose 403 may be the daily upload
// limit.
func (c *Client) send(ctx context.Context, upload bool, req *http.Request) (*http.Response, error) {
	// Wait for the credential's pacer.
	if err := c.pacer.Wait(ctx); err != nil {
		return nil, err
	}

	// Authorize and send the request.
	var tok string
	if c.token != nil {
		var err error
		tok, err = c.token(ctx)
		if err != nil {
			return nil, errors.Wrap(err, "google drive token")
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	reqCtx, cancel := context.WithCancelCause(ctx)
	stalled := time.AfterFunc(c.callTimeout, func() { cancel(errCallStalled) })
	resp, err := c.http.Do(req.WithContext(reqCtx))
	stalled.Stop()
	if err != nil {
		if ctx.Err() != nil {
			cancel(nil)
			return nil, ctx.Err()
		}
		if errors.Is(context.Cause(reqCtx), errCallStalled) {
			err = errCallStalled
		}
		cancel(nil)
		return nil, &transportError{err: err}
	}
	resp.Body = &callBody{ReadCloser: resp.Body, cancel: cancel}

	// Pass a success through and turn an error answer into its typed error.
	if resp.StatusCode < 400 {
		return resp, nil
	}
	defer resp.Body.Close()
	ae := readAPIError(resp, upload)

	// Drop an access token Drive refused, so the retry refreshes it.
	if resp.StatusCode == http.StatusUnauthorized && c.unauthorized != nil {
		c.unauthorized(tok)
		ae.staleToken = true
	}
	return nil, ae
}

// readAPIError reads the Drive error body of an answer.
func readAPIError(resp *http.Response, upload bool) *apiError {
	// Read the first error item of the body.
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	reason, message := parseErrorBody(data)

	// Classify the answer and keep the wait it asked for.
	e := classify(resp.StatusCode, reason, message, upload)
	if secs, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && secs > 0 {
		e.retryAfter = time.Duration(secs) * time.Second
	}
	return e
}

// readError types a failure to read an answer body.
func (c *Client) readError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return &transportError{err: err}
}

// decodeFile reads a file resource from an answer and closes it.
func (c *Client) decodeFile(ctx context.Context, resp *http.Response) (*driveFile, error) {
	// Read the whole body; a broken one leaves the call's effect unknown.
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, c.readError(ctx, err)
	}

	// Decode the resource.
	f, err := parseFileBytes(data)
	if err != nil || f.ID == "" {
		return nil, errors.Errorf("google drive answered %d without a file: %q", resp.StatusCode, data)
	}
	return f, nil
}

// backoff paces the retries of one operation.
type backoff struct {
	c *Client
	// attempt counts the failures since the last progress.
	attempt int
}

// wait sleeps before the next try of an operation that failed with err, or
// returns err when it is fatal or the attempts are spent.
func (b *backoff) wait(ctx context.Context, err error) error {
	// Give up on a fatal error or past the attempt budget.
	b.attempt++
	if !retryable(err) || b.attempt >= b.c.maxAttempts {
		return err
	}

	// Sleep the doubled delay with jitter, or as long as the server asked.
	d := b.c.minBackoff << min(b.attempt-1, 16)
	if d <= 0 || d > b.c.maxBackoff {
		d = b.c.maxBackoff
	}
	d = d/2 + rand.N(d/2+1) //nolint:gosec // jitter spreads retries; it guards no secret.
	var ae *apiError
	if errors.As(err, &ae) && ae.retryAfter > d {
		d = min(ae.retryAfter, b.c.maxBackoff)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// retry runs fn until it succeeds, backing off between tries while its
// error is retryable.
func (c *Client) retry(ctx context.Context, fn func() error) error {
	b := &backoff{c: c}
	for {
		err := fn()
		if err == nil {
			return nil
		}
		if err := b.wait(ctx, err); err != nil {
			return err
		}
	}
}

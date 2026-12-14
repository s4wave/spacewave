package reqsig

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/provider/spacewave/clouderror"
	"github.com/s4wave/spacewave/net/crypto"
)

// ErrPeerKeyUploadRefused wraps a PeerKeyBundlePath refusal. It carries the
// server's code and message but not its HTTP status, so a caller never takes
// a refused upload for a refusal of its own credential. A 401 refusal is the
// exception: DoWithKeyUpload returns it to the caller as the response.
var ErrPeerKeyUploadRefused = errors.New("peer key bundle upload refused")

// unauthorizedUpload is an upload the server refused with 401, such as
// unknown_session for a peer that is not a registered Session. It holds the
// refusal's response and buffered body, and is not modified once built, so
// a KeyUploader shares it among the requests waiting on the upload. The
// caller's own request would meet the same refusal if the server held its
// key, so DoWithKeyUpload returns the refusal to the caller, whose handling
// of a refused credential, such as a Session registering again, is the
// repair.
type unauthorizedUpload struct {
	// resp is the refusal, whose body was read into body and closed.
	resp *http.Response
	// body is the refusal's body.
	body []byte
	// code and message are the server's error code and message.
	code, message string
}

// response returns a copy of the refusal that reads its own copy of the
// body, so each caller sharing the refusal owns its response.
func (e *unauthorizedUpload) response() *http.Response {
	resp := *e.resp
	resp.Header = e.resp.Header.Clone()
	resp.Body = io.NopCloser(bytes.NewReader(e.body))
	return &resp
}

// Error describes the refusal.
func (e *unauthorizedUpload) Error() string {
	return ErrPeerKeyUploadRefused.Error() + ": " + e.code + ": " + e.message
}

// Is reports the refusal as ErrPeerKeyUploadRefused.
func (e *unauthorizedUpload) Is(target error) bool {
	return target == ErrPeerKeyUploadRefused
}

// uploadRetries bounds how many times an upload is resent after a retryable
// rate limit, and uploadMaxWait bounds the delay before each resend.
const (
	uploadRetries = 3
	uploadMaxWait = time.Minute
)

// KeyUploader shares one signer's PeerKeyBundle uploads among the requests
// that miss a server's key cache. A request reads Generation before it is
// sent. On peer_key_required it calls Upload with that generation, which
// shares the outcome of an upload completed since, so a burst of misses
// after a server restart costs one upload: an accepted upload lets the
// request send again, and a 401 refusal refuses it too. One upload runs at a
// time. The zero value is ready, and a nil KeyUploader shares nothing.
type KeyUploader struct {
	// once creates sem.
	once sync.Once
	// sem holds a token while an upload runs or its outcome is read.
	sem chan struct{}
	// gen counts uploads that were accepted or refused with 401.
	gen atomic.Uint64
	// refused is the 401 refusal of the last counted upload, or nil when it
	// was accepted. It is read and written only while holding sem.
	refused *unauthorizedUpload
}

// Generation returns the number of uploads accepted or refused with 401.
func (u *KeyUploader) Generation() uint64 {
	if u == nil {
		return 0
	}
	return u.gen.Load()
}

// Upload runs upload unless an upload was accepted or refused with 401 after
// gen was read, and reports whether it ran it. A skipped caller gets the
// later upload's 401 refusal, if it was refused, so the requests waiting on
// a refused upload do not each upload again. Any other failure is not
// counted, so a waiting caller runs its own upload. A caller waiting for a
// running upload returns when its context ends.
func (u *KeyUploader) Upload(ctx context.Context, gen uint64, upload func(context.Context) error) (bool, error) {
	// A nil KeyUploader uploads without sharing.
	if u == nil {
		return true, upload(ctx)
	}

	// Wait for the running upload, if any.
	u.once.Do(func() { u.sem = make(chan struct{}, 1) })
	select {
	case u.sem <- struct{}{}:
	case <-ctx.Done():
		return false, context.Cause(ctx)
	}
	defer func() { <-u.sem }()

	// Share the outcome of an upload counted since the request was sent.
	if u.gen.Load() != gen {
		if u.refused != nil {
			return false, u.refused
		}
		return false, nil
	}

	// Upload, counting an acceptance or a 401 refusal.
	err := upload(ctx)
	refused := (*unauthorizedUpload)(nil)
	if err != nil && !errors.As(err, &refused) {
		return true, err
	}
	u.refused = refused
	u.gen.Add(1)
	return true, err
}

// KeyBundleUploadFunc returns the upload DoWithKeyUpload runs for priv: a
// PutPeerKeyBundleRequest carrying priv's bundle, posted with cli to url and
// signed by sign on each attempt. It returns nil when priv carries no
// bundle, since the server resolves every other key without an upload.
//
// The upload is resent after a retryable rate limit of at most
// uploadMaxWait, up to uploadRetries times. A refusal wraps
// ErrPeerKeyUploadRefused; a 401 refusal also carries its response for
// DoWithKeyUpload to return.
func KeyBundleUploadFunc(
	cli *http.Client,
	url string,
	priv crypto.PrivKey,
	sign func(*http.Request, []byte) error,
) func(context.Context) error {
	upload := PeerKeyBundleUpload(priv)
	if upload == nil {
		return nil
	}
	return func(ctx context.Context) error {
		// Marshal the upload once for every attempt.
		body, err := upload.MarshalVT()
		if err != nil {
			return errors.Wrap(err, "marshal peer key bundle upload")
		}
		for attempt := 0; ; attempt++ {
			// Sign and send this attempt.
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/octet-stream")
			req.Header.Set("Accept", "application/octet-stream")
			if err := sign(req, body); err != nil {
				return err
			}
			resp, err := cli.Do(req) //nolint:gosec // The upload targets the signer's own server.
			if err != nil {
				return errors.Wrap(err, "upload peer key bundle")
			}
			respBody, err := io.ReadAll(io.LimitReader(resp.Body, errorBodyLimit))
			_ = resp.Body.Close()
			if err != nil {
				return errors.Wrap(err, "read peer key bundle upload response")
			}
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return nil
			}

			// Wait out a short retryable rate limit, else report the refusal.
			ce := clouderror.ParseResponse(resp, respBody)
			if resp.StatusCode == http.StatusUnauthorized {
				return &unauthorizedUpload{resp: resp, body: respBody, code: ce.Code, message: ce.Message}
			}
			delay := time.Duration(ce.RetryAfterSeconds) * time.Second
			if resp.StatusCode != http.StatusTooManyRequests || !ce.Retryable ||
				attempt == uploadRetries || delay <= 0 || delay > uploadMaxWait {
				return errors.Wrapf(ErrPeerKeyUploadRefused, "%s: %s", ce.Code, ce.Message)
			}
			select {
			case <-ctx.Done():
				return context.Cause(ctx)
			//gostyle:timer deadline
			case <-time.After(delay):
			}
		}
	}
}

// maxKeyUploadSends bounds the sends of one DoWithKeyUpload request.
const maxKeyUploadSends = 3

// errorBodyLimit bounds the error body read from a refusal.
const errorBodyLimit = 64 << 10

// DoWithKeyUpload sends a request with send, which must sign afresh on each
// call. When the server answers 401 CodePeerKeyRequired it uploads through u
// and sends again. A request whose upload u skipped, because another
// completed since it was sent, and that misses again uploads itself once
// more, since the shared upload may have gone to another server or been
// evicted. A request sends at most three times and runs at most one upload.
//
// A miss it cannot recover from, after its own upload or with a nil upload,
// closes the response and returns ErrPeerKeyRequired rather than the 401, so
// a caller does not repair its credential for a key cache miss. An upload
// refused with 401 returns that refusal as the response, because it refuses
// the signer's credential as the request would have been refused. Every
// other response is returned with its body intact.
func DoWithKeyUpload(
	ctx context.Context,
	u *KeyUploader,
	send func() (*http.Response, error),
	upload func(context.Context) error,
) (*http.Response, error) {
	gen := u.Generation()
	for sends, uploaded := 1, false; ; sends++ {
		// Send, returning anything but a key cache miss.
		resp, err := send()
		if err != nil {
			return nil, err
		}
		miss, err := peerKeyRequired(resp)
		if err != nil || !miss {
			return resp, err
		}
		_ = resp.Body.Close()
		if upload == nil || uploaded || sends == maxKeyUploadSends {
			return nil, errors.Wrap(ErrPeerKeyRequired, "server does not hold the signer's key")
		}

		// Upload the key bundle, or share one completed since the send.
		ran, err := u.Upload(ctx, gen, upload)
		if refused := (*unauthorizedUpload)(nil); errors.As(err, &refused) {
			return refused.response(), nil
		}
		if err != nil {
			return nil, err
		}
		uploaded = ran
		gen = u.Generation()
	}
}

// peerKeyRequired reports whether resp is a 401 CodePeerKeyRequired. It
// reads up to errorBodyLimit of a 401 body and puts the bytes back in front
// of the unread rest for the caller. It closes resp on error.
func peerKeyRequired(resp *http.Response) (bool, error) {
	// Peek at a 401 body only, restoring it for the caller.
	if resp.StatusCode != http.StatusUnauthorized {
		return false, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, errorBodyLimit))
	if err != nil {
		_ = resp.Body.Close()
		return false, errors.Wrap(err, "read 401 response")
	}
	resp.Body = &peekedBody{
		r:    io.MultiReader(bytes.NewReader(body), resp.Body),
		body: resp.Body,
	}
	return clouderror.Parse(resp.StatusCode, body).Code == CodePeerKeyRequired, nil
}

// peekedBody is a response body whose first bytes were read ahead. Read
// returns the peeked bytes and then the unread rest; Close closes the
// original body. Both methods are declared on the named type rather than
// promoted from an anonymous struct of embedded interfaces, which the
// GoScript runtime does not give a method set.
type peekedBody struct {
	// r reads the peeked bytes, then the rest of body.
	r io.Reader
	// body is the original response body that owns the connection.
	body io.ReadCloser
}

// Read reads the peeked bytes, then the rest of the original body.
func (b *peekedBody) Read(p []byte) (int, error) {
	return b.r.Read(p)
}

// Close closes the original body.
func (b *peekedBody) Close() error {
	return b.body.Close()
}

var _ io.ReadCloser = (*peekedBody)(nil)

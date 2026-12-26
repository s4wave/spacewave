package transport

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/transport/reqsig"
	bifrost_crypto "github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// SignHTTPRequest signs an HTTP request using the Spacewave SigningPayload
// proto binary wire format, at the local clock's time. A post-quantum bundle
// key sends no key headers, so a server that does not hold its key answers
// 401 peer_key_required; DoSignedHTTPRequest uploads the bundle and resends.
func SignHTTPRequest(req *http.Request, body []byte, priv bifrost_crypto.PrivKey, pid peer.ID, envPfx string) error {
	return signHTTPRequestAt(req, body, priv, pid, envPfx, time.Now())
}

// signHTTPRequestAt signs req as SignHTTPRequest does, claiming the time now.
func signHTTPRequestAt(req *http.Request, body []byte, priv bifrost_crypto.PrivKey, pid peer.ID, envPfx string, now time.Time) error {
	// Prepare the request environment, body digest, and signing timestamp.
	if envPfx == "" {
		envPfx = "spacewave"
	}
	h := sha256.Sum256(body)
	var hexBuf [sha256.Size * 2]byte
	hex.Encode(hexBuf[:], h[:])
	bodyHashHex := string(hexBuf[:])
	timestampMs := now.UnixMilli()

	// Encode the request metadata in the canonical signing payload.
	payload := &api.SigningPayload{
		EnvPrefix:     envPfx,
		Method:        req.Method,
		Path:          req.URL.Path,
		TimestampMs:   timestampMs,
		ContentLength: int64(len(body)),
		BodyHashHex:   bodyHashHex,
	}
	payloadBytes, err := payload.MarshalVT()
	if err != nil {
		return errors.Wrap(err, "marshal signing payload")
	}

	// Sign the encoded request payload with the session private key.
	sig, err := priv.Sign(payloadBytes)
	if err != nil {
		return errors.Wrap(err, "sign payload")
	}

	// Attach the peer identity and signature headers to the HTTP request.
	req.Header.Set("X-Peer-ID", pid.String())
	req.Header.Set("X-Timestamp", strconv.FormatInt(timestampMs, 10))
	req.Header.Set("X-Sw-Hash", bodyHashHex)
	req.Header.Set("X-Signature", base64.StdEncoding.EncodeToString(sig))

	// Carry a raw key the peer ID does not embed. A bundle key sends none,
	// because its bundle and signature come to about 13 KB of headers, more
	// than a CDN in front of the server accepts.
	return reqsig.SetCompactPeerKeyHeaders(req.Header, priv)
}

// DoSignedHTTPRequest signs req with body as SignHTTPRequest does and sends
// it with cli. When the server answers 401 peer_key_required it uploads
// priv's PeerKeyBundle to keyURL, the server's reqsig.PeerKeyBundlePath,
// through uploads, and signs and sends req once more. A second miss returns
// reqsig.ErrPeerKeyRequired. req's body must hold body.
func DoSignedHTTPRequest(
	cli *http.Client,
	uploads *reqsig.KeyUploader,
	keyURL string,
	req *http.Request,
	body []byte,
	priv bifrost_crypto.PrivKey,
	pid peer.ID,
	envPfx string,
) (*http.Response, error) {
	return doSignedHTTPRequestAt(cli, uploads, keyURL, req, body, priv, pid, envPfx, time.Now)
}

// doSignedHTTPRequestAt is DoSignedHTTPRequest signing each request at now().
func doSignedHTTPRequestAt(
	cli *http.Client,
	uploads *reqsig.KeyUploader,
	keyURL string,
	req *http.Request,
	body []byte,
	priv bifrost_crypto.PrivKey,
	pid peer.ID,
	envPfx string,
	now func() time.Time,
) (*http.Response, error) {
	// sign signs one request at now().
	sign := func(r *http.Request, b []byte) error {
		return signHTTPRequestAt(r, b, priv, pid, envPfx, now())
	}
	return reqsig.DoWithKeyUpload(req.Context(), uploads, func() (*http.Response, error) {
		// Sign and send req with a fresh copy of body. A request without a
		// body keeps its nil Body.
		if body != nil {
			req.Body = io.NopCloser(bytes.NewReader(body))
			req.GetBody = func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(body)), nil
			}
		}
		if err := sign(req, body); err != nil {
			return nil, err
		}
		return cli.Do(req) //nolint:gosec // The caller selects its own server.
	}, reqsig.KeyBundleUploadFunc(cli, keyURL, priv, sign))
}

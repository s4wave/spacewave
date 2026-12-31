package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/aperturerobotics/util/backoff"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/cmd/internal/duetmail"
	"github.com/s4wave/spacewave/net/crypto"
)

const (
	// userAgent names the client to the servers in front of the bridge.
	userAgent = "spacewave-duet-mail/1.0"
	// maxReplyBytes bounds an answer of the bridge.
	maxReplyBytes = 32 << 20
	// replyGrace is how long an answer may take beyond the wait asked for.
	replyGrace = 30 * time.Second
)

// client calls the bridge with requests signed by one key.
type client struct {
	// base is the public URL of the bridge, which every signature covers.
	base *url.URL
	// key signs the requests.
	key crypto.PrivKey
	// http sends them through the standard proxy and CA settings.
	http *http.Client
	// stderr receives a line for each failure that is retried.
	stderr io.Writer
}

// replyError is an error answer.
type replyError struct {
	// status is the HTTP status code.
	status int
	// code is a duetmail error code, or empty when the answer came from a
	// server in front of the bridge.
	code string
	// message explains the error.
	message string
}

// Error describes the answer.
func (e *replyError) Error() string {
	if e.code == "" {
		return fmt.Sprintf("HTTP %d from a server in front of the bridge", e.status)
	}
	return fmt.Sprintf("%s (%s)", e.message, e.code)
}

// newClient returns a client for the bridge at server.
func newClient(server string, key crypto.PrivKey, stderr io.Writer) (*client, error) {
	// Check the address.
	base, err := duetmail.ParseBaseURL(server)
	if err != nil {
		return nil, errors.Wrap(err, "--server")
	}

	// A signature covers one address, so a redirect could not succeed.
	return &client{base: base, key: key, stderr: stderr, http: &http.Client{
		Transport:     http.DefaultTransport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// call sends one signed request and returns the parsed answer.
func (c *client) call(ctx context.Context, method, path string, query url.Values, body []byte, wait time.Duration) (*fastjson.Value, error) {
	// Build and sign the request.
	ctx, cancel := context.WithTimeout(ctx, wait+replyGrace)
	defer cancel()
	target := c.base.String() + path
	if len(query) != 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body)) //nolint:gosec // The user of this command chooses the bridge.
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	if err := duetmail.SignRequest(req, body, c.base.String(), c.key, time.Now()); err != nil {
		return nil, err
	}

	// Send it and read the bounded answer.
	if len(body) != 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req) //nolint:gosec // The user of this command chooses the bridge.
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes))
	if err != nil {
		return nil, err
	}

	// Parse it. An answer that is not the bridge's JSON has no error code.
	var parser fastjson.Parser
	v, err := parser.ParseBytes(data)
	if resp.StatusCode != http.StatusOK {
		return nil, &replyError{status: resp.StatusCode, code: duetmail.String(v, "error"), message: duetmail.String(v, "message")}
	}
	if err != nil || v.Type() != fastjson.TypeObject {
		return nil, &replyError{status: resp.StatusCode}
	}
	return v, nil
}

// retry calls the bridge until it answers, waiting longer after each failure
// that may pass. It returns the context's error once ctx ends.
func (c *client) retry(ctx context.Context, attempt func() error) error {
	// Wait between one and 30 seconds.
	bo := (&backoff.Backoff{
		BackoffKind: backoff.BackoffKind_BackoffKind_EXPONENTIAL,
		Exponential: &backoff.Exponential{InitialInterval: 1000, MaxInterval: 30000, RandomizationFactor: 0.2},
	}).Construct()

	// Stop at an answer or at an error that a repeat cannot fix.
	for {
		err := attempt()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !mayPass(err) {
			return err
		}
		delay := bo.NextBackOff()
		fmt.Fprintf(c.stderr, "duet-mail: %v, trying again in %s\n", err, delay.Round(100*time.Millisecond))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay): //gostyle:timer backoff
		}
	}
}

// mayPass reports whether a repeat of the request may succeed.
func mayPass(err error) bool {
	// A request without an answer failed on the way.
	var reply *replyError
	if !errors.As(err, &reply) {
		return true
	}

	// Each repeat has a new time and nonce, and a proxy or Cloudflare may turn
	// a request away for a while.
	switch reply.code {
	case duetmail.CodeBadTime, duetmail.CodeReplayed, duetmail.CodeRateLimited, duetmail.CodeUnavailable:
		return true
	case "":
		return reply.status >= 500 || reply.status == http.StatusOK || reply.status == http.StatusForbidden ||
			reply.status == http.StatusRequestTimeout || reply.status == http.StatusTooManyRequests
	}
	return false
}

// hasCode reports whether err is an answer of the bridge with code.
func hasCode(err error, code string) bool {
	var reply *replyError
	return errors.As(err, &reply) && reply.code == code
}

// messages waits up to wait for messages after the cursor.
func (c *client) messages(ctx context.Context, after string, wait time.Duration) (*duetmail.Batch, error) {
	// Leave out an empty cursor, which selects the saved read position.
	query := waitQuery(wait)
	if after != "" {
		query.Set("after", after)
	}
	v, err := c.call(ctx, http.MethodGet, duetmail.MessagesPath, query, nil, wait)
	if err != nil {
		return nil, err
	}
	return duetmail.DecodeBatch(v)
}

// send sends text under clientMsgID and returns the bridge's answer.
func (c *client) send(ctx context.Context, clientMsgID, text string) (*fastjson.Value, error) {
	// Encode the text and post it.
	var arena fastjson.Arena
	obj := arena.NewObject()
	obj.Set("client_msg_id", arena.NewString(clientMsgID))
	obj.Set("text", arena.NewString(text))
	return c.call(ctx, http.MethodPost, duetmail.MessagesPath, nil, obj.MarshalTo(nil), 30*time.Second)
}

// ack saves cursor as the read position and returns the bridge's answer.
func (c *client) ack(ctx context.Context, cursor string) (*fastjson.Value, error) {
	var arena fastjson.Arena
	obj := arena.NewObject()
	obj.Set("cursor", arena.NewString(cursor))
	return c.call(ctx, http.MethodPost, duetmail.AckPath, nil, obj.MarshalTo(nil), 0)
}

// requestPairing asks the bridge to pair the client's key.
func (c *client) requestPairing(ctx context.Context) (*duetmail.PairStatus, error) {
	v, err := c.call(ctx, http.MethodPost, duetmail.PairPath, nil, nil, 0)
	if err != nil {
		return nil, err
	}
	return decodePairStatus(v)
}

// pairStatus waits up to wait for the decision on the pairing request.
func (c *client) pairStatus(ctx context.Context, wait time.Duration) (*duetmail.PairStatus, error) {
	v, err := c.call(ctx, http.MethodGet, duetmail.PairPath, waitQuery(wait), nil, wait)
	if err != nil {
		return nil, err
	}
	return decodePairStatus(v)
}

// decodePairStatus reads the state of a pairing request.
func decodePairStatus(v *fastjson.Value) (*duetmail.PairStatus, error) {
	expiresAt, err := time.Parse(time.RFC3339Nano, duetmail.String(v, "expires_at"))
	if err != nil {
		return nil, errors.New("the pairing answer has no valid expires_at")
	}
	return &duetmail.PairStatus{Status: duetmail.String(v, "status"), Code: duetmail.String(v, "code"), ExpiresAt: expiresAt}, nil
}

// waitQuery returns the query that asks for a wait, in whole seconds.
func waitQuery(wait time.Duration) url.Values {
	return url.Values{"wait": {strconv.Itoa(int(wait / time.Second))}}
}

// approveURL returns the address of the bridge's admin page.
func (c *client) approveURL() string {
	return strings.TrimRight(c.base.String(), "/") + "/"
}

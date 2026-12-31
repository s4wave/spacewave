// Package matrixroom is a small Matrix client for tools that send to and read
// one room over the client-server API. It honors the standard proxy and CA
// environment through http.DefaultTransport and never logs a credential.
package matrixroom

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
)

const (
	// maxResponseBytes bounds one homeserver response. A page of 100 events at
	// the 64 KiB event limit, with every body escaped, stays below it.
	maxResponseBytes = 48 << 20
	// requestTimeout bounds one request, including the longest sync wait.
	requestTimeout = 90 * time.Second
)

// Client calls the Matrix client-server API of one homeserver.
type Client struct {
	// baseURL is the homeserver URL without a trailing slash.
	baseURL string
	// token is the access token, empty before a login.
	token string
	// userAgent names the calling tool to reverse proxies.
	userAgent string
	// http sends the requests.
	http *http.Client
}

// Session is an identity with the access token a login returned for it.
type Session struct {
	// UserID is the full Matrix user ID.
	UserID string
	// DeviceID is the device the token belongs to.
	DeviceID string
	// AccessToken authenticates the session.
	AccessToken string
}

// StatusError is a homeserver answer outside the 2xx range.
type StatusError struct {
	// Method and Path name the request, without its query.
	Method, Path string
	// Status is the HTTP status code.
	Status int
	// Code is the Matrix errcode, empty when the body carries none.
	Code string
	// Message is the Matrix error text, empty when the body carries none.
	Message string
}

// Error describes the failed request.
func (e *StatusError) Error() string {
	return strings.TrimSpace(fmt.Sprintf("%s %s: HTTP %d %s %s", e.Method, e.Path, e.Status, e.Code, e.Message))
}

// NewClient returns a client for homeserver. The token may be empty until
// LoginPassword returns one.
func NewClient(homeserver, token, userAgent string) *Client {
	return &Client{
		baseURL:   strings.TrimRight(homeserver, "/"),
		token:     token,
		userAgent: userAgent,
		http: &http.Client{
			Transport: http.DefaultTransport,
			Timeout:   requestTimeout,
			// A redirect could carry a password or a token to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// Whoami returns the identity the access token belongs to.
func (c *Client) Whoami(ctx context.Context) (Session, error) {
	// Ask the homeserver rather than trusting a caller's claim.
	v, err := c.do(ctx, http.MethodGet, "/_matrix/client/v3/account/whoami", nil, nil)
	if err != nil {
		return Session{}, err
	}
	sess := parseSession(v)
	if sess.UserID == "" {
		return Session{}, errors.New("whoami returned no user_id")
	}
	sess.AccessToken = c.token
	return sess, nil
}

// LoginPassword exchanges a password for a new device session. The client
// itself stays without a token.
func (c *Client) LoginPassword(ctx context.Context, user, password, deviceName string) (Session, error) {
	// Encode the m.id.user identifier.
	var arena fastjson.Arena
	id := arena.NewObject()
	id.Set("type", arena.NewString("m.id.user"))
	id.Set("user", arena.NewString(user))

	// Encode the password request.
	req := arena.NewObject()
	req.Set("type", arena.NewString("m.login.password"))
	req.Set("identifier", id)
	req.Set("password", arena.NewString(password))
	req.Set("initial_device_display_name", arena.NewString(deviceName))

	// Post it and require a usable session.
	v, err := c.do(ctx, http.MethodPost, "/_matrix/client/v3/login", nil, req.MarshalTo(nil))
	if err != nil {
		return Session{}, err
	}
	sess := parseSession(v)
	if sess.AccessToken == "" {
		return Session{}, errors.New("login returned no access_token")
	}
	return sess, nil
}

// Logout ends the session of the client's access token.
func (c *Client) Logout(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodPost, "/_matrix/client/v3/logout", nil, []byte("{}"))
	return err
}

// Joined reports whether the account has joined roomID.
func (c *Client) Joined(ctx context.Context, roomID string) (bool, error) {
	// Read the joined room list and look for the one room.
	v, err := c.do(ctx, http.MethodGet, "/_matrix/client/v3/joined_rooms", nil, nil)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(v.GetArray("joined_rooms"), func(room *fastjson.Value) bool {
		return string(room.GetStringBytes()) == roomID
	}), nil
}

// Join joins roomID, accepting a pending invite.
func (c *Client) Join(ctx context.Context, roomID string) error {
	_, err := c.do(ctx, http.MethodPost, roomPath(roomID, "join"), nil, []byte("{}"))
	return err
}

// SendText sends one m.text message and returns its event ID. The homeserver
// answers a repeat of txnID with the first event.
func (c *Client) SendText(ctx context.Context, roomID, txnID, text string) (string, error) {
	// Encode the message content.
	var arena fastjson.Arena
	body := arena.NewObject()
	body.Set("msgtype", arena.NewString("m.text"))
	body.Set("body", arena.NewString(text))

	// Put it under the transaction ID.
	path := roomPath(roomID, "send", "m.room.message", txnID)
	v, err := c.do(ctx, http.MethodPut, path, nil, body.MarshalTo(nil))
	if err != nil {
		return "", err
	}
	eventID := string(v.GetStringBytes("event_id"))
	if eventID == "" {
		return "", errors.New("send returned no event_id")
	}
	return eventID, nil
}

// roomPath builds the escaped path of a room endpoint.
func roomPath(roomID string, parts ...string) string {
	// Escape each segment, since room and transaction IDs may hold a slash.
	var out strings.Builder
	out.WriteString("/_matrix/client/v3/rooms/")
	out.WriteString(url.PathEscape(roomID))
	for _, part := range parts {
		out.WriteByte('/')
		out.WriteString(url.PathEscape(part))
	}
	return out.String()
}

// parseSession reads the identity fields login and whoami share.
func parseSession(v *fastjson.Value) Session {
	return Session{
		UserID:      string(v.GetStringBytes("user_id")),
		DeviceID:    string(v.GetStringBytes("device_id")),
		AccessToken: string(v.GetStringBytes("access_token")),
	}
}

// do sends one JSON request and parses the JSON answer. Its errors name the
// path and the Matrix error, never the query, the request body or the token.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body []byte) (*fastjson.Value, error) {
	// Build the request.
	target := c.baseURL + path
	if len(query) != 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, errors.Errorf("%s %s: invalid homeserver URL", method, path)
	}

	// Set the headers, with the token only when the client has one.
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")
	if len(body) != 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	// Send it, dropping the URL that a transport error repeats.
	resp, err := c.http.Do(req)
	if err != nil {
		if urlErr := (*url.Error)(nil); errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, errors.Wrapf(err, "%s %s", method, path)
	}
	defer resp.Body.Close()

	// Read the answer, refusing one that the bound would cut short.
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, errors.Wrapf(err, "%s %s: read response", method, path)
	}
	if len(data) > maxResponseBytes {
		return nil, errors.Errorf("%s %s: response exceeds %d bytes", method, path, maxResponseBytes)
	}

	// Parse the answer, keeping only the Matrix fields of a refusal.
	var parser fastjson.Parser
	v, err := parser.ParseBytes(data)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, &StatusError{
			Method:  method,
			Path:    path,
			Status:  resp.StatusCode,
			Code:    string(v.GetStringBytes("errcode")),
			Message: string(v.GetStringBytes("error")),
		}
	}
	if err != nil {
		return nil, errors.Wrapf(err, "%s %s: decode response", method, path)
	}
	return v, nil
}

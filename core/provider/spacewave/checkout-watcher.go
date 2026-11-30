package provider_spacewave

import (
	"context"
	"net/url"

	websocket "github.com/aperturerobotics/go-websocket"
	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/refcount"
	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	"github.com/sirupsen/logrus"
)

// errCheckoutReconnect marks a checkout watch whose socket closed while the
// attempt is still pending, or whose outcome could not be read. The refcount
// reopens the socket after a backoff.
var errCheckoutReconnect = errors.New("checkout pending after disconnect")

// checkoutTerminal reports whether a checkout status is an outcome, such as
// completed, expired or canceled, after which the status no longer changes.
func checkoutTerminal(status string) bool {
	return status != "" && status != "pending"
}

// checkoutWatcher follows the outcome of the pending checkout over one status
// WebSocket shared by every WatchCheckoutStatus subscriber through a
// refcount. A socket that closes before it delivers an outcome, as after a
// server's try-again-later close or with an expired ticket, is followed by an
// HTTP status read, which settles the attempt with Stripe; a still pending
// attempt reopens the socket with a backoff.
type checkoutWatcher struct {
	// le is the logger.
	le *logrus.Entry
	// getClient returns the current session client.
	getClient func() *SessionClient
	// onCompleted is called when checkout status becomes "completed".
	onCompleted func()

	// bcast guards ticket and status fields.
	bcast broadcast.Broadcast
	// ticket is the current checkout WS ticket (JWT).
	ticket string
	// status is the current checkout status.
	status string

	// rc manages the WS goroutine lifecycle.
	rc *refcount.RefCount[struct{}]
}

// newCheckoutWatcher creates a new checkoutWatcher.
func newCheckoutWatcher(le *logrus.Entry, getClient func() *SessionClient, onCompleted func()) *checkoutWatcher {
	w := &checkoutWatcher{
		le:          le,
		getClient:   getClient,
		onCompleted: onCompleted,
	}
	//nolint:staticcheck // SetContext is called with the real context during setup.
	w.rc = refcount.NewRefCountWithOptions(nil, false, nil, nil, w.resolve, &refcount.Options{
		RetryBackoff: &backoff.Backoff{},
		ShouldRetry:  func(err error) bool { return errors.Is(err, errCheckoutReconnect) },
	})
	return w
}

// SetContext sets the parent lifecycle context for the WS goroutine.
func (w *checkoutWatcher) SetContext(ctx context.Context) {
	_ = w.rc.SetContext(ctx)
}

// ClearContext clears the context and stops the WS goroutine.
func (w *checkoutWatcher) ClearContext() {
	w.rc.ClearContext()
}

// SetTicket stores a new checkout ticket and resets status to pending.
func (w *checkoutWatcher) SetTicket(ticket string) {
	w.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		w.ticket = ticket
		w.status = "pending"
		broadcast()
	})
}

// GetStatus returns the current checkout status.
func (w *checkoutWatcher) GetStatus() string {
	var status string
	w.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		status = w.status
	})
	return status
}

// WaitStatus returns the current status and a channel to wait for changes.
func (w *checkoutWatcher) WaitStatus() (<-chan struct{}, string) {
	var ch <-chan struct{}
	var status string
	w.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		ch = getWaitCh()
		status = w.status
	})
	return ch, status
}

// HasTicket returns true if a checkout ticket has been set.
func (w *checkoutWatcher) HasTicket() bool {
	var has bool
	w.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		has = w.ticket != ""
	})
	return has
}

// AddRef adds a subscriber reference, starting the WS goroutine if needed.
func (w *checkoutWatcher) AddRef() *refcount.Ref[struct{}] {
	return w.rc.AddRef(nil)
}

// publish stores a checkout status for the subscribers and runs onCompleted
// when the checkout completed.
func (w *checkoutWatcher) publish(status string) {
	w.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		w.status = status
		broadcast()
	})
	if status == "completed" && w.onCompleted != nil {
		w.onCompleted()
	}
}

// resolve is the RefCount resolver that follows the checkout until its outcome.
func (w *checkoutWatcher) resolve(ctx context.Context, _ func()) (struct{}, func(), error) {
	// Read the checkout ticket and require one before dialing.
	var ticket string
	w.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		ticket = w.ticket
	})
	if ticket == "" {
		return struct{}{}, nil, errors.New("no checkout ticket")
	}

	// Follow the status socket until it delivers an outcome.
	wsErr := w.runWebSocket(ctx, ticket)
	if wsErr == nil || ctx.Err() != nil {
		return struct{}{}, nil, wsErr
	}

	// The socket closed first, so read the outcome over HTTP, and reopen the
	// socket after a backoff while the attempt is still pending.
	status, err := w.readStatus(ctx, ticket)
	if err != nil {
		return struct{}{}, nil, errors.Wrapf(errCheckoutReconnect, "%v; read status: %v", wsErr, err)
	}
	if !checkoutTerminal(status) {
		return struct{}{}, nil, errors.Wrapf(errCheckoutReconnect, "%v", wsErr)
	}
	w.publish(status)
	return struct{}{}, nil, nil
}

// readStatus reads the outcome of the checkout attempt the ticket names over
// HTTP. A status that names no checkout outcome, such as a subscription
// status a server answered before it read attempts by ticket, reads as
// pending, so the watch keeps following the attempt instead of reporting a
// checkout that may have completed as expired.
func (w *checkoutWatcher) readStatus(ctx context.Context, ticket string) (string, error) {
	// Require a ready session client before reading.
	client := w.getClient()
	if client == nil {
		return "", errors.New("session client not ready")
	}

	// Read the status and map it onto the checkout outcomes.
	resp, err := client.GetCheckoutStatus(ctx, ticket)
	if err != nil {
		return "", err
	}
	switch status := resp.GetStatus(); status {
	case "completed", "expired", "canceled":
		return status, nil
	default:
		return "pending", nil
	}
}

// runWebSocket dials the checkout WS and reads status messages.
func (w *checkoutWatcher) runWebSocket(ctx context.Context, ticket string) error {
	// Require a ready session client before building the WS URL.
	client := w.getClient()
	if client == nil {
		return errors.New("session client not ready")
	}

	// Build WS URL with ticket as query param. The dialer maps http(s) to
	// ws(s), and the endpoint may be the serving origin "/".
	wsPath, err := url.JoinPath(client.baseURL, "/api/billing/checkout/ws")
	if err != nil {
		return errors.Wrap(err, "build checkout websocket URL")
	}
	wsURL := wsPath + "?tk=" + url.QueryEscape(ticket)

	// Dial the checkout websocket and hold the connection open.
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return errors.Wrap(err, "dial checkout websocket")
	}
	defer conn.CloseNow()

	// Read status frames until a terminal status completes the checkout.
	for {
		_, data, rErr := conn.Read(ctx)
		if rErr != nil {
			// Only a terminal status frame completes the checkout. A close,
			// including a normal close, is a disconnect.
			return errors.Wrap(rErr, "read checkout websocket")
		}

		// Decode the frame and require a status body.
		var frame api.WsBillingCheckoutServerFrame
		if err := frame.UnmarshalVT(data); err != nil {
			w.le.WithError(err).Warn("failed to unmarshal checkout ws message")
			continue
		}
		body, ok := frame.GetBody().(*api.WsBillingCheckoutServerFrame_Status)
		if !ok || body.Status == nil {
			w.le.Warn("checkout ws message missing status frame")
			continue
		}
		// Publish the outcome and stop.
		msg := body.Status
		if msg.GetType() == "checkout_status" && checkoutTerminal(msg.GetStatus()) {
			w.publish(msg.GetStatus())
			conn.Close(websocket.StatusNormalClosure, "received terminal status")
			return nil
		}
	}
}

// CreateCheckoutSession creates or resumes a Cloud Checkout Session. A pending
// session's status ticket is kept so WatchCheckoutStatus can follow it.
func (a *ProviderAccount) CreateCheckoutSession(
	ctx context.Context,
	req *s4wave_provider_spacewave.CreateCheckoutSessionRequest,
) (*api.CheckoutResponse, error) {
	// Create the session with the current signer.
	cli, err := a.GetSessionClient()
	if err != nil {
		return nil, err
	}
	resp, err := cli.CreateCheckoutSession(ctx, req)
	if err != nil {
		return nil, err
	}

	// Keep a pending session's ticket for the status watch.
	if resp.GetStatus() == "pending" && resp.GetWsTicket() != "" {
		a.checkoutWatcher.SetTicket(resp.GetWsTicket())
	}
	return resp, nil
}

// WatchCheckoutStatus calls fn with the current checkout status and again at
// each change, keeping the shared checkout watch running meanwhile. It returns
// nil after fn sees an outcome, such as "completed", "expired" or "canceled",
// or the first error from fn or ctx.
func (a *ProviderAccount) WatchCheckoutStatus(ctx context.Context, fn func(status string) error) error {
	ref := a.checkoutWatcher.AddRef()
	defer ref.Release()

	for {
		ch, status := a.checkoutWatcher.WaitStatus()
		if err := fn(status); err != nil {
			return err
		}
		if checkoutTerminal(status) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

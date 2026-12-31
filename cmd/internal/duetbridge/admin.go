package duetbridge

import (
	"context"
	"crypto/subtle"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/cmd/internal/duetmail"
	"github.com/s4wave/spacewave/cmd/internal/matrixroom"
	"github.com/s4wave/spacewave/net/peer"
)

const (
	// maxFormBytes bounds a form of the admin page.
	maxFormBytes = 16 << 10
	// signInDevice names the short Matrix session a sign-in opens.
	signInDevice = "duet bridge sign-in"
)

// errSignIn is the one outcome of every wrong user ID or password.
var errSignIn = errors.New("the user ID or the password is wrong")

// serveSignIn checks the admin's password with the homeserver and opens a
// session. It keeps neither the password nor the Matrix session.
func (b *Bridge) serveSignIn(w http.ResponseWriter, r *http.Request) {
	// Accept the form only from this page, and only a few times.
	if !b.sameOrigin(r) {
		b.renderSignIn(w, http.StatusForbidden, "Your browser sent this form from another page. Open this page again and sign in here.")
		return
	}
	if !b.signInLimit.allow(b.clientAddr(r)) {
		b.renderSignIn(w, http.StatusTooManyRequests, "Too many sign-in attempts. Try again in 15 minutes.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		b.renderSignIn(w, http.StatusBadRequest, "The form could not be read. Try again.")
		return
	}

	// Check the one-time token or the Matrix account and password.
	var err error
	if b.conf.AdminTokenFile != "" && (b.conf.AdminUser == "" || r.PostForm.Get("token") != "") {
		err = b.checkAdminToken(r.PostForm.Get("token"))
	} else {
		err = b.checkAdmin(r.Context(), r.PostForm.Get("user"), r.PostForm.Get("password"))
	}
	if errors.Is(err, errSignIn) {
		b.le.Warn("a sign-in to the admin page was refused")
		msg := "That user ID and password do not match the admin account. Try again."
		if b.conf.AdminTokenFile != "" && b.conf.AdminUser == "" {
			msg = "That one-time token is wrong or has already been used."
		}
		b.renderSignIn(w, http.StatusUnauthorized, msg)
		return
	}
	if err != nil {
		b.le.WithError(err).Warn("a sign-in to the admin page could not be checked")
		b.renderSignIn(w, http.StatusServiceUnavailable, "The sign-in could not be checked. Try again in a minute.")
		return
	}

	// Open the session and load the page without the form.
	cookie, err := b.sessions.open()
	if err != nil {
		b.le.WithError(err).Error("opening an admin session failed")
		b.renderSignIn(w, http.StatusInternalServerError, "The bridge could not open a session. Try again.")
		return
	}
	http.SetCookie(w, cookie)
	b.le.Info("the admin signed in")
	redirectToPage(w, r)
}

// checkAdminToken verifies submitted against the single-use token file and
// removes the file immediately upon match.
func (b *Bridge) checkAdminToken(submitted string) error {
	// Serialize reads and removal so only one caller can consume a token.
	submitted = strings.TrimSpace(submitted)
	if len(submitted) < 16 {
		return errSignIn
	}
	b.adminTokenMtx.Lock()
	defer b.adminTokenMtx.Unlock()

	// Read the private token file; a missing file means no active token.
	want, err := duetmail.ReadSecretFile(b.conf.AdminTokenFile)
	if errors.Is(err, os.ErrNotExist) {
		return errSignIn
	}
	if err != nil {
		return err
	}
	if len(want) < 16 {
		return errSignIn
	}

	// Compare in constant time and delete the file before opening a session.
	if subtle.ConstantTimeCompare([]byte(submitted), []byte(want)) != 1 {
		return errSignIn
	}
	if err := os.Remove(b.conf.AdminTokenFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// checkAdmin returns nil when password belongs to the admin account, and
// errSignIn when the homeserver or the account name says otherwise.
func (b *Bridge) checkAdmin(ctx context.Context, user, password string) error {
	// Send no password of another account to the homeserver, so the page is no
	// way to guess one. A name without a server means the admin's server.
	name, _, _ := strings.Cut(b.conf.AdminUser, ":")
	user = "@" + strings.TrimPrefix(strings.TrimSpace(user), "@")
	if !strings.EqualFold(user, b.conf.AdminUser) && !strings.EqualFold(user, name) || password == "" {
		return errSignIn
	}

	// Exchange the password for a Matrix session.
	login := matrixroom.NewClient(b.conf.Homeserver, "", userAgent)
	sess, err := login.LoginPassword(ctx, b.conf.AdminUser, password, signInDevice)
	var status *matrixroom.StatusError
	if errors.As(err, &status) && (status.Status == http.StatusForbidden || status.Status == http.StatusUnauthorized) {
		return errSignIn
	}
	if err != nil {
		return err
	}

	// End that session whatever happens next, and ask the homeserver itself
	// whose it is.
	admin := matrixroom.NewClient(b.conf.Homeserver, sess.AccessToken, userAgent)
	defer b.endMatrixSession(ctx, admin)
	self, err := admin.Whoami(ctx)
	if err != nil {
		return err
	}
	if self.UserID != b.conf.AdminUser {
		return errSignIn
	}
	return nil
}

// endMatrixSession logs out the Matrix session a sign-in opened, even when the
// browser has disconnected.
func (b *Bridge) endMatrixSession(ctx context.Context, admin *matrixroom.Client) {
	// Try again once, since a session left open would hold a live token.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	err := admin.Logout(ctx)
	if err != nil {
		err = admin.Logout(ctx)
	}
	if err != nil {
		b.le.WithError(err).Errorf("could not log out the Matrix session named %q, so remove it in the account's Matrix settings", signInDevice)
	}
}

// adminForm wraps the handler of a form that only the signed-in admin may send.
func (b *Bridge) adminForm(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Require the session, this page as the origin and the form's token.
		sess, ok := b.sessions.get(r)
		if !ok {
			b.renderSignIn(w, http.StatusUnauthorized, "Your session ended. Sign in again.")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
		if err := r.ParseForm(); err != nil || !b.sameOrigin(r) || !sess.allowsForm(r.PostForm.Get("csrf")) {
			b.renderAdmin(w, http.StatusForbidden, sess, "The bridge could not confirm that this form came from this page. Try again.")
			return
		}
		next(w, r)
	}
}

// serveSignOut ends the admin's session.
func (b *Bridge) serveSignOut(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, b.sessions.close(r))
	redirectToPage(w, r)
}

// serveApprove pairs the key of a waiting request.
func (b *Bridge) serveApprove(w http.ResponseWriter, r *http.Request) {
	b.servePairDecision(w, r, true)
}

// serveReject turns a waiting request down.
func (b *Bridge) serveReject(w http.ResponseWriter, r *http.Request) {
	b.servePairDecision(w, r, false)
}

// servePairDecision applies the admin's decision on one pairing request.
func (b *Bridge) servePairDecision(w http.ResponseWriter, r *http.Request, approve bool) {
	// Decide the request that has the code the admin saw.
	err := b.pairing.decide(r.PostForm.Get("code"), approve)
	if err != nil {
		b.renderFailure(w, r, err)
		return
	}
	b.le.WithField("approved", approve).Info("the admin decided a pairing request")
	redirectToPage(w, r)
}

// serveRevoke ends the pairing of one key.
func (b *Bridge) serveRevoke(w http.ResponseWriter, r *http.Request) {
	// Revoke the key, which also ends the requests it has waiting.
	id, err := peer.IDB58Decode(r.PostForm.Get("peer"))
	if err != nil {
		b.renderFailure(w, r, errPairGone)
		return
	}
	found, err := b.keys.revoke(id)
	if err != nil {
		b.renderFailure(w, r, err)
		return
	}
	b.le.WithField("found", found).Info("the admin revoked a key")
	redirectToPage(w, r)
}

// renderFailure shows the admin page with what went wrong.
func (b *Bridge) renderFailure(w http.ResponseWriter, r *http.Request, err error) {
	// Explain the expected failures and log the others.
	status, notice := http.StatusInternalServerError, "The bridge could not save the change. Try again."
	switch {
	case errors.Is(err, errPairGone):
		status, notice = http.StatusConflict, "That request expired or was already decided."
	case errors.Is(err, errTooManyKeys):
		status, notice = http.StatusConflict, "Too many keys are paired. Revoke one first."
	default:
		b.le.WithError(err).Error("saving a change from the admin page failed")
	}
	sess, _ := b.sessions.get(r)
	b.renderAdmin(w, status, sess, notice)
}

// sameOrigin reports whether a browser sent r's form from this page. A browser
// always names the origin of a form it posts, so a request without one is
// refused.
func (b *Bridge) sameOrigin(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	return r.Header.Get("Origin") == b.origin && (site == "" || site == "same-origin")
}

// clientAddr names the caller for the rate limits.
func (b *Bridge) clientAddr(r *http.Request) string {
	// Read the address from the reverse proxy's header when one is configured.
	raw := r.Header.Get(b.conf.ClientIPHeader)
	if b.conf.ClientIPHeader == "" {
		raw, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return "unknown"
	}

	// Count an IPv6 network as one caller, since a home gets a whole /64.
	addr = addr.Unmap().WithZone("")
	if addr.Is6() {
		if prefix, err := addr.Prefix(64); err == nil {
			return prefix.String()
		}
	}
	return addr.String()
}

// redirectToPage sends the browser to the page after a form, so that a reload
// does not send the form again.
func redirectToPage(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, duetmail.BasePath+"/", http.StatusSeeOther)
}

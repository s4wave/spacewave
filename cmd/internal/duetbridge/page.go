package duetbridge

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"html/template"
	"net/http"
	"time"

	"github.com/s4wave/spacewave/cmd/internal/duetmail"
	"github.com/s4wave/spacewave/net/peer"
)

// pageSource is the template of the admin page.
//
//go:embed page.html
var pageSource string

// pageStyle is the style sheet of the admin page.
//
//go:embed page.css
var pageStyle string

// pageTemplate is the parsed admin page.
var pageTemplate = template.Must(template.New("page").Parse(pageSource))

// pagePolicy lets the page apply its own style sheet and send forms to its own
// origin, and nothing else. It allows no script and no frame.
var pagePolicy = "default-src 'none'; style-src 'sha256-" + styleHash() + "'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// pageData fills the template.
type pageData struct {
	// Style is the style sheet that pagePolicy allows.
	Style template.CSS
	// Base is the path the forms are under.
	Base string
	// Notice is what went wrong, or empty.
	Notice string
	// SignedIn selects the admin's view over the sign-in form.
	SignedIn bool
	// UseToken renders the single-use token sign-in form instead of Matrix login.
	UseToken bool
	// Admin is the admin's identity label, shown only when signed in.
	Admin string
	// CSRF is the token of the session's forms.
	CSRF string
	// Connected reports whether the bridge is reading the room.
	Connected bool
	// Unread is the number of messages the client has not handled.
	Unread int
	// Requests holds the pairing requests that wait.
	Requests []pageKey
	// Keys holds the paired keys.
	Keys []pageKey
}

// pageKey is one key on the page.
type pageKey struct {
	// Peer is the key's peer ID.
	Peer string
	// Code is the pairing code of a request.
	Code string
	// Fingerprint is what the admin compares.
	Fingerprint string
	// Since is when a paired key was approved.
	Since string
	// Until is when the request or the key expires.
	Until string
}

// servePage shows the sign-in form or the admin's view.
func (b *Bridge) servePage(w http.ResponseWriter, r *http.Request) {
	sess, ok := b.sessions.get(r)
	if !ok {
		b.renderSignIn(w, http.StatusOK, "")
		return
	}
	b.renderAdmin(w, http.StatusOK, sess, "")
}

// renderSignIn writes the page for a visitor. It names no account.
func (b *Bridge) renderSignIn(w http.ResponseWriter, status int, notice string) {
	b.render(w, status, &pageData{
		Notice:   notice,
		UseToken: b.conf.AdminTokenFile != "" && b.conf.AdminUser == "",
	})
}

// renderAdmin writes the page for the signed-in admin.
func (b *Bridge) renderAdmin(w http.ResponseWriter, status int, sess adminSession, notice string) {
	// Describe the bridge.
	_, unread, _ := b.mailbox.unreadAfter(0)
	adminLabel := b.conf.AdminUser
	if adminLabel == "" {
		adminLabel = "one-time token"
	}
	data := &pageData{
		Notice:    notice,
		SignedIn:  true,
		Admin:     adminLabel,
		CSRF:      sess.csrf,
		Connected: b.connected.Load(),
		Unread:    unread,
	}

	// List the requests and the paired keys.
	for _, req := range b.pairing.pending() {
		data.Requests = append(data.Requests, pageKey{
			Peer: req.peer.String(), Code: req.code, Fingerprint: fingerprint(req.peer), Until: pageTime(req.expiresAt),
		})
	}
	for _, key := range b.keys.list() {
		data.Keys = append(data.Keys, pageKey{
			Peer: key.peer.String(), Fingerprint: fingerprint(key.peer), Since: pageTime(key.pairedAt), Until: pageTime(key.expiresAt),
		})
	}
	b.render(w, status, data)
}

// render writes the page.
func (b *Bridge) render(w http.ResponseWriter, status int, data *pageData) {
	// Build the whole page first, so an error cannot leave half of one.
	data.Style = template.CSS(pageStyle) //nolint:gosec // The style sheet is part of this program.
	data.Base = duetmail.BasePath
	var out bytes.Buffer
	if err := pageTemplate.Execute(&out, data); err != nil {
		b.le.WithError(err).Error("building the admin page failed")
		http.Error(w, "The page could not be built.", http.StatusInternalServerError)
		return
	}

	// Send it.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(out.Bytes())
}

// fingerprint returns the fingerprint of a key that has already signed a
// request, and so is known to be valid.
func fingerprint(id peer.ID) string {
	text, err := duetmail.Fingerprint(id)
	if err != nil {
		return "unknown"
	}
	return text
}

// pageTime writes a time for a person. The page has no script that could turn
// it into the reader's own time zone.
func pageTime(t time.Time) string {
	return t.UTC().Format("Jan 2, 2006, 15:04 UTC")
}

// styleHash returns the hash by which pagePolicy allows the style sheet.
func styleHash() string {
	sum := sha256.Sum256([]byte(pageStyle))
	return base64.StdEncoding.EncodeToString(sum[:])
}

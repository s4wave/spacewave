package duetbridge

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"sync"
	"time"

	"github.com/s4wave/spacewave/cmd/internal/duetmail"
)

const (
	// cookieName holds the admin's session. Browsers accept the prefix only on
	// a Secure cookie.
	cookieName = "__Secure-duet-admin"
	// sessionLifetime is how long the admin stays signed in.
	sessionLifetime = 30 * time.Minute
	// maxSessions bounds the sessions open at one time.
	maxSessions = 4
)

// adminSession is one signed-in browser.
type adminSession struct {
	// csrf is the token each form of the session must return.
	csrf string
	// expiresAt is when the session ends.
	expiresAt time.Time
}

// sessionStore holds the admin's sessions in memory, so a restart ends them.
type sessionStore struct {
	// clock returns the current time.
	clock func() time.Time
	// mtx guards sessions.
	mtx sync.Mutex
	// sessions is keyed by the SHA-256 of the cookie value.
	sessions map[[sha256.Size]byte]adminSession
}

// open starts a session and returns its cookie.
func (s *sessionStore) open() (*http.Cookie, error) {
	// Choose the secrets.
	token, err := randomToken()
	if err != nil {
		return nil, err
	}
	csrf, err := randomToken()
	if err != nil {
		return nil, err
	}

	// Drop ended sessions, then the one closest to its end when full.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	now := s.clock()
	var oldest [sha256.Size]byte
	for key, sess := range s.sessions {
		if !now.Before(sess.expiresAt) {
			delete(s.sessions, key)
			continue
		}
		if first, ok := s.sessions[oldest]; !ok || sess.expiresAt.Before(first.expiresAt) {
			oldest = key
		}
	}
	if len(s.sessions) >= maxSessions {
		delete(s.sessions, oldest)
	}

	// Store the session under the hash of its token.
	s.sessions[sha256.Sum256([]byte(token))] = adminSession{csrf: csrf, expiresAt: now.Add(sessionLifetime)}
	return sessionCookie(token, int(sessionLifetime/time.Second)), nil
}

// get returns the session of r's cookie.
func (s *sessionStore) get(r *http.Request) (adminSession, bool) {
	// Look the cookie up by its hash.
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		return adminSession{}, false
	}
	s.mtx.Lock()
	defer s.mtx.Unlock()
	sess, ok := s.sessions[sha256.Sum256([]byte(cookie.Value))]
	return sess, ok && s.clock().Before(sess.expiresAt)
}

// close ends the session of r's cookie and returns a cookie that clears it.
func (s *sessionStore) close(r *http.Request) *http.Cookie {
	// Forget the session, so a copy of the cookie stops working too.
	if cookie, err := r.Cookie(cookieName); err == nil {
		s.mtx.Lock()
		delete(s.sessions, sha256.Sum256([]byte(cookie.Value)))
		s.mtx.Unlock()
	}
	return sessionCookie("", -1)
}

// allowsForm reports whether a form carries the session's token.
func (s adminSession) allowsForm(token string) bool {
	return subtle.ConstantTimeCompare([]byte(s.csrf), []byte(token)) == 1
}

// sessionCookie returns the session cookie with value for maxAge seconds.
func sessionCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     cookieName,
		Value:    value,
		Path:     duetmail.BasePath,
		MaxAge:   maxAge,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	}
}

// randomToken returns 256 random bits in URL-safe base64.
func randomToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

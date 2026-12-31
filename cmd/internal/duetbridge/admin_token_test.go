package duetbridge

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/cmd/internal/duetmail"
	"github.com/sirupsen/logrus"
)

func TestAdminOneTimeTokenSignInConsumesFile(t *testing.T) {
	// Create a bridge configured solely with a one-time admin token file.
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "admin-token")
	const secret = "0123456789abcdef0123456789abcdef"
	if err := duetmail.WriteFileAtomic(tokenPath, []byte(secret+"\n")); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	le := logrus.NewEntry(logrus.New())
	b, err := newBridge(le, Config{
		Homeserver:     "http://127.0.0.1:65535",
		Token:          "bridge-token",
		Room:           "!room:example",
		AdminTokenFile: tokenPath,
		PublicURL:      "https://example.org/duet",
		StateDir:       filepath.Join(dir, "state"),
	}, time.Now)
	if err != nil {
		t.Fatalf("newBridge: %v", err)
	}
	handler := b.Handler()

	// Confirm the sign-in page shows the one-time token form.
	req := httptest.NewRequest(http.MethodGet, "https://example.org/duet/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `name="token"`) {
		t.Fatalf("sign-in page status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Refuse a wrong token and keep the file intact.
	postToken := func(val string) *httptest.ResponseRecorder {
		form := url.Values{"token": {val}}.Encode()
		r := httptest.NewRequest(http.MethodPost, "https://example.org/duet/sign-in", strings.NewReader(form))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "https://example.org")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if rec = postToken("wrong-token-value-123456"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token status=%d, want 401", rec.Code)
	}

	// Accept the right token once and delete the token file immediately.
	if rec = postToken(secret); rec.Code != http.StatusSeeOther {
		t.Fatalf("valid token status=%d body=%q, want 303", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
		t.Fatalf("expected token file removed, stat err=%v", err)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("expected admin session cookie")
	}

	// Confirm the session cookie opens the signed-in admin page.
	req = httptest.NewRequest(http.MethodGet, "https://example.org/duet/", nil)
	req.AddCookie(cookies[0])
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "one-time token") {
		t.Fatalf("admin page status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Refuse a second sign-in with the consumed token.
	if rec = postToken(secret); rec.Code != http.StatusUnauthorized {
		t.Fatalf("reused token status=%d, want 401", rec.Code)
	}
}

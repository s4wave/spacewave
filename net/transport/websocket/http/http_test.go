package websocket_http

import (
	"net/url"
	"testing"

	bifrost_http "github.com/s4wave/spacewave/net/http"
	"github.com/sirupsen/logrus"
)

// TestResolveLookupHTTPHandlerMatchesPatterns checks that the controller
// resolves only the URLs it serves, so another handler can answer the rest.
func TestResolveLookupHTTPHandlerMatchesPatterns(t *testing.T) {
	// Serve one pattern.
	ctrl, err := NewWebSocketHttp(logrus.NewEntry(logrus.New()), nil, &Config{HttpPatterns: []string{"/ws"}})
	if err != nil {
		t.Fatal(err)
	}

	// Look up a served and an unserved path.
	for path, want := range map[string]int{"/ws": 1, "/other": 0} {
		dir := bifrost_http.NewLookupHTTPHandler("GET", &url.URL{Path: path}, "")
		res, err := ctrl.ResolveLookupHTTPHandler(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != want {
			t.Errorf("%s has %d resolvers, want %d", path, len(res), want)
		}
	}
}

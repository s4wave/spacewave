package matrixroom

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pkg/errors"
)

// message returns the JSON of a message event whose ID and body are name.
func message(name string) string {
	return fmt.Sprintf(`{"type":"m.room.message","event_id":%q,"sender":"@a:b","origin_server_ts":1,"content":{"msgtype":"m.text","body":%q}}`, name, name)
}

// syncWith runs one sync against a server that answers it with sync and the
// history page before each token with pages.
func syncWith(t *testing.T, sync string, pages map[string]string) (string, string, error) {
	// Serve the scripted answers.
	t.Helper()
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests++; requests > 2*maxEmptyPages {
			t.Error("the backfill does not end")
			http.Error(w, "stop", http.StatusInternalServerError)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/sync") {
			_, _ = io.WriteString(w, sync)
			return
		}
		page, ok := pages[r.URL.Query().Get("from")]
		if !ok {
			page = pages["*"]
			page = strings.ReplaceAll(page, "NEXT", fmt.Sprint("t", requests))
		}
		if page == "" {
			http.Error(w, `{"errcode":"M_UNKNOWN","error":"boom"}`, http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, page)
	}))
	defer srv.Close()

	// Join the IDs in the order Sync returned them.
	events, next, err := NewClient(srv.URL, "secret-token", "test").Sync(context.Background(), "!r:b", "s0", 0)
	ids := make([]string, 0, len(events))
	for _, ev := range events {
		ids = append(ids, ev.ID)
	}
	return strings.Join(ids, " "), next, err
}

// limited returns a capped sync that holds the message e5.
func limited(prevBatch string) string {
	return `{"next_batch":"s9","rooms":{"join":{"!r:b":{"timeline":{"limited":true,` + prevBatch + `"events":[` + message("e5") + `]}}}}}`
}

// TestSyncBackfill checks how a gap is filled when a homeserver pages in ways
// the specification allows.
func TestSyncBackfill(t *testing.T) {
	// Each case ends with every message after s0, oldest first.
	for name, test := range map[string]struct {
		sync  string
		pages map[string]string
		want  string
	}{
		"an empty page before older messages": {
			sync: limited(`"prev_batch":"p3",`),
			pages: map[string]string{
				"p3": `{"end":"p2","chunk":[]}`,
				"p2": `{"end":"p1","chunk":[` + message("e4") + `,` + message("e3") + `]}`,
				"p1": `{"chunk":[` + message("e2") + `]}`,
			},
			want: "e2 e3 e4 e5",
		},
		"no prev_batch": {
			sync:  limited(""),
			pages: map[string]string{"s9": `{"end":"s0","chunk":[` + message("e5") + `,` + message("e4") + `]}`},
			want:  "e4 e5",
		},
		"a last token that repeats": {
			sync:  limited(`"prev_batch":"p1",`),
			pages: map[string]string{"p1": `{"end":"p1","chunk":[` + message("e4") + `]}`},
			want:  "e4 e5",
		},
		"new tokens without messages": {
			sync:  limited(`"prev_batch":"p1",`),
			pages: map[string]string{"*": `{"end":"NEXT","chunk":[]}`},
			want:  "e5",
		},
		"events that are not messages": {
			sync:  limited(`"prev_batch":"p1",`),
			pages: map[string]string{"p1": `{"chunk":[{"type":"m.room.member","event_id":"x"},{"type":"m.room.message","event_id":"redacted","content":{}},` + message("e4") + `]}`},
			want:  "e4 e5",
		},
	} {
		got, next, err := syncWith(t, test.sync, test.pages)
		if err != nil || got != test.want || next != "s9" {
			t.Errorf("%s: got %q at %q, %v, want %q", name, got, next, err, test.want)
		}
	}
}

// TestSyncFailures checks that a failure returns no position to save and names
// no credential.
func TestSyncFailures(t *testing.T) {
	// Fail a page in the middle of the gap.
	got, next, err := syncWith(t, limited(`"prev_batch":"p2",`), map[string]string{"p2": `{"end":"p1","chunk":[` + message("e4") + `]}`})
	if err == nil || got != "" || next != "" {
		t.Fatalf("failed page: got %q at %q, %v", got, next, err)
	}
	if !strings.Contains(err.Error(), "M_UNKNOWN") || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("failed page: %v", err)
	}

	// Report that the account was removed from the room.
	_, next, err = syncWith(t, `{"next_batch":"s9","rooms":{"leave":{"!r:b":{}}}}`, nil)
	if !errors.Is(err, ErrNotJoined) || next != "" {
		t.Fatalf("removed account: %q, %v", next, err)
	}
}

// TestClientDoesNotFollowRedirects checks that a password stays with the
// homeserver it was meant for.
func TestClientDoesNotFollowRedirects(t *testing.T) {
	// Redirect a login to another server.
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer srv.Close()
	if _, err := NewClient(srv.URL, "", "test").LoginPassword(context.Background(), "u", "p", "d"); err == nil || reached {
		t.Fatalf("login followed a redirect: %t, %v", reached, err)
	}
}

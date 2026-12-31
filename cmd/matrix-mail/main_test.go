package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aperturerobotics/fastjson"
)

func TestMatrixMailLoginSendAndRead(t *testing.T) {
	const (
		fakeToken = "tok-test-only"
		roomID    = "!room:example"
		userID    = "@duet:example"
	)
	var sentBody string
	syncCall := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != userAgent {
			t.Errorf("User-Agent = %q, want %q", got, userAgent)
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/_matrix/client/v3/login":
			_, _ = io.WriteString(w, `{"user_id":"@duet:example","access_token":"tok-test-only","device_id":"DEV1"}`)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/_matrix/client/v3/rooms/"):
			if r.Header.Get("Authorization") != "Bearer "+fakeToken {
				t.Errorf("missing Bearer auth on send")
			}
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read send body: %v", err)
			}
			var p fastjson.Parser
			v, err := p.ParseBytes(raw)
			if err != nil {
				t.Errorf("parse send body: %v", err)
			}
			sentBody = string(v.GetStringBytes("body"))
			_, _ = io.WriteString(w, `{"event_id":"$ev1"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/_matrix/client/v3/sync":
			if r.Header.Get("Authorization") != "Bearer "+fakeToken {
				t.Errorf("missing Bearer auth on sync")
			}
			syncCall++
			if syncCall == 1 {
				_, _ = io.WriteString(w, `{"next_batch":"s1","rooms":{"join":{"!room:example":{"timeline":{"events":[`+
					`{"type":"m.room.message","event_id":"$self","sender":"@duet:example","content":{"msgtype":"m.text","body":"skip me"}},`+
					`{"type":"m.room.message","event_id":"$peer1","sender":"@glados:example","content":{"msgtype":"m.text","body":"hello duet"}}`+
					`]}}}}}`)
				return
			}
			if got := r.URL.Query().Get("since"); got != "s1" {
				t.Errorf("since = %q, want s1", got)
			}
			_, _ = io.WriteString(w, `{"next_batch":"s2","rooms":{"join":{}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cursorPath := filepath.Join(dir, "cursor")

	// Save login via stdin with 0600 permissions.
	var out, errBuf bytes.Buffer
	err := run(context.Background(),
		[]string{"login", "--config", cfgPath, "--server", srv.URL, "--user", "duet", "--room", roomID, "--password-stdin"},
		strings.NewReader("pw-test"), &out, &errBuf,
	)
	if err != nil {
		t.Fatalf("login failed: %v", err)
	}
	if strings.Contains(out.String(), fakeToken) {
		t.Fatalf("login output leaked token: %q", out.String())
	}
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("config mode = %o, want 0600", perm)
	}

	// Send a message and verify event ID output.
	out.Reset()
	err = run(context.Background(), []string{"send", "--config", cfgPath}, strings.NewReader("ping from duet\n"), &out, &errBuf)
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if sentBody != "ping from duet" || strings.TrimSpace(out.String()) != "$ev1" {
		t.Fatalf("send got body=%q out=%q", sentBody, out.String())
	}

	// First read skips self, prints peer message, and writes cursor s1.
	out.Reset()
	err = run(context.Background(), []string{"read", "--config", cfgPath, "--cursor-file", cursorPath, "--once"}, nil, &out, &errBuf)
	if err != nil {
		t.Fatalf("first read failed: %v", err)
	}
	if strings.Contains(out.String(), "skip me") || !strings.Contains(out.String(), "hello duet") {
		t.Fatalf("unexpected read output: %q", out.String())
	}

	// Second read sends since=s1 and exits cleanly with no output.
	out.Reset()
	err = run(context.Background(), []string{"read", "--config", cfgPath, "--cursor-file", cursorPath, "--once"}, nil, &out, &errBuf)
	if err != nil {
		t.Fatalf("second read failed: %v", err)
	}
	if out.String() != "" {
		t.Fatalf("expected empty second read, got %q", out.String())
	}
}

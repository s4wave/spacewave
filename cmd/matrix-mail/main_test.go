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

func TestMatrixMailLimitedSyncBackfillsChronologically(t *testing.T) {
	const (
		fakeToken = "tok-test-only"
		roomID    = "!room:example"
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/_matrix/client/v3/sync":
			if got := r.URL.Query().Get("since"); got != "s0" {
				t.Errorf("since = %q, want s0", got)
			}
			if got := r.URL.Query().Get("filter"); !strings.Contains(got, roomID) || !strings.Contains(got, "m.room.message") {
				t.Errorf("sync filter missing room or msg type: %q", got)
			}
			_, _ = io.WriteString(w, `{"next_batch":"s1","rooms":{"join":{"!room:example":{"timeline":{"limited":true,"prev_batch":"p2","events":[`+
				`{"type":"m.room.message","event_id":"$e4","sender":"@glados:example","content":{"msgtype":"m.text","body":"m4"}},`+
				`{"type":"m.room.message","event_id":"$e5","sender":"@glados:example","content":{"msgtype":"m.text","body":"m5"}}`+
				`]}}}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/_matrix/client/v3/rooms/!room:example/messages":
			q := r.URL.Query()
			if q.Get("dir") != "b" || q.Get("to") != "s0" {
				t.Errorf("unexpected messages query: %s", q.Encode())
			}
			switch q.Get("from") {
			case "p2":
				_, _ = io.WriteString(w, `{"end":"p1","chunk":[`+
					`{"type":"m.room.message","event_id":"$e4","sender":"@glados:example","content":{"msgtype":"m.text","body":"m4"}},`+
					`{"type":"m.room.message","event_id":"$e3","sender":"@glados:example","content":{"msgtype":"m.text","body":"m3"}}`+
					`]}`)
			case "p1":
				_, _ = io.WriteString(w, `{"end":"s0","chunk":[`+
					`{"type":"m.room.message","event_id":"$e2","sender":"@glados:example","content":{"msgtype":"m.text","body":"m2"}},`+
					`{"type":"m.room.message","event_id":"$e1","sender":"@glados:example","content":{"msgtype":"m.text","body":"m1"}}`+
					`]}`)
			default:
				t.Errorf("unexpected from=%q", q.Get("from"))
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cursorPath := filepath.Join(dir, "cursor")
	if err := writeFileAtomic(cfgPath, []byte(`{"homeserver":"`+srv.URL+`","user_id":"@duet:example","room_id":"`+roomID+`","access_token":"`+fakeToken+`"}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := writeFileAtomic(cursorPath, []byte("s0\n"), 0o600); err != nil {
		t.Fatalf("write cursor: %v", err)
	}

	var out, errBuf bytes.Buffer
	err := run(context.Background(), []string{"read", "--config", cfgPath, "--cursor-file", cursorPath, "--once"}, nil, &out, &errBuf)
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}

	want := strings.Join([]string{
		"[$e1 @glados:example]", "m1",
		"[$e2 @glados:example]", "m2",
		"[$e3 @glados:example]", "m3",
		"[$e4 @glados:example]", "m4",
		"[$e5 @glados:example]", "m5",
	}, "\n") + "\n"
	if out.String() != want {
		t.Fatalf("got output:\n%s\nwant:\n%s", out.String(), want)
	}
	gotCursor, err := os.ReadFile(cursorPath)
	if err != nil {
		t.Fatalf("read cursor: %v", err)
	}
	if strings.TrimSpace(string(gotCursor)) != "s1" {
		t.Fatalf("cursor = %q, want s1", string(gotCursor))
	}
}

func TestMatrixMailLimitedSyncKeepsCursorOnBackfillError(t *testing.T) {
	const (
		fakeToken = "tok-test-only"
		roomID    = "!room:example"
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/_matrix/client/v3/sync":
			_, _ = io.WriteString(w, `{"next_batch":"s1","rooms":{"join":{"!room:example":{"timeline":{"limited":true,"prev_batch":"p2","events":[`+
				`{"type":"m.room.message","event_id":"$e5","sender":"@glados:example","content":{"msgtype":"m.text","body":"m5"}}`+
				`]}}}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/_matrix/client/v3/rooms/!room:example/messages":
			http.Error(w, "boom", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cursorPath := filepath.Join(dir, "cursor")
	if err := writeFileAtomic(cfgPath, []byte(`{"homeserver":"`+srv.URL+`","user_id":"@duet:example","room_id":"`+roomID+`","access_token":"`+fakeToken+`"}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := writeFileAtomic(cursorPath, []byte("s0\n"), 0o600); err != nil {
		t.Fatalf("write cursor: %v", err)
	}

	var out, errBuf bytes.Buffer
	err := run(context.Background(), []string{"read", "--config", cfgPath, "--cursor-file", cursorPath, "--once"}, nil, &out, &errBuf)
	if err == nil {
		t.Fatalf("expected error on backfill failure")
	}
	if out.String() != "" {
		t.Fatalf("expected no output on backfill failure, got %q", out.String())
	}
	gotCursor, err := os.ReadFile(cursorPath)
	if err != nil {
		t.Fatalf("read cursor: %v", err)
	}
	if strings.TrimSpace(string(gotCursor)) != "s0" {
		t.Fatalf("cursor advanced on failure: got %q, want s0", string(gotCursor))
	}
}

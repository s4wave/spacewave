package block_store_ftps

import (
	"bytes"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/pkg/errors"
	"github.com/spf13/afero"
)

// newFailureClient starts a server holding the objects b/d/x and b/d/y and
// returns it with a client.
func newFailureClient(t *testing.T) (*testServer, *Client) {
	t.Helper()
	addr, tlsConf, srv := startCountingServer(t)
	client := NewClient(Config{Addr: addr, Logins: []Login{{User: "user", Password: "pass"}}, TLSConfig: tlsConf, MaxSessions: 2})
	t.Cleanup(client.Close)
	for _, key := range []string{"d/x", "d/y"} {
		if err := client.PutObject(t.Context(), "b", key, []byte("old"), ""); err != nil {
			t.Fatal(err)
		}
	}
	return srv, client
}

// listKeys lists the keys of bucket b under prefix.
func listKeys(t *testing.T, client *Client, prefix string) ([]string, error) {
	t.Helper()
	var keys []string
	err := client.ListObjects(t.Context(), "b", prefix, func(key string, _ int64) error {
		keys = append(keys, key)
		return nil
	})
	return keys, err
}

// TestListFailureIsNotEmpty checks that a directory the server fails to list
// fails the listing: a pack store drops every pack a listing lacks. A missing
// directory still lists nothing.
func TestListFailureIsNotEmpty(t *testing.T) {
	// Fail the listing of the directory that holds the objects.
	srv, client := newFailureClient(t)
	srv.setRefusals(func(name string) error {
		if strings.HasSuffix(name, "/d") {
			return errors.New("input/output error")
		}
		return nil
	}, nil)
	for _, prefix := range []string{"", "d/"} {
		if keys, err := listKeys(t, client, prefix); err == nil {
			t.Fatalf("listing %q the server failed = %v; want an error", prefix, keys)
		}
	}

	// List the objects once the server recovers.
	srv.setRefusals(nil, nil)
	if keys, err := listKeys(t, client, ""); err != nil || !slices.Equal(keys, []string{"d/x", "d/y"}) {
		t.Fatalf("listing = %v, %v; want both objects", keys, err)
	}

	// List directories that do not exist, at any depth.
	for _, prefix := range []string{"none/", "none/deeper/still/"} {
		if keys, err := listKeys(t, client, prefix); err != nil || len(keys) != 0 {
			t.Fatalf("missing directory %q = %v, %v; want nothing", prefix, keys, err)
		}
	}
}

// TestListCallbackErrorKeepsSession checks that an error of the callback ends
// the listing after one call, on the session it ran on.
func TestListCallbackErrorKeepsSession(t *testing.T) {
	// Stop the listing at the first object.
	srv, client := newFailureClient(t)
	logins := srvLogins(srv, "user")
	stop, calls := errors.New("stop"), 0
	err := client.ListObjects(t.Context(), "b", "", func(string, int64) error {
		calls++
		return stop
	})
	if !errors.Is(err, stop) || calls != 1 {
		t.Fatalf("listing = %v after %d calls; want the callback's error after one", err, calls)
	}

	// Use the client again and expect no new login.
	if _, err := listKeys(t, client, ""); err != nil {
		t.Fatal(err)
	}
	if got := srvLogins(srv, "user"); got != logins {
		t.Fatalf("%d logins, want %d", got, logins)
	}
}

// TestReplaceKeepsObject replaces an object on a server that refuses to rename
// over one, and checks that a replacement the server then refuses leaves the
// old object, and that neither outcome leaves another file.
func TestReplaceKeepsObject(t *testing.T) {
	// Refuse every rename onto an existing file, and the next upload's own.
	srv, client := newFailureClient(t)
	refuse := true
	srv.setRefusals(nil, func(from, to string) error {
		if _, err := srv.fs.Stat(to); err == nil {
			return errors.New("file exists")
		}
		data, err := afero.ReadFile(srv.fs, from)
		if err != nil {
			return err
		}
		if refuse && bytes.Equal(data, []byte("new")) {
			return errors.New("permission denied")
		}
		return nil
	})

	// Fail the replacement and read the old object.
	if err := client.PutObject(t.Context(), "b", "d/x", []byte("new"), ""); err == nil {
		t.Fatal("refused replacement succeeded")
	}
	checkObjects(t, srv, client, map[string]string{"x": "old", "y": "old"})

	// Replace it once the server takes the rename.
	refuse = false
	if err := client.PutObject(t.Context(), "b", "d/x", []byte("new"), ""); err != nil {
		t.Fatal(err)
	}
	checkObjects(t, srv, client, map[string]string{"x": "new", "y": "old"})
}

// checkObjects checks the client reads want from b/d, and that the server holds
// no other file there.
func checkObjects(t *testing.T, srv *testServer, client *Client, want map[string]string) {
	t.Helper()

	// Read every wanted object.
	for name, data := range want {
		body, err := client.GetObject(t.Context(), "b", "d/"+name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		got, err := io.ReadAll(body)
		if err != nil || string(got) != data {
			t.Fatalf("object %s = %q, %v; want %q", name, got, err, data)
		}
	}

	// List the server's directory.
	infos, err := afero.ReadDir(srv.fs, "/b/d")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(infos))
	for _, info := range infos {
		names = append(names, info.Name())
	}
	if !slices.Equal(names, slices.Sorted(maps.Keys(want))) {
		t.Fatalf("server holds %v; want only %v", names, slices.Sorted(maps.Keys(want)))
	}
}

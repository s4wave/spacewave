package block_store_s3

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// TestHTTPClientKeepsBatchConnections runs two rounds of a foreground batch's
// concurrent reads and checks that the second round opens no connection.
func TestHTTPClientKeepsBatchConnections(t *testing.T) {
	// Hold every request of a round until all have arrived, so each needs a
	// connection of its own.
	var round atomic.Pointer[sync.WaitGroup]
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		wg := round.Load()
		wg.Done()
		wg.Wait()
		_, _ = io.WriteString(w, "block")
	}))
	var opened atomic.Int64
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	// Run the rounds one after the other.
	client := newHTTPClient()
	defer client.CloseIdleConnections()
	for range 2 {
		var arrived, done sync.WaitGroup
		arrived.Add(readBatchForegroundReads)
		round.Store(&arrived)
		for range readBatchForegroundReads {
			done.Go(func() {
				resp, err := client.Get(srv.URL)
				if err != nil {
					t.Error(err)
					arrived.Done()
					return
				}
				defer resp.Body.Close()
				if _, err := io.Copy(io.Discard, resp.Body); err != nil {
					t.Error(err)
				}
			})
		}
		done.Wait()
	}

	// The second round reuses the first round's connections.
	if n := opened.Load(); n != readBatchForegroundReads {
		t.Fatalf("opened %d connections; want %d", n, readBatchForegroundReads)
	}
}

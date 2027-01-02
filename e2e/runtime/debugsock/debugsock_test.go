//go:build !js

package debugsock

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/e2e/runtime"
	s4wave_debug "github.com/s4wave/spacewave/sdk/debug"
)

type stubEvalClient struct {
	calls []string
	fn    func(code string) (string, error)
}

func (s *stubEvalClient) EvalJS(_ context.Context, req *s4wave_debug.EvalJSRequest) (*s4wave_debug.EvalJSResponse, error) {
	s.calls = append(s.calls, req.GetCode())
	if s.fn == nil {
		return &s4wave_debug.EvalJSResponse{Result: `"ok"`}, nil
	}
	res, err := s.fn(req.GetCode())
	if err != nil {
		return &s4wave_debug.EvalJSResponse{Error: err.Error()}, nil
	}
	return &s4wave_debug.EvalJSResponse{Result: res}, nil
}

func TestAdapterCoreActionsAndFailureArtifacts(t *testing.T) {
	// Exercise route navigation, typing, file upload, and route assertion over stub EvalJS.
	stub := &stubEvalClient{
		fn: func(code string) (string, error) {
			if code == "window.location.href" {
				return `"http://localhost:5173/#/u/1/drive"`, nil
			}
			if strings.Contains(code, "outerHTML") {
				var arena fastjson.Arena
				obj := arena.NewObject()
				obj.Set("url", arena.NewString("http://localhost:5173/#/u/1/drive"))
				obj.Set("title", arena.NewString("Spacewave Drive"))
				obj.Set("readyState", arena.NewString("complete"))
				obj.Set("textExcerpt", arena.NewString("getting-started.md"))
				obj.Set("html", arena.NewString("<html><body>getting-started.md</body></html>"))
				return string(obj.MarshalTo(nil)), nil
			}
			return `"ok"`, nil
		},
	}
	adapter := New(context.Background(), stub, Options{Timeout: 2 * time.Second})

	// Verify OpenRoute, Type, UploadFile, ExpectRoute, and ReloadPage dispatch clean JS.
	if err := adapter.OpenRoute("/quickstart/drive"); err != nil {
		t.Fatalf("OpenRoute failed: %v", err)
	}
	if err := adapter.Type("Folder name", "demo"); err != nil {
		t.Fatalf("Type failed: %v", err)
	}
	if err := adapter.UploadFile("input[type='file']", runtime.File{
		Name:     "probe.txt",
		MIMEType: "text/plain",
		Contents: []byte("hello"),
	}); err != nil {
		t.Fatalf("UploadFile failed: %v", err)
	}
	if err := adapter.ExpectRoute("/u/1/drive"); err != nil {
		t.Fatalf("ExpectRoute failed: %v", err)
	}
	if err := adapter.ExpectRoute("/missing-route"); err == nil {
		t.Fatal("expected ExpectRoute mismatch to fail")
	}
	if err := adapter.ReloadPage(); err != nil {
		t.Fatalf("ReloadPage failed: %v", err)
	}

	// Verify unsupported single-tab operations return SkipError.
	if !runtime.IsUnsupported(adapter.ResetSession(runtime.SessionFreshInstall)) {
		t.Fatal("expected SessionFreshInstall to return SkipError")
	}

	// Verify CaptureFailureArtifacts writes failure.json and dom.html.
	artRoot := t.TempDir()
	outDir, err := adapter.CaptureFailureArtifacts(artRoot, "drive.upload", errors.New("injected break"))
	if err != nil {
		t.Fatalf("CaptureFailureArtifacts failed: %v", err)
	}
	metaBytes, err := os.ReadFile(filepath.Join(outDir, "failure.json"))
	if err != nil {
		t.Fatalf("read failure.json: %v", err)
	}
	if !strings.Contains(string(metaBytes), "injected break") || !strings.Contains(string(metaBytes), "Spacewave Drive") {
		t.Fatalf("unexpected failure.json: %s", string(metaBytes))
	}
	domBytes, err := os.ReadFile(filepath.Join(outDir, "dom.html"))
	if err != nil {
		t.Fatalf("read dom.html: %v", err)
	}
	if !strings.Contains(string(domBytes), "getting-started.md") {
		t.Fatalf("unexpected dom.html: %s", string(domBytes))
	}
}

// socketBridge answers EvalJS over a real socket, failing the first probes the
// way a reloading page does.
type socketBridge struct {
	s4wave_debug.SRPCDebugBridgeServiceServer
	// failures counts the readiness probes still to fail.
	failures atomic.Int32
}

// EvalJS accepts the reload and fails the readiness probes that follow it.
func (b *socketBridge) EvalJS(_ context.Context, req *s4wave_debug.EvalJSRequest) (*s4wave_debug.EvalJSResponse, error) {
	if strings.Contains(req.GetCode(), "readyState") && b.failures.Add(-1) >= 0 {
		return &s4wave_debug.EvalJSResponse{Error: "page is reloading"}, nil
	}
	return &s4wave_debug.EvalJSResponse{Result: `"complete"`}, nil
}

func TestReloadKeepsOneConnection(t *testing.T) {
	// Serve a bridge whose page fails its first three readiness probes.
	bridge := &socketBridge{}
	bridge.failures.Store(3)
	mux := srpc.NewMux()
	if err := s4wave_debug.SRPCRegisterDebugBridgeService(mux, bridge); err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(t.TempDir(), "s.sock")
	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()

	// Report when each accepted connection ends.
	var accepted atomic.Int32
	ended := make(chan struct{}, 64)
	go func() {
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			go func() {
				if mc, err := srpc.NewMuxedConn(conn, false, nil); err == nil {
					_ = srpc.NewServer(mux).AcceptMuxedConn(t.Context(), mc)
				}
				ended <- struct{}{}
			}()
		}
	}()

	// Reload through the default reconnect, then close the adapter.
	adapter, err := Dial(t.Context(), sockPath, Options{Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.ReloadPage(); err != nil {
		t.Fatal(err)
	}
	if err := adapter.Close(); err != nil {
		t.Fatal(err)
	}

	// Every connection the adapter opened ends with it.
	opened := accepted.Load()
	if opened < 2 {
		t.Fatalf("adapter opened %d connections, want a reconnect", opened)
	}
	timeout := time.After(5 * time.Second)
	for i := range opened {
		select {
		case <-ended:
		case <-timeout:
			t.Fatalf("adapter left %d of %d connections open", opened-i, opened)
		}
	}
}

func TestReloadWaitsForNewDocument(t *testing.T) {
	// The old document answers three probes before it goes away.
	var marked bool
	var probes int
	stub := &stubEvalClient{fn: func(code string) (string, error) {
		if strings.Contains(code, "location.reload") {
			marked = strings.Contains(code, "__s4waveReloadPending = true")
			return "reloading", nil
		}
		probes++
		if marked && probes <= 3 {
			return `"stale"`, nil
		}
		return `"complete"`, nil
	}}

	// An adapter without a reconnect still waits for the new document.
	adapter := New(t.Context(), stub, Options{Timeout: 10 * time.Second})
	if err := adapter.ReloadPage(); err != nil {
		t.Fatal(err)
	}
	if probes != 4 {
		t.Fatalf("reload returned after %d probes, want the 4th, from the new document", probes)
	}
}

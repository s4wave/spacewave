//go:build !js

package debugsock

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/fastjson"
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

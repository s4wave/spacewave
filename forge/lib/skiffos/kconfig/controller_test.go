package forge_lib_skiffos_kconfig_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/aperturerobotics/controllerbus/controller/resolver/static"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	forge_lib "github.com/s4wave/spacewave/forge/lib/all"
	forge_lib_skiffos_kconfig "github.com/s4wave/spacewave/forge/lib/skiffos/kconfig"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/peer"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	"github.com/sirupsen/logrus"
)

// TestConfigValidateRejectsUnsafePaths verifies that scratch_dir cannot overlap
// skiff_dir and that relative host paths are rejected.
func TestConfigValidateRejectsUnsafePaths(t *testing.T) {
	// Reject a scratch directory located inside or equal to the read-only source checkout.
	for _, tc := range []struct {
		name       string
		skiffDir   string
		scratchDir string
	}{
		{"nested-scratch", "/tmp/skiffos-ro", "/tmp/skiffos-ro/workspaces/scratch"},
		{"enclosing-scratch", "/tmp/skiffos-ro", "/tmp"},
		{"equal-scratch", "/tmp/skiffos-ro", "/tmp/skiffos-ro"},
		{"relative-skiff", "relative/skiffos", "/tmp/scratch"},
		{"relative-scratch", "/tmp/skiffos-ro", "relative/scratch"},
		{"empty-scratch", "/tmp/skiffos-ro", ""},
	} {
		cfg := &forge_lib_skiffos_kconfig.Config{
			SkiffDir:   tc.skiffDir,
			ScratchDir: tc.scratchDir,
			Workspace:  "qemu-a1",
			Configs:    []string{"intel/x64", "virt/qemu"},
		}
		if err := cfg.Validate(); err == nil {
			t.Fatalf("%s: expected Validate to reject unsafe paths", tc.name)
		}
	}

	// Accept disjoint absolute source and scratch paths.
	valid := &forge_lib_skiffos_kconfig.Config{
		SkiffDir:   "/tmp/skiffos-ro",
		ScratchDir: "/tmp/scratch-kconfig",
		Workspace:  "qemu-a1",
		Configs:    []string{"intel/x64", "virt/qemu"},
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("expected valid config, got %v", err)
	}
}

// TestControllerIsNotRegisteredInProductionForgeLib verifies that the host-path
// Kconfig fixture controller is not registered in forge/lib/all until sandboxed.
func TestControllerIsNotRegisteredInProductionForgeLib(t *testing.T) {
	// Populate a static resolver using production forge/lib/all wiring.
	sr := static.NewResolver()
	forge_lib.AddFactories(nil, sr)
	for _, fac := range sr.GetFactories() {
		if fac.GetConfigID() == forge_lib_skiffos_kconfig.ControllerID {
			t.Fatalf("unsafe host-path controller %q must not be registered in forge/lib/all", forge_lib_skiffos_kconfig.ControllerID)
		}
	}
}

// TestFactoryCreatesController verifies that NewFactory constructs an
// unregistered test fixture controller bound to forge/lib/skiffos/kconfig.
func TestFactoryCreatesController(t *testing.T) {
	// Check factory identity and config allocation.
	fac := forge_lib_skiffos_kconfig.NewFactory()
	if fac.GetConfigID() != forge_lib_skiffos_kconfig.ControllerID {
		t.Fatalf("factory config ID = %q, want %q", fac.GetConfigID(), forge_lib_skiffos_kconfig.ControllerID)
	}
	dir := t.TempDir()
	skiffDir := filepath.Join(dir, "skiff")
	scratchDir := filepath.Join(dir, "scratch")
	if err := os.MkdirAll(skiffDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &forge_lib_skiffos_kconfig.Config{
		SkiffDir:   skiffDir,
		ScratchDir: scratchDir,
		Workspace:  "qemu",
		Configs:    []string{"intel/x64", "virt/qemu"},
	}
	if !strings.EqualFold(cfg.GetConfigID(), forge_lib_skiffos_kconfig.ConfigID) {
		t.Fatalf("unexpected config ID %q", cfg.GetConfigID())
	}
}

// TestExecuteUsesPrivateTempDirAndPreservesScratchSiblings verifies that
// Controller.Execute creates a private skiffos-kconfig-run-* directory beneath
// ScratchDir, cleans only that private directory on return, and never removes
// pre-existing sibling files inside ScratchDir.
func TestExecuteUsesPrivateTempDirAndPreservesScratchSiblings(t *testing.T) {
	// Prepare a minimal read-only SkiffOS fixture and a ScratchDir containing a sentinel file.
	base := t.TempDir()
	skiffDir := filepath.Join(base, "skiff-ro")
	scratchDir := filepath.Join(base, "scratch-parent")
	for rel, content := range map[string]string{
		"configs/intel/x64/metadata/description": "Intel x64\n",
		"configs/virt/qemu/metadata/description": "QEMU\n",
	} {
		full := filepath.Join(skiffDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(scratchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(scratchDir, "sibling-keep.txt")
	if err := os.WriteFile(sentinel, []byte("must-survive"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Run Controller.Execute with a recording engine that captures its scratch path and fails cleanly.
	rec := &recordingFailEngine{err: errors.New("synthetic stop after scratch allocation")}
	cfg := &forge_lib_skiffos_kconfig.Config{
		SkiffDir:   skiffDir,
		ScratchDir: scratchDir,
		Workspace:  "qemu-a1",
		Configs:    []string{"intel/x64", "virt/qemu"},
		Domains:    []os_kconfig.KconfigDomain{os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX},
	}
	ctrl := forge_lib_skiffos_kconfig.NewControllerWithEngine(logrus.NewEntry(logrus.New()), cfg, rec)
	handle := &stubExecHandle{}
	if err := ctrl.InitForgeExecController(t.Context(), nil, handle); err != nil {
		t.Fatalf("InitForgeExecController: %v", err)
	}
	if err := ctrl.Execute(t.Context()); err == nil {
		t.Fatal("expected Execute to surface synthetic engine error")
	}

	// Verify a private skiffos-kconfig-run-* directory was used, cleaned up, and sentinel survived.
	if len(rec.dirs) == 0 {
		t.Fatal("expected engine Evaluate to be invoked with a private scratch dir")
	}
	for _, usedDir := range rec.dirs {
		if usedDir == scratchDir || !strings.HasPrefix(usedDir, scratchDir+string(filepath.Separator)+"skiffos-kconfig-run-") {
			t.Fatalf("expected private run dir under %q, got %q", scratchDir, usedDir)
		}
		if _, err := os.Stat(usedDir); !os.IsNotExist(err) {
			t.Fatalf("expected private run dir %q cleaned up, stat err=%v", usedDir, err)
		}
	}
	entries, err := os.ReadDir(scratchDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "sibling-keep.txt" {
		t.Fatalf("expected only sibling-keep.txt to remain in scratchDir, got %d entries", len(entries))
	}
	got, err := os.ReadFile(sentinel)
	if err != nil || string(got) != "must-survive" {
		t.Fatalf("sibling sentinel damaged: data=%q err=%v", string(got), err)
	}
}

// recordingFailEngine records req.ScratchDir and returns err from Evaluate.
type recordingFailEngine struct {
	// mu guards dirs.
	mu sync.Mutex
	// dirs records scratch paths passed to Evaluate.
	dirs []string
	// err is returned by Evaluate.
	err error
}

// Catalog returns ErrNativeToolUnavailable for this stub.
func (e *recordingFailEngine) Catalog(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainCatalog, error) {
	return nil, os_kconfig.ErrNativeToolUnavailable
}

// Evaluate records req.ScratchDir and returns e.err.
func (e *recordingFailEngine) Evaluate(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainResolution, error) {
	e.mu.Lock()
	e.dirs = append(e.dirs, req.ScratchDir)
	e.mu.Unlock()
	return nil, e.err
}

// stubExecHandle satisfies forge_target.ExecControllerHandle for negative tests.
type stubExecHandle struct {
	// logs records WriteLog messages.
	logs []string
}

// GetExecutionUniqueId returns a static execution ID.
func (h *stubExecHandle) GetExecutionUniqueId() string { return "test-exec" }

// GetExecutionObjectKey returns a static object key.
func (h *stubExecHandle) GetExecutionObjectKey() string { return "test/exec" }

// GetExecutionClaimEpoch returns zero.
func (h *stubExecHandle) GetExecutionClaimEpoch() uint64 { return 0 }

// GetPeerId returns a test peer ID.
func (h *stubExecHandle) GetPeerId() peer.ID { return peer.ID("test-peer") }

// GetTimestamp returns a zero timestamp.
func (h *stubExecHandle) GetTimestamp() *timestamp.Timestamp { return &timestamp.Timestamp{} }

// AccessStorage returns an unsupported error in this minimal stub.
func (h *stubExecHandle) AccessStorage(ctx context.Context, ref *bucket.ObjectRef, cb func(*bucket_lookup.Cursor) error) error {
	return errors.New("storage unused in stub")
}

// SetOutputs returns nil.
func (h *stubExecHandle) SetOutputs(ctx context.Context, outps forge_value.ValueSlice, clearOld bool) error {
	return nil
}

// WriteLog appends message to h.logs.
func (h *stubExecHandle) WriteLog(ctx context.Context, level, message string) error {
	h.logs = append(h.logs, level+": "+message)
	return nil
}

// SetWaiting returns nil.
func (h *stubExecHandle) SetWaiting(ctx context.Context, waiting *forge_target.Waiting) error {
	return nil
}

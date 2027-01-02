package os_build_service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_build "github.com/s4wave/spacewave/os/build"
)

// plantingRuntime runs plant on the show-info output directory as its workload.
type plantingRuntime struct {
	forge_sandbox.SandboxRuntime
	plant func(outDir string) error
}

// Start runs the workload to completion.
func (r plantingRuntime) Start(_ context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	// Run the workload in the writable output mount.
	for _, m := range req.Spec.GetMounts() {
		if m.GetTarget() == showInfoOutTarget {
			if err := r.plant(m.GetSource()); err != nil {
				return nil, err
			}
		}
	}

	// Exit successfully with show-info output.
	return &forge_sandbox.StartResult{Wait: func(context.Context) (int, string, error) { return 0, "{}", nil }}, nil
}

// Stop has nothing left to stop.
func (r plantingRuntime) Stop(context.Context, string) (*forge_runtime.CleanupReceipt, error) {
	return nil, nil
}

// TestEvaluateShowInfoReadsOnlySandboxFiles requires the evaluator to return the
// config the sandbox wrote and never a host file the sandbox linked to.
func TestEvaluateShowInfoReadsOnlySandboxFiles(t *testing.T) {
	// Prepare a tool root and a host file outside the sandbox.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	toolDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(toolDir, "sh"), []byte("#!"), 0o755); err != nil {
		t.Fatal(err)
	}
	digest, err := os_build.ComputeToolRootDigest(toolDir)
	if err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("host secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	evaluate := func(plant func(outDir string) error) (*ShowInfoResult, error) {
		return NewSandboxShowInfoEvaluator(plantingRuntime{plant: plant}, nil, nil).EvaluateShowInfoResult(ctx, ShowInfoRequest{
			RunID:   "run",
			ChildWS: tb.WorldState,
			Spec:    &os_build.BuildSpec{ToolRoot: &os_build.ToolRoot{HostPath: toolDir, Digest: digest}},
		})
	}

	// Read a config the sandbox wrote, and accept a sandbox that wrote none.
	res, err := evaluate(func(outDir string) error {
		return os.WriteFile(filepath.Join(outDir, "resolved.config"), []byte("BR2_x86_64=y\n"), 0o644)
	})
	if err != nil || string(res.ResolvedConfig) != "BR2_x86_64=y\n" {
		t.Fatalf("written config = %+v, %v", res, err)
	}
	res, err = evaluate(func(string) error { return nil })
	if err != nil || res.ResolvedConfig != nil {
		t.Fatalf("missing config = %+v, %v", res, err)
	}

	// Refuse a link to the host file.
	res, err = evaluate(func(outDir string) error {
		return os.Symlink(secret, filepath.Join(outDir, "resolved.config"))
	})
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("linked config = %+v, %v, want a refusal", res, err)
	}
}

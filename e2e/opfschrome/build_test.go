package chrometest

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/testbed/reporoot"
)

// buildAssets builds the worker program into the disposable asset directory.
func buildAssets(dir string) error {
	// Build and publish the worker program and browser assets.
	if err := buildWasm(filepath.Join(dir, "testprog.wasm")); err != nil {
		return err
	}
	wasmExec, err := wasmExecPath()
	if err != nil {
		return err
	}
	if err := copyFile(wasmExec, filepath.Join(dir, "wasm_exec.js")); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(indexHTML), 0o644); err != nil {
		return errors.Wrap(err, "write index")
	}
	if err := os.WriteFile(filepath.Join(dir, "worker.js"), []byte(workerJS), 0o644); err != nil {
		return errors.Wrap(err, "write worker")
	}
	return nil
}

// buildWasm compiles the worker with the standard Go WebAssembly toolchain.
func buildWasm(out string) error {
	// Resolve the module root within the worker compiler deadline.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	root, err := reporoot.Find()
	if err != nil {
		return err
	}

	// Compile the worker with the standard Go WebAssembly target.
	cmd := exec.CommandContext(ctx, "go", "build", "-o", out, "./e2e/opfschrome/testprog")
	cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
	cmd.Dir = root
	data, err := cmd.CombinedOutput()
	if err != nil {
		return errors.Errorf("go build js/wasm failed: %v\n%s", err, data)
	}
	return nil
}

// wasmExecPath returns Go's wasm_exec.js path.
func wasmExecPath() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "env", "GOROOT")
	data, err := cmd.Output()
	if err != nil {
		return "", errors.Wrap(err, "go env GOROOT")
	}
	goroot := strings.TrimSpace(string(data))
	if goroot == "" {
		return "", errors.New("go env GOROOT returned empty path")
	}
	return filepath.Join(goroot, "lib", "wasm", "wasm_exec.js"), nil
}

// copyFile copies one generated asset into the test server directory.
func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return errors.Wrap(err, "read "+src)
	}
	return os.WriteFile(dst, data, 0o644)
}

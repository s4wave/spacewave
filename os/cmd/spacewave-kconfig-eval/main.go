//go:build !js && !tinygo

// Command spacewave-kconfig-eval executes pinned Buildroot and Linux Kconfig
// evaluation strictly inside a Forge Sandbox container. It reads a generated
// protobuf EvaluateRequest from --req, verifies all paths remain within
// declared sandbox mounts, runs os/kconfig/native against the read-only
// container mounts and private scratch directory, and writes the protobuf
// DomainCatalog or DomainResolution to --out.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	os_kconfig_native "github.com/s4wave/spacewave/os/kconfig/native"
	os_kconfig_sandbox "github.com/s4wave/spacewave/os/kconfig/sandbox"
)

// maxRequestBytes caps request.pb reads to bound helper memory usage.
const maxRequestBytes = 64 << 20

// main parses sandbox invocation flags and exits non-zero on evaluation error.
func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "spacewave-kconfig-eval: %v\n", err)
		os.Exit(1)
	}
}

// run decodes the sandboxed protobuf request, evaluates Kconfig, and writes response.pb.
func run(args []string) error {
	// Parse the explicit sandbox invocation flags.
	fs := flag.NewFlagSet("spacewave-kconfig-eval", flag.ContinueOnError)
	op := fs.String("op", "", "kconfig operation (catalog or evaluate)")
	reqPath := fs.String("req", "", "path to protobuf EvaluateRequest")
	outPath := fs.String("out", "", "path to write protobuf response")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *reqPath == "" || *outPath == "" {
		return fmt.Errorf("--op, --req, and --out are required")
	}

	// Read request.pb as a bounded non-symlink regular file and decode protobuf EvaluateRequest.
	rawReq, err := readBoundedRequest(*reqPath)
	if err != nil {
		return fmt.Errorf("read request: %w", err)
	}
	evalReq, err := os_kconfig_sandbox.UnmarshalEvaluateRequest(rawReq)
	if err != nil {
		return fmt.Errorf("decode request: %w", err)
	}

	// Detached SkiffOS inputs keep the tool tree separate from layer paths.
	evalReq.ToolBuildrootDir = "/opt/buildroot"

	// Execute the requested Kconfig pass inside this sandbox container.
	engine := os_kconfig_native.NewNativeEngine()
	var outBytes []byte
	switch *op {
	case os_kconfig_sandbox.OpCatalog:
		cat, cerr := engine.Catalog(context.Background(), evalReq)
		if cerr != nil {
			return cerr
		}
		outBytes, err = cat.MarshalVT()
		if err != nil {
			return fmt.Errorf("marshal catalog: %w", err)
		}
	case os_kconfig_sandbox.OpEvaluate:
		res, eerr := engine.Evaluate(context.Background(), evalReq)
		if eerr != nil {
			return eerr
		}
		outBytes, err = res.MarshalVT()
		if err != nil {
			return fmt.Errorf("marshal resolution: %w", err)
		}
	default:
		return fmt.Errorf("unsupported op %q", *op)
	}

	// Open a root handle on the output directory to prevent path traversal.
	cleanOut := filepath.Clean(*outPath)
	outDir := filepath.Dir(cleanOut)
	outBase := filepath.Base(cleanOut)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}
	root, err := os.OpenRoot(outDir)
	if err != nil {
		return fmt.Errorf("open output dir: %w", err)
	}
	defer root.Close()

	// Write the protobuf payload to a sibling temp file and rename atomically.
	tmpName := outBase + ".tmp"
	if err := root.WriteFile(tmpName, outBytes, 0o600); err != nil {
		return fmt.Errorf("write output: %w", err)
	}
	return root.Rename(tmpName, outBase)
}

// readBoundedRequest reads reqPath only as a regular non-symlink file capped at maxRequestBytes.
func readBoundedRequest(reqPath string) ([]byte, error) {
	// Lstat prevents following a symlink planted inside the sandbox io directory.
	info, err := os.Lstat(reqPath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("request %q is not a regular file", reqPath)
	}
	if info.Size() > maxRequestBytes {
		return nil, fmt.Errorf("request size %d exceeds limit %d", info.Size(), maxRequestBytes)
	}
	return os.ReadFile(reqPath)
}

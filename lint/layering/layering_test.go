package layering

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/testbed/reporoot"
)

// TestRepositorySDKAndDBLayering enforces that no db package reaches bldr and
// no sdk package reaches the bldr build tool directly or transitively.
func TestRepositorySDKAndDBLayering(t *testing.T) {
	// Walk the real repository import graph.
	violations, err := CheckModule(reporoot.Must(t))
	if err != nil {
		t.Fatalf("check module layering: %v", err)
	}

	// Report every violating import chain so authors can fix all paths at once.
	if len(violations) > 0 {
		lines := make([]string, 0, len(violations))
		for _, v := range violations {
			lines = append(lines, v.String())
		}
		t.Fatalf("found %d layering violations:\n%s", len(violations), strings.Join(lines, "\n"))
	}
}

// TestRejectsSyntheticSDKAndDBViolations proves the layering lint fails on
// synthetic direct and transitive violations while allowing permitted edges.
func TestRejectsSyntheticSDKAndDBViolations(t *testing.T) {
	// Build a minimal synthetic repository with both valid and invalid edges.
	root := t.TempDir()
	writeFile(t, root, "bldr/resource/client/client.go", "package client\n")
	writeFile(t, root, "bldr/project/starlark/starlark.go", "package starlark\n")
	writeFile(t, root, "bldr/plugin/compiler/js/compiler.go", "package js\n")
	writeFile(t, root, "bldr/util/runtimeenv/env.go", "package runtimeenv\n")
	writeFile(t, root, "core/helper/helper.go", `package helper
import _ "github.com/s4wave/spacewave/bldr/plugin/compiler/js"
`)
	writeFile(t, root, "sdk/okclient/ok.go", `package okclient
import _ "github.com/s4wave/spacewave/bldr/resource/client"
`)
	writeFile(t, root, "sdk/directbad/bad.go", `package directbad
import _ "github.com/s4wave/spacewave/bldr/project/starlark"
`)
	writeFile(t, root, "sdk/transitivebad/bad.go", `package transitivebad
import _ "github.com/s4wave/spacewave/core/helper"
`)
	writeFile(t, root, "db/inner/inner.go", `package inner
import _ "github.com/s4wave/spacewave/bldr/util/runtimeenv"
`)
	writeFile(t, root, "db/outer/outer.go", `package outer
import _ "github.com/s4wave/spacewave/db/inner"
`)
	writeFile(t, root, "media/ok/ok.go", "package ok\n")
	writeFile(t, root, "media/badcore/bad.go", `package badcore
import _ "github.com/s4wave/spacewave/core/helper"
`)
	writeFile(t, root, "media/badbldr/bad.go", `package badbldr
import _ "github.com/s4wave/spacewave/bldr/resource/client"
`)
	writeFile(t, root, "media/badtest/ok.go", "package badtest\n")
	writeFile(t, root, "media/badtest/bad_test.go", `package badtest_test
import _ "github.com/s4wave/spacewave/core/helper"
`)

	// Run CheckModule over the synthetic repository.
	violations, err := CheckModule(root)
	if err != nil {
		t.Fatalf("check synthetic module: %v", err)
	}

	// Verify exactly the seven expected violations are reported and sdk/okclient and media/ok pass.
	got := make(map[string]string, len(violations))
	for _, v := range violations {
		got[v.Source] = v.String()
	}
	want := map[string]string{
		"sdk/directbad":     "sdk-no-build-tool: sdk/directbad reaches bldr/project/starlark via sdk/directbad -> bldr/project/starlark",
		"sdk/transitivebad": "sdk-no-build-tool: sdk/transitivebad reaches bldr/plugin/compiler/js via sdk/transitivebad -> core/helper -> bldr/plugin/compiler/js",
		"db/inner":          "db-no-bldr: db/inner reaches bldr/util/runtimeenv via db/inner -> bldr/util/runtimeenv",
		"db/outer":          "db-no-bldr: db/outer reaches bldr/util/runtimeenv via db/outer -> db/inner -> bldr/util/runtimeenv",
		"media/badcore":     "media-no-core-or-bldr: media/badcore reaches core/helper via media/badcore -> core/helper",
		"media/badbldr":     "media-no-core-or-bldr: media/badbldr reaches bldr/resource/client via media/badbldr -> bldr/resource/client",
		"media/badtest":     "media-no-core-or-bldr: media/badtest reaches core/helper via media/badtest -> core/helper",
	}
	if len(got) != len(want) {
		t.Fatalf("violation count = %d (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for src, wantMsg := range want {
		if got[src] != wantMsg {
			t.Errorf("violation for %s = %q, want %q", src, got[src], wantMsg)
		}
	}
}

// writeFile creates a synthetic Go source file inside root for layering tests.
func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

package layering

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/testbed/reporoot"
)

// TestRepositorySDKAndDBLayering enforces that no db package reaches bldr, no
// sdk package reaches the bldr build tool, and no media or resource package
// (including tests) reaches core or bldr directly or transitively.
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
	writeFile(t, root, "bldr/plugin/pluginid/id.go", "package pluginid\n")
	writeFile(t, root, "bldr/project/starlark/starlark.go", "package starlark\n")
	writeFile(t, root, "bldr/plugin/compiler/js/compiler.go", "package js\n")
	writeFile(t, root, "bldr/util/runtimeenv/env.go", "package runtimeenv\n")
	writeFile(t, root, "core/helper/helper.go", `package helper
import _ "github.com/s4wave/spacewave/bldr/plugin/compiler/js"
`)
	writeFile(t, root, "sdk/okclient/ok.go", `package okclient
import _ "github.com/s4wave/spacewave/bldr/plugin/pluginid"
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
	writeFile(t, root, "root.go", `package spacewave
import _ "github.com/s4wave/spacewave/bldr/util/runtimeenv"
`)
	writeFile(t, root, "db/viaroot/viaroot.go", `package viaroot
import _ "github.com/s4wave/spacewave"
`)
	writeFile(t, root, "media/ok/ok.go", "package ok\n")
	writeFile(t, root, "media/badcore/bad.go", `package badcore
import _ "github.com/s4wave/spacewave/core/helper"
`)
	writeFile(t, root, "media/badbldr/bad.go", `package badbldr
import _ "github.com/s4wave/spacewave/bldr/plugin/pluginid"
`)
	writeFile(t, root, "media/badtest/ok.go", "package badtest\n")
	writeFile(t, root, "media/badtest/bad_test.go", `package badtest_test
import _ "github.com/s4wave/spacewave/core/helper"
`)
	writeFile(t, root, "resource/ok/ok.go", "package ok\n")
	writeFile(t, root, "resource/badcore/bad.go", `package badcore
import _ "github.com/s4wave/spacewave/core/helper"
`)
	writeFile(t, root, "resource/badbldr/bad.go", `package badbldr
import _ "github.com/s4wave/spacewave/bldr/plugin/pluginid"
`)
	writeFile(t, root, "resource/badtest/ok.go", "package badtest\n")
	writeFile(t, root, "resource/badtest/bad_test.go", `package badtest_test
import _ "github.com/s4wave/spacewave/core/helper"
`)
	writeFile(t, root, "resource/badbldrtest/ok.go", "package badbldrtest\n")
	writeFile(t, root, "resource/badbldrtest/bad_test.go", `package badbldrtest_test
import _ "github.com/s4wave/spacewave/bldr/plugin/pluginid"
`)

	// Run CheckModule over the synthetic repository.
	violations, err := CheckModule(root)
	if err != nil {
		t.Fatalf("check synthetic module: %v", err)
	}

	// Verify exactly the twelve expected violations are reported and valid packages pass.
	got := make(map[string]string, len(violations))
	for _, v := range violations {
		got[v.Source] = v.String()
	}
	want := map[string]string{
		"sdk/directbad":        "sdk-no-build-tool: sdk/directbad reaches bldr/project/starlark via sdk/directbad -> bldr/project/starlark",
		"sdk/transitivebad":    "sdk-no-build-tool: sdk/transitivebad reaches bldr/plugin/compiler/js via sdk/transitivebad -> core/helper -> bldr/plugin/compiler/js",
		"db/inner":             "db-no-bldr: db/inner reaches bldr/util/runtimeenv via db/inner -> bldr/util/runtimeenv",
		"db/outer":             "db-no-bldr: db/outer reaches bldr/util/runtimeenv via db/outer -> db/inner -> bldr/util/runtimeenv",
		"db/viaroot":           "db-no-bldr: db/viaroot reaches bldr/util/runtimeenv via db/viaroot -> . -> bldr/util/runtimeenv",
		"media/badcore":        "media-no-core-or-bldr: media/badcore reaches core/helper via media/badcore -> core/helper",
		"media/badbldr":        "media-no-core-or-bldr: media/badbldr reaches bldr/plugin/pluginid via media/badbldr -> bldr/plugin/pluginid",
		"media/badtest":        "media-no-core-or-bldr: media/badtest reaches core/helper via media/badtest -> core/helper",
		"resource/badcore":     "resource-no-bldr-or-core: resource/badcore reaches core/helper via resource/badcore -> core/helper",
		"resource/badbldr":     "resource-no-bldr-or-core: resource/badbldr reaches bldr/plugin/pluginid via resource/badbldr -> bldr/plugin/pluginid",
		"resource/badtest":     "resource-no-bldr-or-core: resource/badtest reaches core/helper via resource/badtest -> core/helper",
		"resource/badbldrtest": "resource-no-bldr-or-core: resource/badbldrtest reaches bldr/plugin/pluginid via resource/badbldrtest -> bldr/plugin/pluginid",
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

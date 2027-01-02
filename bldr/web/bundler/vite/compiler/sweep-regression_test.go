//go:build !js

package bldr_web_bundler_vite_compiler

import (
	"slices"
	"testing"
)

func TestBuildViteBundleMetaSkipsNilAndDoesNotMutateInputs(t *testing.T) {
	t.Parallel()

	// Merging duplicate bundles must skip nil elements and keep caller inputs untouched.
	first := &ViteBundleMeta{
		Id:           "app",
		ExternalPkgs: []string{"react"},
	}
	second := &ViteBundleMeta{
		Id:           "app",
		ExternalPkgs: []string{"react-dom"},
	}
	merged, err := BuildViteBundleMeta([]*ViteBundleMeta{nil, first, second})
	if err != nil {
		t.Fatalf("BuildViteBundleMeta: %v", err)
	}
	if len(merged) != 1 || !slices.Equal(merged[0].GetExternalPkgs(), []string{"react", "react-dom"}) {
		t.Fatalf("unexpected merged bundles: %+v", merged)
	}
	if !slices.Equal(first.GetExternalPkgs(), []string{"react"}) {
		t.Fatalf("BuildViteBundleMeta mutated first input: got %v, want [react]", first.GetExternalPkgs())
	}
}

package os_build_service

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	os_build "github.com/s4wave/spacewave/os/build"
)

// ShowInfoRequest supplies the materialized disposable child Space inputs for
// Buildroot make show-info evaluation inside a Forge Sandbox.
type ShowInfoRequest struct {
	// RunID identifies the build run being planned.
	RunID string
	// ParentSpaceID identifies the parent Space checked against DevicePolicy consent.
	ParentSpaceID string
	// ChildWS reads the materialized pinned UnixFS input trees in the disposable child Space.
	ChildWS world.WorldState
	// Spec holds the validated BuildSpec and layer/board metadata.
	Spec *os_build.BuildSpec
	// MaterializedInputs maps input name to its child Space UnixFS root BlockRef.
	MaterializedInputs map[string]*block.BlockRef
	// ToolRootVerifier optionally reuses verified ToolRoot metadata fingerprints
	// across repeated evaluations without sacrificing tamper detection.
	ToolRootVerifier *os_build.ToolRootVerifier
}

// ShowInfoEvaluator runs Buildroot make show-info against verified pinned
// inputs and returns raw show-info JSON bytes for os/build/showinfo.ParseShowInfo.
type ShowInfoEvaluator interface {
	// EvaluateShowInfo produces raw Buildroot make show-info JSON without host fallback.
	EvaluateShowInfo(ctx context.Context, req ShowInfoRequest) ([]byte, error)
}

// ResolvedShowInfoEvaluator optionally extends ShowInfoEvaluator to return both
// raw show-info JSON and the olddefconfig-normalized Buildroot .config bytes.
type ResolvedShowInfoEvaluator interface {
	ShowInfoEvaluator
	// EvaluateShowInfoResult runs make olddefconfig and make show-info and
	// returns both raw JSON and the normalized Buildroot .config bytes.
	EvaluateShowInfoResult(ctx context.Context, req ShowInfoRequest) (*ShowInfoResult, error)
}

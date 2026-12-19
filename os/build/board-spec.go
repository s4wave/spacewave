package os_build

import (
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// BoardSpecParams holds the pinned UnixFS references, digests, and resource
// settings needed to construct a whole-board SkiffOS BuildSpec for PlanWholeBuild.
type BoardSpecParams struct {
	// WorkspaceKey is the os/workspace object key being built.
	WorkspaceKey string
	// WorkspaceRevision is the monotonic committed workspace revision.
	WorkspaceRevision uint64
	// SpaceID is the isolated Space ID for sandbox policy consent checks.
	SpaceID string
	// ToolRoot is the digest-verified non-root sandbox filesystem.
	ToolRoot *ToolRoot
	// Prep holds the staged board input digests from PrepareBoardInputs.
	Prep *BoardPrepResult
	// CfgRef is the parent Space UnixFS root BlockRef for /tmp/in/cfg.
	CfgRef *block.BlockRef
	// SkiffOSRef is the parent Space UnixFS root BlockRef for /tmp/in/skiffos.
	SkiffOSRef *block.BlockRef
	// DownloadsRef is the parent Space UnixFS root BlockRef for /tmp/in/dl.
	DownloadsRef *block.BlockRef
	// BuildJobs sets BR2_JLEVEL parallelism (defaults to 4).
	BuildJobs int
	// MakeTarget overrides the Buildroot make target (defaults to "all").
	MakeTarget string
	// BuildEnvDigest pins the ToolRoot/host environment version string.
	BuildEnvDigest string
	// ExtraEnv optionally supplies additional deterministic KEY=VALUE entries
	// (such as multi-layer BR2_EXTERNAL or SW_TARGET_OPT).
	ExtraEnv map[string]string
	// Reproducible records whether the saved configuration enables BR2_REPRODUCIBLE.
	Reproducible bool
}

// BuildWholeBoardSpec constructs a validated whole-image BuildSpec that reuses
// PlanWholeBuild's unmodified production solve, compile, and assemble scripts
// inside Forge Bubblewrap with UnixFS inputs and outputs.
func (p *BoardSpecParams) BuildWholeBoardSpec() (*BuildSpec, error) {
	// Validate required parameters and pinned UnixFS input roots.
	if p == nil || p.Prep == nil {
		return nil, errors.Wrap(ErrInvalidSpec, "board spec params and prep result are required")
	}
	if err := p.ToolRoot.ValidatePath(); err != nil {
		return nil, err
	}
	if p.CfgRef == nil || p.CfgRef.GetEmpty() || p.SkiffOSRef == nil || p.SkiffOSRef.GetEmpty() || p.DownloadsRef == nil || p.DownloadsRef.GetEmpty() {
		return nil, errors.Wrap(ErrInvalidSpec, "cfg, skiffos, and downloads UnixFS root refs are required")
	}

	// Resolve defaults for target, jobs, and workspace identity.
	jobs := p.BuildJobs
	if jobs <= 0 {
		jobs = defaultBuildJobs
	}
	target := strings.TrimSpace(p.MakeTarget)
	if target == "" {
		target = "all"
	}
	wsKey := strings.TrimSpace(p.WorkspaceKey)
	if wsKey == "" {
		wsKey = "os/workspace/qemu-x64-full"
	}

	// Resolve workspace revision and environment digest defaults.
	wsRev := p.WorkspaceRevision
	if wsRev == 0 {
		wsRev = 1
	}
	envDigest := strings.TrimSpace(p.BuildEnvDigest)
	if envDigest == "" {
		envDigest = "thumper-board-toolroot-bwrap-v1"
	}

	// Enforce real Linux bzImage and rootfs cpio headers for full "all" builds.
	reqOutputs := []string{"bzImage", "rootfs.cpio", "SHA256SUMS", "manifest.json"}
	reqImages := []ImageRequirement{
		{Path: "bzImage", Format: ImageFormatLinuxBzImage, MinBytes: 1 << 20},
		{Path: "rootfs.cpio", Format: ImageFormatArchive, MinBytes: 1 << 20},
	}
	if target != "all" {
		reqOutputs = []string{"SHA256SUMS", "manifest.json"}
		reqImages = []ImageRequirement{
			{Path: "manifest.json", Format: ImageFormatAny, MinBytes: 16},
		}
	}

	// Merge optional caller environment overrides (preserving BR2_EXTERNAL when set).
	env := map[string]string{
		"BR2_EXTERNAL": sandboxSkiffOSRoot + "/configs-base/pre/buildroot_ext",
	}
	for k, v := range p.ExtraEnv {
		env[k] = v
	}

	// Build and validate the BuildSpec reusing PlanWholeBuild's unmodified default scripts.
	spec := &BuildSpec{
		WorkspaceKey:          wsKey,
		WorkspaceRevision:     wsRev,
		Board:                 "intel/x64",
		Layers:                []string{"intel/x64", "util/rootlogin", "virt/qemu"},
		Mode:                  BuildModeWhole,
		SpaceID:               p.SpaceID,
		ToolRoot:              p.ToolRoot,
		SkiffOSRevision:       "88fedcca73774216f34d75bb2b67a535f769c384",
		BuildrootRevision:     "d5e940f5f5dbe297d623ea54544ea8956068ea11",
		LinuxRevision:         "7.3.9",
		BuildrootConfigDigest: p.Prep.BuildrootConfigDigest,
		ContainerImageDigest:  p.ToolRoot.Digest,
		BuildEnvDigest:        envDigest,
		ResolverVersion:       "v1",
		Reproducible:          p.Reproducible,
		MakeTarget:            target,
		BuildJobs:             jobs,
		IsolationFloor:        forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		MilliCPU:              uint64(jobs) * defaultWholeMilliCPU,
		MemoryBytes:           16 << 30,
		RequiredOutputs:       reqOutputs,
		RequiredImages:        reqImages,
		Env:                   env,
		Inputs: []PinnedInput{
			{Name: "cfg", SourceKey: "os/skiffos/cfg", RootRef: p.CfgRef, Digest: p.Prep.BuildrootConfigDigest},
			{Name: "skiffos", SourceKey: "os/skiffos/src", RootRef: p.SkiffOSRef, Digest: p.Prep.SkiffOSDigest},
			{Name: "dl", SourceKey: "os/skiffos/dl", RootRef: p.DownloadsRef, Digest: p.Prep.DownloadsDigest},
		},
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	return spec, nil
}

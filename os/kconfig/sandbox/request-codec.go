// Package os_kconfig_sandbox adapts os/kconfig.Engine to execute native
// Buildroot and Linux Kconfig evaluation exclusively inside Forge Sandbox
// isolation (Bubblewrap, NETWORK_MODE_NONE, read-only pinned source mounts,
// optional trusted worker cross-toolchain projection, and DevicePolicy consent).
// It never falls back to unsandboxed host make.
package os_kconfig_sandbox

import (
	"bytes"
	"path"
	"slices"
	"strings"

	"github.com/pkg/errors"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
)

const (
	// OpCatalog selects DomainCatalog evaluation inside the sandbox helper.
	OpCatalog = "catalog"
	// OpEvaluate selects DomainResolution evaluation inside the sandbox helper.
	OpEvaluate = "evaluate"
	// maxWireElements bounds repeated field counts decoded on untrusted wire input.
	maxWireElements = 1 << 20
)

// MarshalEvaluateRequest encodes a container-scoped os_kconfig.EvaluateRequest
// into the generated EvaluateRequest protobuf binary wire format.
func MarshalEvaluateRequest(req *os_kconfig.EvaluateRequest) ([]byte, error) {
	// Reject nil requests and enforce strict container-scoped paths before marshaling.
	if req == nil {
		return nil, errors.New("kconfig sandbox: evaluate request is required")
	}
	if err := ValidateContainerPaths(req); err != nil {
		return nil, err
	}

	// Convert the domain EvaluateRequest into the generated protobuf envelope.
	msg := &EvaluateRequest{
		Domain:                   req.Domain,
		SourceRoot:               req.SourceRoot,
		ScratchDir:               req.ScratchDir,
		WorkspaceName:            req.WorkspaceName,
		Arch:                     req.Arch,
		LinuxSourceDir:           req.LinuxSourceDir,
		LinuxTarballDir:          req.LinuxTarballDir,
		BuildrootHostDir:         req.BuildrootHostDir,
		Layers:                   protoFromFragmentLayers(req.Layers),
		BuildrootLayers:          protoFromFragmentLayers(req.BuildrootLayers),
		BuildrootConfig:          bytes.Clone(req.BuildrootConfig),
		BuildrootExternalDirs:    slices.Clone(req.BuildrootExternalDirs),
		BuildrootPatchesDirs:     slices.Clone(req.BuildrootPatchesDirs),
		KernelPatchesDirs:        slices.Clone(req.KernelPatchesDirs),
		UbootPatchesDirs:         slices.Clone(req.UbootPatchesDirs),
		RootOverlayDirs:          slices.Clone(req.RootOverlayDirs),
		TargetOptimization:       req.TargetOptimization,
		SkiffVersion:             req.SkiffVersion,
		SkiffVersionCommit:       req.SkiffVersionCommit,
		DraftRevision:            req.DraftRevision,
		Edits:                    cloneKconfigEdits(req.Edits),
		ExistingOverrideFragment: req.ExistingOverrideFragment,
		FragmentTargetPath:       req.FragmentTargetPath,
		SourcePin:                cloneOptionalSourcePin(req.SourcePin),
	}
	raw, err := msg.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal sandbox evaluate request")
	}
	return raw, nil
}

// UnmarshalEvaluateRequest decodes a generated EvaluateRequest protobuf payload
// into a container-scoped os_kconfig.EvaluateRequest and verifies all paths stay
// strictly within declared /tmp/kconfig mounts.
func UnmarshalEvaluateRequest(data []byte) (*os_kconfig.EvaluateRequest, error) {
	// Reject empty payloads and unmarshal via the generated VT protobuf decoder.
	if len(data) == 0 {
		return nil, errors.New("kconfig sandbox: empty protobuf evaluate request")
	}
	msg := new(EvaluateRequest)
	if err := msg.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "unmarshal sandbox evaluate request")
	}
	if err := validateProtoBounds(msg); err != nil {
		return nil, err
	}

	// Convert the decoded protobuf message into the domain EvaluateRequest.
	req := &os_kconfig.EvaluateRequest{
		Domain:                   msg.GetDomain(),
		SourceRoot:               msg.GetSourceRoot(),
		ScratchDir:               msg.GetScratchDir(),
		WorkspaceName:            msg.GetWorkspaceName(),
		Arch:                     msg.GetArch(),
		LinuxSourceDir:           msg.GetLinuxSourceDir(),
		LinuxTarballDir:          msg.GetLinuxTarballDir(),
		BuildrootHostDir:         msg.GetBuildrootHostDir(),
		Layers:                   fragmentLayersFromProto(msg.GetLayers()),
		BuildrootLayers:          fragmentLayersFromProto(msg.GetBuildrootLayers()),
		BuildrootConfig:          bytes.Clone(msg.GetBuildrootConfig()),
		BuildrootExternalDirs:    slices.Clone(msg.GetBuildrootExternalDirs()),
		BuildrootPatchesDirs:     slices.Clone(msg.GetBuildrootPatchesDirs()),
		KernelPatchesDirs:        slices.Clone(msg.GetKernelPatchesDirs()),
		UbootPatchesDirs:         slices.Clone(msg.GetUbootPatchesDirs()),
		RootOverlayDirs:          slices.Clone(msg.GetRootOverlayDirs()),
		TargetOptimization:       msg.GetTargetOptimization(),
		SkiffVersion:             msg.GetSkiffVersion(),
		SkiffVersionCommit:       msg.GetSkiffVersionCommit(),
		DraftRevision:            msg.GetDraftRevision(),
		Edits:                    cloneKconfigEdits(msg.GetEdits()),
		ExistingOverrideFragment: msg.GetExistingOverrideFragment(),
		FragmentTargetPath:       msg.GetFragmentTargetPath(),
		SourcePin:                cloneOptionalSourcePin(msg.GetSourcePin()),
	}
	if err := ValidateContainerPaths(req); err != nil {
		return nil, err
	}
	return req, nil
}

// ValidateContainerPaths verifies that every path field in req targets only the
// declared Forge sandbox mounts under /tmp/kconfig and contains no host paths
// or traversal segments.
func ValidateContainerPaths(req *os_kconfig.EvaluateRequest) error {
	// Require canonical fixed container targets for primary source and scratch.
	if req == nil {
		return errors.New("kconfig sandbox: evaluate request is required")
	}
	if err := requireExactMountPath("source_root", req.SourceRoot, sandboxSourceTarget, true); err != nil {
		return err
	}
	if err := requireExactMountPath("scratch_dir", req.ScratchDir, sandboxScratchTarget, true); err != nil {
		return err
	}
	if err := requireExactMountPath("linux_source_dir", req.LinuxSourceDir, sandboxLinuxSourceTarget, false); err != nil {
		return err
	}
	if err := requireExactMountPath("linux_tarball_dir", req.LinuxTarballDir, sandboxLinuxTarballTarget, false); err != nil {
		return err
	}
	if err := requireExactMountPath("buildroot_host_dir", req.BuildrootHostDir, sandboxBuildrootHostTarget, false); err != nil {
		return err
	}

	// Verify all read-only directory lists stay inside declared source or extra mounts.
	for _, list := range []struct {
		field string
		dirs  []string
	}{
		{"buildroot_external_dirs", req.BuildrootExternalDirs},
		{"buildroot_patches_dirs", req.BuildrootPatchesDirs},
		{"kernel_patches_dirs", req.KernelPatchesDirs},
		{"uboot_patches_dirs", req.UbootPatchesDirs},
		{"root_overlay_dirs", req.RootOverlayDirs},
	} {
		for _, dir := range list.dirs {
			if err := requireMountedSubpath(list.field, dir); err != nil {
				return err
			}
		}
	}

	// Verify every domain and Buildroot fragment layer directory stays inside declared mounts.
	for _, layer := range req.Layers {
		if layer != nil && strings.TrimSpace(layer.Dir) != "" {
			if err := requireMountedSubpath("layers.dir", layer.Dir); err != nil {
				return err
			}
		}
	}
	for _, layer := range req.BuildrootLayers {
		if layer != nil && strings.TrimSpace(layer.Dir) != "" {
			if err := requireMountedSubpath("buildroot_layers.dir", layer.Dir); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateProtoBounds rejects oversized repeated counts on untrusted protobuf input.
func validateProtoBounds(msg *EvaluateRequest) error {
	// Check top-level repeated field lengths against maxWireElements.
	for _, check := range []struct {
		name  string
		count int
	}{
		{"layers", len(msg.GetLayers())},
		{"buildroot_layers", len(msg.GetBuildrootLayers())},
		{"buildroot_external_dirs", len(msg.GetBuildrootExternalDirs())},
		{"buildroot_patches_dirs", len(msg.GetBuildrootPatchesDirs())},
		{"kernel_patches_dirs", len(msg.GetKernelPatchesDirs())},
		{"uboot_patches_dirs", len(msg.GetUbootPatchesDirs())},
		{"root_overlay_dirs", len(msg.GetRootOverlayDirs())},
		{"edits", len(msg.GetEdits())},
	} {
		if check.count > maxWireElements {
			return errors.Errorf("kconfig sandbox: %s count %d exceeds limit", check.name, check.count)
		}
	}

	// Check per-layer fragment file counts against maxWireElements.
	for _, layer := range msg.GetLayers() {
		if len(layer.GetFiles()) > maxWireElements {
			return errors.Errorf("kconfig sandbox: layer %q file count %d exceeds limit", layer.GetName(), len(layer.GetFiles()))
		}
	}
	for _, layer := range msg.GetBuildrootLayers() {
		if len(layer.GetFiles()) > maxWireElements {
			return errors.Errorf("kconfig sandbox: buildroot layer %q file count %d exceeds limit", layer.GetName(), len(layer.GetFiles()))
		}
	}
	return nil
}

// requireExactMountPath validates that raw equals the exact declared container
// mount target (or is empty when required is false).
func requireExactMountPath(field, raw, target string, required bool) error {
	// Allow empty optional fields and reject anything other than the exact mount target.
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		if required {
			return errors.Wrapf(ErrUntrustedHostPath, "%s is required", field)
		}
		return nil
	}
	if trimmed != raw || trimmed != target || path.Clean(trimmed) != target {
		return errors.Wrapf(ErrUntrustedHostPath, "%s=%q must equal declared sandbox mount %q", field, raw, target)
	}
	return nil
}

// requireMountedSubpath verifies raw is a clean absolute slash path equal to or
// strictly nested inside /tmp/kconfig/src or /tmp/kconfig/extra.
func requireMountedSubpath(field, raw string) error {
	// Reject empty, padded, relative, or uncleaned paths containing traversal segments.
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if trimmed != raw || !strings.HasPrefix(trimmed, "/") || path.Clean(trimmed) != trimmed {
		return errors.Wrapf(ErrUntrustedHostPath, "%s=%q is not a clean container path", field, raw)
	}
	if trimmed == sandboxSourceTarget || strings.HasPrefix(trimmed, sandboxSourceTarget+"/") {
		return nil
	}
	if strings.HasPrefix(trimmed, sandboxExtraPrefix+"/") {
		return nil
	}
	return errors.Wrapf(ErrUntrustedHostPath, "%s=%q escapes declared sandbox mounts", field, raw)
}

// protoFromFragmentLayers converts domain FragmentLayer records into generated protobuf layers.
func protoFromFragmentLayers(layers []*os_kconfig.FragmentLayer) []*SandboxFragmentLayer {
	if len(layers) == 0 {
		return nil
	}
	out := make([]*SandboxFragmentLayer, 0, len(layers))
	for _, layer := range layers {
		if layer == nil {
			continue
		}
		files := make([]*SandboxFragmentFile, 0, len(layer.Files))
		for _, f := range layer.Files {
			files = append(files, &SandboxFragmentFile{
				RelPath: f.RelPath,
				Content: f.Content,
			})
		}
		out = append(out, &SandboxFragmentLayer{
			Name:   layer.Name,
			Origin: layer.Origin,
			Dir:    layer.Dir,
			Files:  files,
		})
	}
	return out
}

// fragmentLayersFromProto converts generated protobuf layers into domain FragmentLayer records.
func fragmentLayersFromProto(layers []*SandboxFragmentLayer) []*os_kconfig.FragmentLayer {
	if len(layers) == 0 {
		return nil
	}
	out := make([]*os_kconfig.FragmentLayer, 0, len(layers))
	for _, layer := range layers {
		if layer == nil {
			continue
		}
		files := make([]os_kconfig.FragmentFile, 0, len(layer.GetFiles()))
		for _, f := range layer.GetFiles() {
			if f == nil {
				continue
			}
			files = append(files, os_kconfig.FragmentFile{
				RelPath: f.GetRelPath(),
				Content: f.GetContent(),
			})
		}
		out = append(out, &os_kconfig.FragmentLayer{
			Name:   layer.GetName(),
			Origin: layer.GetOrigin(),
			Dir:    layer.GetDir(),
			Files:  files,
		})
	}
	return out
}

// cloneKconfigEdits returns deep VT clones of non-nil KconfigEdit messages.
func cloneKconfigEdits(edits []*os_kconfig.KconfigEdit) []*os_kconfig.KconfigEdit {
	if len(edits) == 0 {
		return nil
	}
	out := make([]*os_kconfig.KconfigEdit, 0, len(edits))
	for _, edit := range edits {
		if edit == nil {
			continue
		}
		out = append(out, edit.CloneVT())
	}
	return out
}

// cloneOptionalSourcePin returns a VT clone of pin when non-empty, or nil otherwise.
func cloneOptionalSourcePin(pin *os_kconfig.SourcePin) *os_kconfig.SourcePin {
	if pin == nil || pin.SizeVT() == 0 {
		return nil
	}
	return pin.CloneVT()
}

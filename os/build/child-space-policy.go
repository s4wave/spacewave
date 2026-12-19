package os_build

import (
	"strings"

	"github.com/pkg/errors"
)

// ChildSpacePolicy governs the explicit, least-privilege grants attached to an
// isolated child Space build run. Every check fails closed when unset.
type ChildSpacePolicy struct {
	// ChildSpaceID identifies the isolated child Space created for this run.
	ChildSpaceID string
	// ParentSpaceID identifies the parent Space that owns the workspace.
	ParentSpaceID string
	// ReadInputs lists parent Space object keys this run may materialize read-only.
	ReadInputs map[string]struct{}
	// WriteOutputPrefixes lists child Space object key prefixes the run may write.
	WriteOutputPrefixes []string
	// AllowedBackends lists Forge Sandbox backend IDs authorized for this run.
	AllowedBackends map[string]struct{}
	// PromoteTargets lists parent Space object keys authorized to receive promoted
	// immutable outputs after terminal verification succeeds.
	PromoteTargets map[string]struct{}
}

// AuthorizeRead checks whether sourceKey is explicitly granted for read-only
// input materialization into the child Space.
func (p *ChildSpacePolicy) AuthorizeRead(sourceKey string) error {
	if p == nil {
		return errors.Wrap(ErrAccessDenied, "child space policy is nil")
	}
	if _, ok := p.ReadInputs[sourceKey]; !ok {
		return errors.Wrapf(ErrAccessDenied, "read grant missing for input %q", sourceKey)
	}
	return nil
}

// AuthorizeWrite checks whether objKey falls under an explicitly granted child
// Space output prefix.
func (p *ChildSpacePolicy) AuthorizeWrite(objKey string) error {
	if p == nil {
		return errors.Wrap(ErrAccessDenied, "child space policy is nil")
	}
	for _, prefix := range p.WriteOutputPrefixes {
		if prefix != "" && strings.HasPrefix(objKey, prefix) {
			return nil
		}
	}
	return errors.Wrapf(ErrAccessDenied, "write grant missing for child object %q", objKey)
}

// AuthorizeBackend checks whether backendID is authorized for this child Space.
func (p *ChildSpacePolicy) AuthorizeBackend(backendID string) error {
	if p == nil {
		return errors.Wrap(ErrAccessDenied, "child space policy is nil")
	}
	if _, ok := p.AllowedBackends[backendID]; !ok {
		return errors.Wrapf(ErrAccessDenied, "sandbox backend %q not authorized", backendID)
	}
	return nil
}

// AuthorizePromote checks whether parentKey is explicitly granted for output
// promotion from the child Space into the parent Space.
func (p *ChildSpacePolicy) AuthorizePromote(parentKey string) error {
	if p == nil {
		return errors.Wrap(ErrAccessDenied, "child space policy is nil")
	}
	if _, ok := p.PromoteTargets[parentKey]; !ok {
		return errors.Wrapf(ErrAccessDenied, "promote grant missing for parent key %q", parentKey)
	}
	return nil
}

package space_exec

import "github.com/pkg/errors"

var (
	// ErrSandboxRuntimeRequired is returned when a non-block plugin build or
	// live plugin frontend reaches a Worker without an active s4fs-ns or
	// kvm-qemu sandbox runtime.
	ErrSandboxRuntimeRequired = errors.New("space-exec: sandbox runtime required for non-block plugin build")
)

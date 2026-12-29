// Package os_space_subspace creates, opens, and attaches local Bubblewrap
// Forge Workers to disposable child Spaces shared by OS build and OS sources
// services.
package os_space_subspace

import "github.com/pkg/errors"

var (
	// ErrUnavailable reports that the controller bus, provider account, or Space
	// mount needed for a disposable child Space is unavailable.
	ErrUnavailable = errors.New("disposable sub-space unavailable")
	// ErrAccessDenied reports that a child Space request violated isolation rules
	// or lacked a sandbox runtime.
	ErrAccessDenied = errors.New("disposable sub-space access denied")
	// ErrDeviceNotApproved reports that no approved Device with a Forge Worker
	// key was provided.
	ErrDeviceNotApproved = errors.New("approved device with forge worker is required")
	// ErrNotFound reports that a referenced disposable child Space could not be
	// found or mounted.
	ErrNotFound = errors.New("disposable sub-space not found")
)

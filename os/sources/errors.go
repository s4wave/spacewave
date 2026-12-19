// Package os_sources defines typed system-source provider contracts,
// cryptographic and target-compatibility gates, Forge Sandbox staging, and
// Spacewave OS handoff assembly for Buildroot, SkiffOS, Debian APT, Gentoo,
// and Arch Linux sources.
package os_sources

import "errors"

var (
	// ErrInvalidPin indicates a required snapshot, revision, keyring, or hash
	// pin is missing or malformed before solving begins.
	ErrInvalidPin = errors.New("os/sources: invalid source pin")
	// ErrUntrustedSignature indicates a repository metadata or package
	// signature failed cryptographic verification against the pinned keyring.
	ErrUntrustedSignature = errors.New("os/sources: untrusted or invalid signature")
	// ErrDigestMismatch indicates an index, archive, or artifact digest did not
	// match its pinned or signed hash.
	ErrDigestMismatch = errors.New("os/sources: digest mismatch")
	// ErrArchMismatch indicates a package, ELF binary, kernel, or module does
	// not match the target machine architecture.
	ErrArchMismatch = errors.New("os/sources: architecture mismatch")
	// ErrABIMismatch indicates a userspace binary or toolchain ABI does not
	// match the target profile ABI.
	ErrABIMismatch = errors.New("os/sources: userspace ABI mismatch")
	// ErrKernelModuleMismatch indicates the staged kernel release does not match
	// the staged /lib/modules release directory or module vermagic.
	ErrKernelModuleMismatch = errors.New("os/sources: kernel and module release mismatch")
	// ErrMissingS4FS indicates the selected kernel or module tree lacks s4fs
	// filesystem driver support required by Spacewave OS.
	ErrMissingS4FS = errors.New("os/sources: kernel lacks s4fs support")
	// ErrMissingDriver indicates the selected kernel or module tree lacks a
	// required early storage or board driver.
	ErrMissingDriver = errors.New("os/sources: kernel lacks required driver")
	// ErrMissingFirmware indicates a board-required firmware blob is absent from
	// the staged outputs.
	ErrMissingFirmware = errors.New("os/sources: required board firmware missing")
	// ErrBootProtocolMismatch indicates a provider does not satisfy the board's
	// required boot protocol.
	ErrBootProtocolMismatch = errors.New("os/sources: boot protocol mismatch")
	// ErrMissingRequiredOutput indicates a required handoff output role is not
	// supplied by any staged output.
	ErrMissingRequiredOutput = errors.New("os/sources: required output missing")
	// ErrDuplicateOwner indicates two staged outputs claim the same output role.
	ErrDuplicateOwner = errors.New("os/sources: duplicate output role owner")
	// ErrPathCollision indicates two providers own the same filesystem path.
	ErrPathCollision = errors.New("os/sources: filesystem path collision between providers")
	// ErrRootOnlyBoardReplace indicates a root-only distribution provider tried
	// to claim board adapter boot outputs without board boot support.
	ErrRootOnlyBoardReplace = errors.New("os/sources: root-only provider cannot replace board adapter")
	// ErrHostRootForbidden indicates a sandbox spec or staging action attempted
	// to mount or fall back to the host root filesystem or host package state.
	ErrHostRootForbidden = errors.New("os/sources: host root fallback is forbidden")
	// ErrDependencyCycle indicates a cyclic package dependency graph.
	ErrDependencyCycle = errors.New("os/sources: dependency cycle detected")
	// ErrUnresolvedDependency indicates a required package dependency could not
	// be satisfied from the pinned repository snapshot.
	ErrUnresolvedDependency = errors.New("os/sources: unresolved dependency")
	// ErrPackageConflict indicates mutually conflicting packages were selected
	// in the same resolved transaction.
	ErrPackageConflict = errors.New("os/sources: conflicting packages selected")
	// ErrSandboxFailed indicates a Forge Sandbox staging execution failed or
	// exited non-zero.
	ErrSandboxFailed = errors.New("os/sources: sandbox staging failed")
	// ErrReconciliationFailed indicates a staged root violates Spacewave OS
	// immutable root, persistent /data, or package database policy.
	ErrReconciliationFailed = errors.New("os/sources: immutable root reconciliation failed")
	// ErrArtifactTooLarge indicates an archive, file, metadata blob, or rootfs
	// exceeded configured bounded staging limits.
	ErrArtifactTooLarge = errors.New("os/sources: staged artifact exceeds size or entry limit")
)

package s4wave_space_bridge

import (
	"errors"
	"strings"
)

const (
	// CrossSpaceBridgeServiceID is the allowed host service ID under which each
	// Space generation serves CrossSpaceBridgeService to its plugins.
	CrossSpaceBridgeServiceID = "s4wave/host/cross-space-bridge"

	// ErrCodeUnbridged reports that no Device-local grant covers the requested
	// cross-Space operation.
	ErrCodeUnbridged = "cross-space/unbridged"
	// ErrCodeRevoked reports that an active cross-Space lease ended because its
	// Device-local grant was removed or narrowed.
	ErrCodeRevoked = "cross-space/revoked"
	// ErrCodeTargetUnmounted reports that the target Space is not currently
	// mounted or unlocked on this Device.
	ErrCodeTargetUnmounted = "cross-space/target-unmounted"
	// ErrCodeTargetDenied reports that this Device's SharedObject role in the
	// target Space does not permit the requested access.
	ErrCodeTargetDenied = "cross-space/target-denied"
)

// BridgeError is a structured cross-Space bridge error carrying one canonical
// error code (ErrCodeUnbridged, ErrCodeRevoked, ErrCodeTargetUnmounted, or
// ErrCodeTargetDenied).
type BridgeError struct {
	// Code is one of the canonical cross-space/* error codes.
	Code string
	// Message describes the refusal or termination cause.
	Message string
}

// NewError constructs a BridgeError with code and message.
func NewError(code, message string) error {
	return &BridgeError{Code: code, Message: message}
}

// Error formats the error with its canonical code prefix so it survives SRPC
// string transport cleanly.
func (e *BridgeError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message == "" {
		return e.Code
	}
	return e.Code + ": " + e.Message
}

// ErrorCode extracts the canonical cross-space/* error code from err, or
// returns "" when err is not a bridge error.
func ErrorCode(err error) string {
	// Check typed BridgeError first.
	if err == nil {
		return ""
	}
	var be *BridgeError
	if errors.As(err, &be) && be.Code != "" {
		return be.Code
	}

	// Fall back to matching the canonical code prefix after SRPC transport.
	msg := err.Error()
	for _, code := range []string{
		ErrCodeRevoked,
		ErrCodeUnbridged,
		ErrCodeTargetUnmounted,
		ErrCodeTargetDenied,
	} {
		if strings.Contains(msg, code) {
			return code
		}
	}
	return ""
}

// BuildGrantCLIHint returns an actionable copy-paste CLI command granting
// pluginID in sourceSpaceID bridge access to targetSpaceID. Flags precede
// positional arguments so urfave/cli parses every flag cleanly.
func BuildGrantCLIHint(sourceSpaceID, targetSpaceID, pluginID string) string {
	// Format a copy-paste preset command with flags before positional Space IDs.
	pluginFlag := ""
	if pluginID != "" && pluginID != "glados-core" {
		pluginFlag = " --plugin " + pluginID
	}
	return "spacewave device bridge grant --preset liaison" + pluginFlag + " " + sourceSpaceID + " " + targetSpaceID
}

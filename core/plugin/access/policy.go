// Package plugin_access owns the single closed RPC access table for plugins
// outside the host set and the StarPC invoker filter that enforces it across
// every plugin-facing Resource tree and owner-lent engine boundary.
//
// Every known Resource RPC method has one explicit Policy entry in the table.
// Any unlisted service or method fails closed by default (ModeEnforce), except
// that a plugin may call an unlisted service on a Resource it serves itself, as
// PluginServedInvoker describes. A table entry always decides first. Setting
// UnlistedServiceModeEnv to "log-only" switches only unlisted services back to
// structured would-be-refusal logging (ModeLogOnly) for observation; explicitly
// classified PolicyHostOnly, PolicySecretGrant, and PolicyGatewayGrant methods,
// as well as unlisted methods on known services, remain strictly enforced in
// every mode.
package plugin_access

import (
	"os"
	"strings"
)

// UnlistedServiceModeEnv selects how calls to services absent from the closed
// table are handled at runtime. Set it to "log" or "log-only" to log structured
// would-be refusals and admit unlisted services for observation; any other value
// (including unset or "enforce") enforces fail-closed refusal.
const UnlistedServiceModeEnv = "SPACEWAVE_PLUGIN_ACCESS_UNLISTED"

const (
	// QuestionResourceServiceID is the GLaDOS Question typed-object service
	// reached through AccessTypedObject on an owner-lent World engine.
	QuestionResourceServiceID = "glados.sdk.question.QuestionResourceService"
	// SittingResourceServiceID is the GLaDOS Sitting typed-object service
	// reached through AccessTypedObject on an owner-lent World engine.
	SittingResourceServiceID = "glados.sdk.sitting.SittingResourceService"
)

// Policy classifies which plugins outside the host set may invoke a Resource
// RPC method.
type Policy uint8

const (
	// PolicyHostOnly refuses every plugin outside the host set. It is the zero
	// value so any absent entry fails closed.
	PolicyHostOnly Policy = iota
	// PolicyAnyPlugin admits any plugin outside the host set. Resource ownership,
	// Space pinning, and World write guards still bound the call.
	PolicyAnyPlugin
	// PolicySecretGrant admits a Space plugin only when Device policy grants it
	// access to that Space's Secrets.
	PolicySecretGrant
	// PolicyGatewayGrant admits a Space plugin only when Device policy grants it
	// session-gateway approval for that Space.
	PolicyGatewayGrant
)

// String returns the stable label for p used in logs and diagnostics.
func (p Policy) String() string {
	switch p {
	case PolicyHostOnly:
		return "host-only"
	case PolicyAnyPlugin:
		return "any-plugin"
	case PolicySecretGrant:
		return "secret-grant"
	case PolicyGatewayGrant:
		return "gateway-grant"
	default:
		return "unknown"
	}
}

// Mode controls how the filter handles a call to an unlisted service.
type Mode uint8

const (
	// ModeEnforce refuses unlisted services (fail-closed default).
	ModeEnforce Mode = iota
	// ModeLogOnly logs a structured would-be refusal for unlisted services and
	// admits them for production observation.
	ModeLogOnly
)

// String returns the stable label for m used in structured logs.
func (m Mode) String() string {
	switch m {
	case ModeEnforce:
		return "enforce"
	case ModeLogOnly:
		return "log-only"
	default:
		return "unknown"
	}
}

// DefaultMode reads UnlistedServiceModeEnv and returns ModeLogOnly when it is
// explicitly set to "log" or "log-only". Unset, empty, "enforce", and any
// unrecognized value return ModeEnforce so configuration mistakes fail closed.
func DefaultMode() Mode {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(UnlistedServiceModeEnv))) {
	case "log", "log-only":
		return ModeLogOnly
	default:
		return ModeEnforce
	}
}

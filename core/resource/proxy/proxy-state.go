//go:build !js

package proxy

// ProxyPhase mirrors RuntimeTargetSwitcher.tla's connection lifecycle phases.
type ProxyPhase string

const (
	// PhaseDisconnected means no target is attached or pending.
	PhaseDisconnected ProxyPhase = "disconnected"
	// PhaseConnecting means the proxy is dialing PendingTarget.
	PhaseConnecting ProxyPhase = "connecting"
	// PhaseAttached means an active SRPC session is serving ActiveTarget.
	PhaseAttached ProxyPhase = "attached"
	// PhaseReconnecting means the prior target disconnected and is awaiting re-bind.
	PhaseReconnecting ProxyPhase = "reconnecting"
	// PhaseError means the latest connect attempt failed.
	PhaseError ProxyPhase = "error"
)

// ProxyState is an immutable snapshot of the proxy's target attachment state.
type ProxyState struct {
	// Phase is the current ProxyPhase.
	Phase ProxyPhase
	// ActiveTarget is the connected RuntimeTarget URI when Phase is PhaseAttached.
	ActiveTarget string
	// PendingTarget is the target being dialed or reconnected.
	PendingTarget string
	// LastError records the error message when Phase is PhaseError.
	LastError string
}

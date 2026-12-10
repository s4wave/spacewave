---- MODULE RuntimeTargetSwitcher ----
\* State machine for a Spacewave UI shell attaching to and switching between
\* RuntimeTargets (local daemon Unix socket, remote SSH/QUIC daemon, or
\* embedded local fallback). Enforces single-writer safety and clean detach.

VARIABLES phase, activeTarget, pendingTarget, embeddedCoreRunning
vars == <<phase, activeTarget, pendingTarget, embeddedCoreRunning>>

Targets == {"none", "local_daemon", "remote_ssh", "remote_quic", "embedded"}
ExternalTargets == {"local_daemon", "remote_ssh", "remote_quic"}
Phases == {"disconnected", "connecting", "attached", "reconnecting", "error"}

Init ==
  /\ phase = "disconnected"
  /\ activeTarget = "none"
  /\ pendingTarget = "none"
  /\ embeddedCoreRunning = FALSE

SelectExternal(t) ==
  /\ t \in ExternalTargets
  /\ phase \in {"disconnected", "attached", "reconnecting", "error"}
  /\ phase' = "connecting"
  /\ activeTarget' = "none"
  /\ pendingTarget' = t
  /\ embeddedCoreRunning' = FALSE

SelectEmbedded ==
  /\ phase \in {"disconnected", "attached", "reconnecting", "error"}
  /\ phase' = "connecting"
  /\ activeTarget' = "none"
  /\ pendingTarget' = "embedded"
  /\ embeddedCoreRunning' = TRUE

ConnectSucceed ==
  /\ phase = "connecting"
  /\ pendingTarget /= "none"
  /\ phase' = "attached"
  /\ activeTarget' = pendingTarget
  /\ pendingTarget' = "none"
  /\ UNCHANGED embeddedCoreRunning

ConnectFail ==
  /\ phase = "connecting"
  /\ pendingTarget /= "none"
  /\ phase' = "error"
  /\ activeTarget' = "none"
  /\ pendingTarget' = "none"
  /\ embeddedCoreRunning' = FALSE

ConnectionLost ==
  /\ phase = "attached"
  /\ activeTarget \in ExternalTargets
  /\ phase' = "reconnecting"
  /\ pendingTarget' = activeTarget
  /\ activeTarget' = "none"
  /\ UNCHANGED embeddedCoreRunning

ReconnectSucceed ==
  /\ phase = "reconnecting"
  /\ pendingTarget \in ExternalTargets
  /\ phase' = "attached"
  /\ activeTarget' = pendingTarget
  /\ pendingTarget' = "none"
  /\ UNCHANGED embeddedCoreRunning

Disconnect ==
  /\ phase \in {"attached", "connecting", "reconnecting", "error"}
  /\ phase' = "disconnected"
  /\ activeTarget' = "none"
  /\ pendingTarget' = "none"
  /\ embeddedCoreRunning' = FALSE

Next ==
  \/ \E t \in ExternalTargets : SelectExternal(t)
  \/ SelectEmbedded
  \/ ConnectSucceed
  \/ ConnectFail
  \/ ConnectionLost
  \/ ReconnectSucceed
  \/ Disconnect

TypeOK ==
  /\ phase \in Phases
  /\ activeTarget \in Targets
  /\ pendingTarget \in Targets
  /\ embeddedCoreRunning \in BOOLEAN

\* Never run an embedded local core while attached to or connecting to an external daemon.
NoDualWriter ==
  (activeTarget \in ExternalTargets \/ pendingTarget \in ExternalTargets) => ~embeddedCoreRunning

\* Attached state always names a concrete target and leaves no pending switch.
AttachedHasActiveTarget ==
  phase = "attached" => (activeTarget /= "none" /\ pendingTarget = "none")

\* Only the embedded target runs the embedded core.
EmbeddedCoreMatchesTarget ==
  embeddedCoreRunning => (activeTarget = "embedded" \/ pendingTarget = "embedded")
====

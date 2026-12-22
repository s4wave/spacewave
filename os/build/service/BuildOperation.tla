--------------------------- MODULE BuildOperation ---------------------------
(*
  Formal safety model for persisted World state machines covering planning,
  submission, idempotency, client disconnect, and daemon restart recovery.

  Models:
    - Prompt persistence of OPERATION_PHASE_PLANNING in the parent World before
      creating any child Space.
    - Prompt persistence of OPERATION_PHASE_SUBMITTING in the parent World while
      Forge submission executes on the service lifecycle context.
    - Idempotent duplicate SubmitPlanBuild and SubmitStartBuild requests
      (at most one child Space and at most one Forge Job per operation key).
    - Client disconnect during PLANNING, SUBMITTING, or RUNNING never cancels
      or duplicates an in-flight operation; reconnecting clients rediscover it.
    - Explicit cancellation transitions PLANNED, SUBMITTING, or RUNNING to
      CANCELED and prevents late job activation.
    - Daemon restart recovers persisted operations cleanly without duplicating
      submissions or losing run discovery.
    - Workspace revision drift fences submission into STALE.
*)

EXTENDS Naturals

VARIABLES
  opPhase,        \* Persisted BuildOperation phase in parent World
  wsRev,          \* Current saved workspace revision in parent World
  opWsRev,        \* Workspace revision bound to this operation
  childCount,     \* Number of child Spaces created for this operation (0..1)
  jobCount,       \* Number of Forge Jobs submitted for this operation (0..1)
  clientConnected,\* Whether the initiating client is connected
  daemonUp,       \* Whether the host OSBuildService daemon is running
  liveMounts      \* Count of live writable OSBuildService mounts on owning host (0..2)

vars == <<
  opPhase, wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp, liveMounts
>>

Phases == {
  "none", "planning", "planned", "submitting", "running",
  "succeeded", "failed", "canceled", "stale", "worker_lost"
}

TerminalPhases == {"succeeded", "failed", "canceled", "stale", "worker_lost"}

TypeOK ==
  /\ opPhase \in Phases
  /\ wsRev \in 1..2
  /\ opWsRev \in 0..2
  /\ childCount \in 0..1
  /\ jobCount \in 0..1
  /\ clientConnected \in BOOLEAN
  /\ daemonUp \in BOOLEAN
  /\ liveMounts \in 0..2
  /\ daemonUp <=> (liveMounts >= 1)

Init ==
  /\ opPhase = "none"
  /\ wsRev = 1
  /\ opWsRev = 0
  /\ childCount = 0
  /\ jobCount = 0
  /\ clientConnected = TRUE
  /\ daemonUp = TRUE
  /\ liveMounts = 1

\* SubmitPlanBuild persists PLANNING in parent World before creating a child.
SubmitPlanNew ==
  /\ daemonUp
  /\ opPhase = "none"
  /\ opPhase' = "planning"
  /\ opWsRev' = wsRev
  /\ UNCHANGED <<wsRev, childCount, jobCount, clientConnected, daemonUp, liveMounts>>

\* Duplicate SubmitPlanBuild with the same idempotency key returns the existing
\* operation without creating another child Space or changing phase.
SubmitPlanDuplicate ==
  /\ daemonUp
  /\ opPhase # "none"
  /\ UNCHANGED vars

\* Background planner creates the single child Space and transitions to PLANNED.
\* Proceeds even if the initiating client disconnected.
PlanComplete ==
  /\ daemonUp
  /\ opPhase = "planning"
  /\ childCount = 0
  /\ childCount' = 1
  /\ opPhase' = "planned"
  /\ UNCHANGED <<wsRev, opWsRev, jobCount, clientConnected, daemonUp, liveMounts>>

\* Background planner fails cleanly.
PlanFail ==
  /\ daemonUp
  /\ opPhase = "planning"
  /\ opPhase' = "failed"
  /\ UNCHANGED <<wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp, liveMounts>>

\* Workspace edit advances saved revision.
WorkspaceEdit ==
  /\ wsRev = 1
  /\ opPhase \in {"planning", "planned", "running"}
  /\ wsRev' = 2
  /\ UNCHANGED <<opPhase, opWsRev, childCount, jobCount, clientConnected, daemonUp, liveMounts>>

\* SubmitStartBuild transitions PLANNED -> SUBMITTING when revision is fresh.
SubmitStartFresh ==
  /\ daemonUp
  /\ opPhase = "planned"
  /\ wsRev = opWsRev
  /\ jobCount = 0
  /\ opPhase' = "submitting"
  /\ UNCHANGED <<wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp, liveMounts>>

\* SubmitStartBuild rejects stale workspace revision.
SubmitStartStale ==
  /\ daemonUp
  /\ opPhase = "planned"
  /\ wsRev # opWsRev
  /\ opPhase' = "stale"
  /\ UNCHANGED <<wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp, liveMounts>>

\* Duplicate SubmitStartBuild after already submitting/running is idempotent.
SubmitStartDuplicate ==
  /\ daemonUp
  /\ opPhase \in {"submitting", "running", "succeeded", "failed", "canceled", "stale", "worker_lost"}
  /\ UNCHANGED vars

\* Forge Job is submitted once on the service lifecycle context and transitions
\* SUBMITTING -> RUNNING even when the initiating client already disconnected.
ForgeJobSubmitted ==
  /\ daemonUp
  /\ opPhase = "submitting"
  /\ jobCount = 0
  /\ jobCount' = 1
  /\ opPhase' = "running"
  /\ UNCHANGED <<wsRev, opWsRev, childCount, clientConnected, daemonUp, liveMounts>>

\* Background submission fails cleanly (for example consent or Forge error).
SubmitStartFail ==
  /\ daemonUp
  /\ opPhase = "submitting"
  /\ jobCount = 0
  /\ opPhase' = "failed"
  /\ UNCHANGED <<wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp, liveMounts>>

\* Explicit CancelBuildRun cancels a PLANNED, SUBMITTING, or RUNNING operation.
ExplicitCancel ==
  /\ daemonUp
  /\ opPhase \in {"planned", "submitting", "running"}
  /\ opPhase' = "canceled"
  /\ UNCHANGED <<wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp, liveMounts>>

\* Running build finishes.
BuildFinish(target) ==
  /\ daemonUp
  /\ opPhase = "running"
  /\ target \in {"succeeded", "failed", "canceled"}
  /\ opPhase' = target
  /\ UNCHANGED <<wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp, liveMounts>>

\* Client disconnects or reconnects at any time without affecting opPhase.
ClientToggle ==
  /\ clientConnected' = ~clientConnected
  /\ UNCHANGED <<opPhase, wsRev, opWsRev, childCount, jobCount, daemonUp, liveMounts>>

\* A second writable SpaceResource mounts on the owning host while the daemon is up.
\* Because liveMounts >= 1, boot recovery is skipped and active operations are untouched.
MountSecondService ==
  /\ daemonUp
  /\ liveMounts = 1
  /\ liveMounts' = 2
  /\ UNCHANGED <<opPhase, wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp>>

\* A secondary writable SpaceResource closes while another live mount remains.
UnmountSecondService ==
  /\ daemonUp
  /\ liveMounts = 2
  /\ liveMounts' = 1
  /\ UNCHANGED <<opPhase, wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp>>

\* A foreign host mounts the Space and skips recovery for operations owned by this host.
ForeignHostMount ==
  /\ UNCHANGED vars

\* Daemon crashes (all in-process writable mounts terminate).
DaemonCrash ==
  /\ daemonUp
  /\ daemonUp' = FALSE
  /\ liveMounts' = 0
  /\ UNCHANGED <<opPhase, wsRev, opWsRev, childCount, jobCount, clientConnected>>

\* Daemon restarts: first writable mount (0 -> 1) runs boot recovery synchronously
\* before serving RPCs, settling interrupted planning/submitting/running ops.
DaemonRecover ==
  /\ ~daemonUp
  /\ liveMounts = 0
  /\ daemonUp' = TRUE
  /\ liveMounts' = 1
  /\ opPhase' = IF opPhase = "planning" /\ childCount = 0 THEN "failed"
                ELSE IF opPhase = "submitting" /\ jobCount = 0 THEN "failed"
                ELSE IF opPhase = "running" THEN "worker_lost"
                ELSE opPhase
  /\ UNCHANGED <<wsRev, opWsRev, childCount, jobCount, clientConnected>>

Next ==
  \/ SubmitPlanNew
  \/ SubmitPlanDuplicate
  \/ PlanComplete
  \/ PlanFail
  \/ WorkspaceEdit
  \/ SubmitStartFresh
  \/ SubmitStartStale
  \/ SubmitStartDuplicate
  \/ ForgeJobSubmitted
  \/ SubmitStartFail
  \/ ExplicitCancel
  \/ BuildFinish("succeeded")
  \/ BuildFinish("failed")
  \/ BuildFinish("canceled")
  \/ ClientToggle
  \/ MountSecondService
  \/ UnmountSecondService
  \/ ForeignHostMount
  \/ DaemonCrash
  \/ DaemonRecover

Spec == Init /\ [][Next]_vars

\* --- Safety Invariants ---

\* No child Space exists before PLANNING was persisted, and at most one ever exists.
SingleChildSpace ==
  /\ childCount <= 1
  /\ (childCount = 1) => (opPhase # "none")

\* At most one Forge Job is ever submitted for an operation, and only after a child exists.
SingleForgeJob ==
  /\ jobCount <= 1
  /\ (jobCount = 1) => (childCount = 1 /\ opPhase \in {"running", "succeeded", "failed", "canceled", "worker_lost"})

\* Succeeded requires a submitted job and a child Space.
SucceededRequiresJob ==
  (opPhase = "succeeded") => (childCount = 1 /\ jobCount = 1)

Safety ==
  /\ TypeOK
  /\ SingleChildSpace
  /\ SingleForgeJob
  /\ SucceededRequiresJob

\* Client disconnect or reconnect never alters the persisted operation phase.
DisconnectNeverAborts ==
  [][(clientConnected' # clientConnected) => (opPhase' = opPhase)]_vars

\* Terminal phases (including explicit cancellation) never revert or advance.
TerminalSticks ==
  [][(opPhase \in TerminalPhases) => (opPhase' = opPhase)]_vars

\* Adding or removing a concurrent writable mount while the daemon is up never
\* alters an active or terminal operation phase.
LiveMountNeverClobbers ==
  [][(daemonUp /\ daemonUp' /\ liveMounts' # liveMounts) => (opPhase' = opPhase)]_vars

=============================================================================

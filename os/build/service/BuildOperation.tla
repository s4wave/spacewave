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
  daemonUp        \* Whether the host OSBuildService daemon is running

vars == <<
  opPhase, wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp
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

Init ==
  /\ opPhase = "none"
  /\ wsRev = 1
  /\ opWsRev = 0
  /\ childCount = 0
  /\ jobCount = 0
  /\ clientConnected = TRUE
  /\ daemonUp = TRUE

\* SubmitPlanBuild persists PLANNING in parent World before creating a child.
SubmitPlanNew ==
  /\ daemonUp
  /\ opPhase = "none"
  /\ opPhase' = "planning"
  /\ opWsRev' = wsRev
  /\ UNCHANGED <<wsRev, childCount, jobCount, clientConnected, daemonUp>>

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
  /\ UNCHANGED <<wsRev, opWsRev, jobCount, clientConnected, daemonUp>>

\* Background planner fails cleanly.
PlanFail ==
  /\ daemonUp
  /\ opPhase = "planning"
  /\ opPhase' = "failed"
  /\ UNCHANGED <<wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp>>

\* Workspace edit advances saved revision.
WorkspaceEdit ==
  /\ wsRev = 1
  /\ opPhase \in {"planning", "planned", "running"}
  /\ wsRev' = 2
  /\ UNCHANGED <<opPhase, opWsRev, childCount, jobCount, clientConnected, daemonUp>>

\* SubmitStartBuild transitions PLANNED -> SUBMITTING when revision is fresh.
SubmitStartFresh ==
  /\ daemonUp
  /\ opPhase = "planned"
  /\ wsRev = opWsRev
  /\ jobCount = 0
  /\ opPhase' = "submitting"
  /\ UNCHANGED <<wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp>>

\* SubmitStartBuild rejects stale workspace revision.
SubmitStartStale ==
  /\ daemonUp
  /\ opPhase = "planned"
  /\ wsRev # opWsRev
  /\ opPhase' = "stale"
  /\ UNCHANGED <<wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp>>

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
  /\ UNCHANGED <<wsRev, opWsRev, childCount, clientConnected, daemonUp>>

\* Background submission fails cleanly (for example consent or Forge error).
SubmitStartFail ==
  /\ daemonUp
  /\ opPhase = "submitting"
  /\ jobCount = 0
  /\ opPhase' = "failed"
  /\ UNCHANGED <<wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp>>

\* Explicit CancelBuildRun cancels a PLANNED, SUBMITTING, or RUNNING operation.
ExplicitCancel ==
  /\ daemonUp
  /\ opPhase \in {"planned", "submitting", "running"}
  /\ opPhase' = "canceled"
  /\ UNCHANGED <<wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp>>

\* Running build finishes.
BuildFinish(target) ==
  /\ daemonUp
  /\ opPhase = "running"
  /\ target \in {"succeeded", "failed", "canceled"}
  /\ opPhase' = target
  /\ UNCHANGED <<wsRev, opWsRev, childCount, jobCount, clientConnected, daemonUp>>

\* Client disconnects or reconnects at any time without affecting opPhase.
ClientToggle ==
  /\ clientConnected' = ~clientConnected
  /\ UNCHANGED <<opPhase, wsRev, opWsRev, childCount, jobCount, daemonUp>>

\* Daemon crashes.
DaemonCrash ==
  /\ daemonUp
  /\ daemonUp' = FALSE
  /\ UNCHANGED <<opPhase, wsRev, opWsRev, childCount, jobCount, clientConnected>>

\* Daemon restarts and recovers persisted parent World operation state.
\* Interrupted planning/submitting without a child/job settles to failed with
\* clear recovery, while planned/running/terminal states are preserved intact.
DaemonRecover ==
  /\ ~daemonUp
  /\ daemonUp' = TRUE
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

=============================================================================

--------------------------- MODULE OSBuildService ---------------------------
(*
  Formal safety model of Spacewave's Space-scoped OSBuildService lifecycle.

  Models:
    - Space-scoped caller and writer authorization (no read-only mutations,
      no cross-Space writes, no cross-Space reconnect reads/promotions).
    - Host filesystem path refusal and strict pinned input verification.
    - Approved Device + DevicePolicy sandbox consent (zero host Make fallback).
    - Isolated disposable child run sub-Space creation with zero parent Space
      writes before verified promotion, and terminal live-worker disposal
      preserving stored child Space outputs for post-run inspection/promotion.
    - Pre-start CancelBuildRun vs StartBuild mutual exclusion and non-stale
      StartBuild failure termination (no waitForExitPlanned deadlock, B4).
    - Plan freshness fencing (workspace revision drift or digest mismatch
      transitions to "stale", never silently substitutes a new plan).
    - Per-child cache parity and mandatory graph execution audit (B1).
    - Post-board SPACEWAVE_OS system-sources assembly, cancel-during-assembly
      monotonicity (B4), and fail-closed post-restart reconnect/promotion when
      handoff or audit failed or was interrupted (B2).
    - Explicit PromoteArtifact grant gating.
*)

EXTENDS Naturals

VARIABLES
  callerAllowed,          \* Caller is bound to this parent Space
  callerWriter,           \* Caller holds WRITER/OWNER authority on this Space
  hostPathInput,          \* Request or workspace contains a host filesystem path
  pinsValid,              \* Workspace source pins and config digests verified
  deviceApproved,         \* Target Device is selectable, policy-allowed, and bwrap-capable
  hasConsent,             \* Local DevicePolicy grants bwrap for this Space
  hasPromoteGrant,        \* Target key is explicitly in PromoteTargets
  reconnectParentMatches, \* Reconnected child Space BuildRunRecord.ParentSpaceId matches this Space
  requiresHandoff,        \* Workspace selects SPACEWAVE_OS requiring post-board system-sources handoff
  wsRev,                  \* Current saved SkiffOSWorkspace draft_revision in parent Space
  planRev,                \* Frozen workspace revision inside Plan (0 before PlanBuild)
  planDigestMatches,      \* StartBuild supplied the exact frozen PlanDigest
  childSpaceCreated,      \* Isolated disposable child run sub-Space exists (outputs preserved)
  childWorkerActive,      \* Live child Worker / runBus mount is currently active
  started,                \* Atomic claimStart / claimPlannedCancel fence
  graphAuditPassed,       \* os_build.AuditGraphRun verified actual Forge execution vs Preview
  handoffVerified,        \* AssembleForBuildRun verified and persisted handoff outputs
  reconnectReadAllowed,   \* A reconnect read/inspect/promote was admitted
  reconnectSucceeded,     \* Reconnected WatchBuildRun reported RUN_PHASE_SUCCEEDED
  phase,                  \* Authoritative RunPhase
  jobState,               \* Forge Job state inside child Space
  outputsVerified,        \* Read-back verification passed on every required output
  promoted,               \* Verified artifacts promoted to parent Space
  parentWrites,           \* Number of mutations performed on parent Space World
  hostFallbackUsed        \* True if host Make or unsandboxed fallback ever ran

vars == <<
  callerAllowed, callerWriter, hostPathInput, pinsValid,
  deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
  requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
  childWorkerActive, started, graphAuditPassed, handoffVerified,
  reconnectReadAllowed, reconnectSucceeded,
  phase, jobState, outputsVerified, promoted, parentWrites, hostFallbackUsed
>>

Phases == {
  "idle", "planned", "running", "verifying", "assembling",
  "succeeded", "failed", "canceled",
  "access_denied", "worker_lost", "stale"
}

TerminalPhases == {
  "succeeded", "failed", "canceled", "access_denied", "worker_lost", "stale"
}

JobStates == {"none", "pending", "running", "complete", "canceled"}

TypeOK ==
  /\ callerAllowed \in BOOLEAN
  /\ callerWriter \in BOOLEAN
  /\ hostPathInput \in BOOLEAN
  /\ pinsValid \in BOOLEAN
  /\ deviceApproved \in BOOLEAN
  /\ hasConsent \in BOOLEAN
  /\ hasPromoteGrant \in BOOLEAN
  /\ reconnectParentMatches \in BOOLEAN
  /\ requiresHandoff \in BOOLEAN
  /\ wsRev \in 1..2
  /\ planRev \in 0..2
  /\ planDigestMatches \in BOOLEAN
  /\ childSpaceCreated \in BOOLEAN
  /\ childWorkerActive \in BOOLEAN
  /\ started \in BOOLEAN
  /\ graphAuditPassed \in BOOLEAN
  /\ handoffVerified \in BOOLEAN
  /\ reconnectReadAllowed \in BOOLEAN
  /\ reconnectSucceeded \in BOOLEAN
  /\ phase \in Phases
  /\ jobState \in JobStates
  /\ outputsVerified \in BOOLEAN
  /\ promoted \in BOOLEAN
  /\ parentWrites \in 0..1
  /\ hostFallbackUsed \in BOOLEAN

Init ==
  /\ callerAllowed \in BOOLEAN
  /\ callerWriter \in BOOLEAN
  /\ hostPathInput \in BOOLEAN
  /\ pinsValid \in BOOLEAN
  /\ deviceApproved \in BOOLEAN
  /\ hasConsent \in BOOLEAN
  /\ hasPromoteGrant \in BOOLEAN
  /\ reconnectParentMatches \in BOOLEAN
  /\ requiresHandoff \in BOOLEAN
  /\ wsRev = 1
  /\ planRev = 0
  /\ planDigestMatches \in BOOLEAN
  /\ childSpaceCreated = FALSE
  /\ childWorkerActive = FALSE
  /\ started = FALSE
  /\ graphAuditPassed = FALSE
  /\ handoffVerified = FALSE
  /\ reconnectReadAllowed = FALSE
  /\ reconnectSucceeded = FALSE
  /\ phase = "idle"
  /\ jobState = "none"
  /\ outputsVerified = FALSE
  /\ promoted = FALSE
  /\ parentWrites = 0
  /\ hostFallbackUsed = FALSE

\* PlanBuild refuses unauthorized callers, non-writers, host paths, unpinned
\* inputs, unapproved Devices, or missing sandbox consent without mutating
\* either the parent Space or creating an unguarded run.
PlanBuildDenied ==
  /\ phase = "idle"
  /\ (~callerAllowed \/ ~callerWriter \/ ~deviceApproved \/ ~hasConsent)
  /\ phase' = "access_denied"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 childWorkerActive, started, graphAuditPassed, handoffVerified,
                 reconnectReadAllowed, reconnectSucceeded,
                 jobState, outputsVerified, promoted, parentWrites, hostFallbackUsed>>

\* PlanBuild succeeds only when caller, writer, non-host-path keys, pins,
\* approved Device, and sandbox consent all pass. Creates an isolated disposable
\* child Space with an active Worker and freezes planRev = wsRev with zero parent writes.
PlanBuildOK ==
  /\ phase = "idle"
  /\ callerAllowed /\ callerWriter
  /\ ~hostPathInput /\ pinsValid
  /\ deviceApproved /\ hasConsent
  /\ planRev' = wsRev
  /\ childSpaceCreated' = TRUE
  /\ childWorkerActive' = TRUE
  /\ phase' = "planned"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planDigestMatches, started, graphAuditPassed,
                 handoffVerified, reconnectReadAllowed, reconnectSucceeded,
                 jobState, outputsVerified, promoted, parentWrites, hostFallbackUsed>>

\* A concurrent editor save advances the workspace revision after PlanBuild.
WorkspaceAdvances ==
  /\ wsRev = 1
  /\ phase \in {"planned", "running"}
  /\ wsRev' = 2
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, planRev, planDigestMatches, childSpaceCreated,
                 childWorkerActive, started, graphAuditPassed, handoffVerified,
                 reconnectReadAllowed, reconnectSucceeded,
                 phase, jobState, outputsVerified, promoted, parentWrites, hostFallbackUsed>>

\* CancelBuildRun on a PLANNED run atomically claims the start fence, transitions
\* directly to "canceled", and disposes the live child Worker while preserving the child Space.
CancelBuildPlanned ==
  /\ phase = "planned" /\ ~started
  /\ callerAllowed /\ callerWriter
  /\ started' = TRUE
  /\ childWorkerActive' = FALSE
  /\ phase' = "canceled"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 graphAuditPassed, handoffVerified, reconnectReadAllowed,
                 reconnectSucceeded, jobState, outputsVerified, promoted,
                 parentWrites, hostFallbackUsed>>

\* StartBuild rejects any stale plan (wsRev # planRev) or digest mismatch
\* and disposes the live child Worker.
StartBuildStale ==
  /\ phase = "planned" /\ ~started
  /\ callerAllowed /\ callerWriter
  /\ (wsRev # planRev \/ ~planDigestMatches)
  /\ started' = TRUE
  /\ childWorkerActive' = FALSE
  /\ phase' = "stale"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 graphAuditPassed, handoffVerified, reconnectReadAllowed,
                 reconnectSucceeded, jobState, outputsVerified, promoted,
                 parentWrites, hostFallbackUsed>>

\* Non-stale StartBuild errors after claimStart (for example ErrUnpinnedSource
\* or World read failure) always transition out of "planned" into "failed" and
\* dispose the live child Worker so CancelBuildRun never deadlocks (B4).
StartBuildNonStaleError ==
  /\ phase = "planned" /\ ~started
  /\ callerAllowed /\ callerWriter
  /\ wsRev = planRev /\ planDigestMatches
  /\ started' = TRUE
  /\ childWorkerActive' = FALSE
  /\ phase' = "failed"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 graphAuditPassed, handoffVerified, reconnectReadAllowed,
                 reconnectSucceeded, jobState, outputsVerified, promoted,
                 parentWrites, hostFallbackUsed>>

\* StartBuild submits real Forge sandbox Tasks into the isolated child Space.
\* Submission always enters "running" and never reports "succeeded".
StartBuildOK ==
  /\ phase = "planned" /\ ~started
  /\ callerAllowed /\ callerWriter
  /\ ~hostPathInput /\ pinsValid
  /\ deviceApproved /\ hasConsent
  /\ childSpaceCreated /\ childWorkerActive
  /\ wsRev = planRev /\ planDigestMatches
  /\ started' = TRUE
  /\ phase' = "running"
  /\ jobState' = "pending"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 childWorkerActive, graphAuditPassed, handoffVerified,
                 reconnectReadAllowed, reconnectSucceeded,
                 outputsVerified, promoted, parentWrites, hostFallbackUsed>>

\* Forge Worker starts executing a Pass.
ForgePassStarts ==
  /\ phase = "running" /\ jobState = "pending"
  /\ jobState' = "running"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 childWorkerActive, started, graphAuditPassed, handoffVerified,
                 reconnectReadAllowed, reconnectSucceeded,
                 phase, outputsVerified, promoted, parentWrites, hostFallbackUsed>>

\* Forge Worker executes the Job and completes, entering read-back verification + audit.
ForgeJobCompletes ==
  /\ phase = "running" /\ jobState \in {"pending", "running"}
  /\ jobState' = "complete"
  /\ phase' = "verifying"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 childWorkerActive, started, graphAuditPassed, handoffVerified,
                 reconnectReadAllowed, reconnectSucceeded,
                 outputsVerified, promoted, parentWrites, hostFallbackUsed>>

\* Forge Worker fails a Task and disposes the live child Worker.
ForgeJobFails ==
  /\ phase = "running" /\ jobState \in {"pending", "running"}
  /\ jobState' = "complete"
  /\ childWorkerActive' = FALSE
  /\ phase' = "failed"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 started, graphAuditPassed, handoffVerified, reconnectReadAllowed,
                 reconnectSucceeded, outputsVerified, promoted, parentWrites,
                 hostFallbackUsed>>

\* Assigned Forge Worker stops or disconnects mid-run and disposes child state.
WorkerLost ==
  /\ phase = "running" /\ jobState \in {"pending", "running"}
  /\ childWorkerActive' = FALSE
  /\ phase' = "worker_lost"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 started, graphAuditPassed, handoffVerified, reconnectReadAllowed,
                 reconnectSucceeded, jobState, outputsVerified, promoted,
                 parentWrites, hostFallbackUsed>>

\* CancelBuildRun cancels an active run, drains it into "canceled", and disposes the live Worker.
CancelBuildRun ==
  /\ phase = "running" /\ callerAllowed /\ callerWriter
  /\ jobState' = "canceled"
  /\ childWorkerActive' = FALSE
  /\ phase' = "canceled"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 started, graphAuditPassed, handoffVerified, reconnectReadAllowed,
                 reconnectSucceeded, outputsVerified, promoted, parentWrites,
                 hostFallbackUsed>>

\* Read-back verification + graph audit succeeds for runs not requiring handoff,
\* disposing the live child Worker while preserving stored child Space outputs (B1).
VerifyOutputsOK ==
  /\ phase = "verifying" /\ jobState = "complete" /\ ~requiresHandoff
  /\ graphAuditPassed' = TRUE
  /\ outputsVerified' = TRUE
  /\ childWorkerActive' = FALSE
  /\ phase' = "succeeded"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 started, handoffVerified, reconnectReadAllowed, reconnectSucceeded,
                 jobState, promoted, parentWrites, hostFallbackUsed>>

\* Board verification + graph audit succeeds for SPACEWAVE_OS runs and enters
\* system-sources handoff assembly without reporting SUCCEEDED yet (B1/B2).
VerifyBoardEnterAssembly ==
  /\ phase = "verifying" /\ jobState = "complete" /\ requiresHandoff
  /\ graphAuditPassed' = TRUE
  /\ phase' = "assembling"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 childWorkerActive, started, handoffVerified, reconnectReadAllowed,
                 reconnectSucceeded, jobState, outputsVerified, promoted,
                 parentWrites, hostFallbackUsed>>

\* Read-back verification or graph execution audit fails and disposes the live Worker (B1).
VerifyOutputsFailed ==
  /\ phase = "verifying" /\ jobState = "complete"
  /\ outputsVerified' = FALSE
  /\ childWorkerActive' = FALSE
  /\ phase' = "failed"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 started, graphAuditPassed, handoffVerified, reconnectReadAllowed,
                 reconnectSucceeded, jobState, promoted, parentWrites, hostFallbackUsed>>

\* System-sources handoff succeeds, persists HandoffCompleted, and disposes the live Worker (B2).
VerifyHandoffOK ==
  /\ phase = "assembling" /\ graphAuditPassed
  /\ handoffVerified' = TRUE
  /\ outputsVerified' = TRUE
  /\ childWorkerActive' = FALSE
  /\ phase' = "succeeded"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 started, graphAuditPassed, reconnectReadAllowed, reconnectSucceeded,
                 jobState, promoted, parentWrites, hostFallbackUsed>>

\* System-sources handoff fails or is interrupted by daemon restart, persists
\* failure, and disposes the live Worker (never reports SUCCEEDED, B2).
VerifyHandoffFailed ==
  /\ phase = "assembling"
  /\ handoffVerified' = FALSE
  /\ outputsVerified' = FALSE
  /\ childWorkerActive' = FALSE
  /\ phase' = "failed"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 started, graphAuditPassed, reconnectReadAllowed, reconnectSucceeded,
                 jobState, promoted, parentWrites, hostFallbackUsed>>

\* CancelBuildRun during system-sources assembly cancels monitor/staging, persists
\* CANCELED, and disposes the live Worker without ever reporting SUCCEEDED or FAILED (B4).
CancelDuringAssembly ==
  /\ phase = "assembling" /\ callerAllowed /\ callerWriter
  /\ jobState' = "canceled"
  /\ handoffVerified' = FALSE
  /\ outputsVerified' = FALSE
  /\ childWorkerActive' = FALSE
  /\ phase' = "canceled"
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 started, graphAuditPassed, reconnectReadAllowed, reconnectSucceeded,
                 promoted, parentWrites, hostFallbackUsed>>

\* Post-disposal or post-restart reconnect (WatchBuildRun / InspectArtifactTree)
\* admits access ONLY when caller is authorized and BuildRunRecord.ParentSpaceId matches.
ReconnectInspect ==
  /\ childSpaceCreated
  /\ callerAllowed /\ reconnectParentMatches
  /\ ~reconnectReadAllowed
  /\ reconnectReadAllowed' = TRUE
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 childWorkerActive, started, graphAuditPassed, handoffVerified,
                 reconnectSucceeded, phase, jobState, outputsVerified, promoted,
                 parentWrites, hostFallbackUsed>>

\* Reconnected WatchBuildRun reports SUCCEEDED ONLY after verified graph audit
\* and persisted system-sources handoff (never on failed/interrupted assembly, B2).
ReconnectWatchSucceeded ==
  /\ childSpaceCreated
  /\ callerAllowed /\ reconnectParentMatches
  /\ phase = "succeeded" /\ outputsVerified /\ graphAuditPassed
  /\ (~requiresHandoff \/ handoffVerified)
  /\ ~reconnectSucceeded
  /\ reconnectSucceeded' = TRUE
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 childWorkerActive, started, graphAuditPassed, handoffVerified,
                 reconnectReadAllowed, phase, jobState, outputsVerified, promoted,
                 parentWrites, hostFallbackUsed>>

\* PromoteArtifact writes to the parent Space ONLY after verified terminal
\* success, graph audit, required handoff completion, writer authorization,
\* parent Space ownership match, and explicit PromoteTargets grant.
PromoteArtifact ==
  /\ phase = "succeeded" /\ outputsVerified /\ graphAuditPassed /\ childSpaceCreated
  /\ (~requiresHandoff \/ handoffVerified)
  /\ callerAllowed /\ callerWriter /\ reconnectParentMatches /\ hasPromoteGrant /\ ~promoted
  /\ promoted' = TRUE
  /\ parentWrites' = 1
  /\ UNCHANGED <<callerAllowed, callerWriter, hostPathInput, pinsValid,
                 deviceApproved, hasConsent, hasPromoteGrant, reconnectParentMatches,
                 requiresHandoff, wsRev, planRev, planDigestMatches, childSpaceCreated,
                 childWorkerActive, started, graphAuditPassed, handoffVerified,
                 reconnectReadAllowed, reconnectSucceeded, phase, jobState,
                 outputsVerified, hostFallbackUsed>>

Stutter == UNCHANGED vars

Next ==
  \/ PlanBuildDenied
  \/ PlanBuildOK
  \/ WorkspaceAdvances
  \/ CancelBuildPlanned
  \/ StartBuildStale
  \/ StartBuildNonStaleError
  \/ StartBuildOK
  \/ ForgePassStarts
  \/ ForgeJobCompletes
  \/ ForgeJobFails
  \/ WorkerLost
  \/ CancelBuildRun
  \/ VerifyOutputsOK
  \/ VerifyBoardEnterAssembly
  \/ VerifyOutputsFailed
  \/ VerifyHandoffOK
  \/ VerifyHandoffFailed
  \/ CancelDuringAssembly
  \/ ReconnectInspect
  \/ ReconnectWatchSucceeded
  \/ PromoteArtifact
  \/ Stutter

Spec == Init /\ [][Next]_vars

\* Invariants enforced by OSBuildService.
NoReadOnlyOrCrossSpaceMutation ==
  (phase \in {"planned", "running", "verifying", "assembling", "succeeded", "canceled"})
    => (callerAllowed /\ callerWriter)

NoHostPathAllowed ==
  hostPathInput => (phase \notin {"planned", "running", "verifying", "assembling", "succeeded"})

NoUnapprovedDeviceOrHostFallback ==
  (phase \in {"running", "verifying", "assembling", "succeeded"})
    => (pinsValid /\ deviceApproved /\ hasConsent /\ childSpaceCreated /\ ~hostFallbackUsed)

NoStaleOrSubstitutedStart ==
  (phase \in {"running", "verifying", "assembling", "succeeded"})
    => (planRev > 0 /\ planDigestMatches)

NoFalseSuccess ==
  (phase = "succeeded") <=> outputsVerified

NoParentWriteBeforePromotion ==
  (parentWrites > 0) => promoted

NoUnverifiedOrUnauthorizedPromotion ==
  promoted => (phase = "succeeded" /\ outputsVerified /\ graphAuditPassed /\ (~requiresHandoff \/ handoffVerified) /\ hasPromoteGrant /\ callerAllowed /\ callerWriter /\ reconnectParentMatches)

TerminalDisposesWorkerPreservingOutputs ==
  (phase \in TerminalPhases) =>
    (~childWorkerActive /\ ((planRev > 0) => childSpaceCreated))

NoStartAfterCancel ==
  (phase = "canceled") => started

NoCrossSpaceReconnectAccess ==
  (reconnectReadAllowed \/ reconnectSucceeded \/ promoted) => (callerAllowed /\ reconnectParentMatches)

NoStartErrorPlannedDeadlock ==
  started => (phase # "planned")

NoUnauditedOrIncompleteHandoffSuccess ==
  (phase = "succeeded" \/ reconnectSucceeded \/ promoted) =>
    (outputsVerified /\ graphAuditPassed /\ (~requiresHandoff \/ handoffVerified))

=============================================================================

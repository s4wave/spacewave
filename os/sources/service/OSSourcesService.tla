---- MODULE OSSourcesService ----
EXTENDS Naturals, FiniteSets

(*
  OSSourcesService models the Space-scoped lifecycle of independent base_root
  and kernel provider selection, preserved board ownership and drafts,
  authorized child-Space Forge Bubblewrap staging on a dedicated per-handoff
  ControllerBus, immediate child worker disposal on every terminal phase, and
  gated read-only child-Space reconnect promotion into the parent Space.

  Safety invariants:
    1. NoUnauthorizedMutation: workspace provider updates, child-Space staging,
       and parent-Space promotion occur only with authenticated writer authority.
    2. BoardAdapterPreserved: board adapter ownership always stays on a
       board-capable provider (never root-only), and provider switches preserve
       board layers/edits, retain prior drafts, and log uncarried settings.
    3. NoUnverifiedOrUnsandboxedStage: staging runs only with verified Space
       pins, cryptographic trust (releaseAuthorized = FALSE), approved bwrap
       Device, DevicePolicy consent, guarded dedicated toolroot, and isolated
       disposable child Space.
    4. NoParentWriteBeforeVerifiedPromote: parent Space handoff objects are
       written only after terminal assembled + verified handoff AND explicit
       pre-authorized promote target check.
    5. NoStaleAssembledHandoff: an assembled handoff always matches the frozen
       workspace revision checked at staging start (drift yields stale).
    6. NoLeakedChildWorker: a live child Forge Worker and per-handoff bus exist
       only while staging is active (never leaked after assembled/failed/
       incompatible/denied/stale) and always run on an isolated per-handoff bus.
    7. ReconnectChildBoundToParent: promotion reads the persisted child Space
       only after live worker disposal and only when the child Space ID is not
       the parent Space and belongs strictly to this parent Space.
*)

CONSTANTS
    Providers,      \* e.g. {"skiffos", "debian", "arch"}
    BoardProviders, \* subset capable of board adapter ownership
    MaxRev          \* bounded workspace draft_revision

VARIABLES
    wsRev,                \* 1..MaxRev current saved workspace draft_revision
    boardAdapter,         \* element of Providers
    baseRootProv,         \* element of Providers
    kernelProv,           \* element of Providers
    boardEditsIntact,     \* BOOLEAN
    preservedDrafts,      \* subset of Providers whose outgoing draft was kept
    uncarriedLogged,      \* BOOLEAN
    callerIsWriter,       \* BOOLEAN (non-deterministic request authority)
    inputsPinned,         \* BOOLEAN (Space World pins verified, no host path)
    trustVerified,        \* BOOLEAN (signatures/digests verified)
    releaseAuthorized,    \* BOOLEAN (must remain FALSE for source verification)
    sandboxReady,         \* BOOLEAN (approved bwrap Device + consent + toolroot)
    childSpaceIsolated,   \* BOOLEAN
    childWorkerActive,    \* BOOLEAN (live per-handoff Worker + runBus mounted)
    workerBusIsolated,    \* BOOLEAN (dedicated cbc.NewCoreBus, never shared host bus)
    stagedRev,            \* 0..MaxRev
    phase,                \* "idle" | "staging" | "assembled" | "failed" | "incompatible" | "denied" | "stale"
    verified,             \* BOOLEAN
    promoteAuthorized,    \* BOOLEAN
    reconnectTargetValid, \* BOOLEAN (child_space_id != parent /\ owned by parent)
    parentPromoted,       \* BOOLEAN
    lastActorWriter       \* BOOLEAN

vars == <<
    wsRev, boardAdapter, baseRootProv, kernelProv, boardEditsIntact,
    preservedDrafts, uncarriedLogged, callerIsWriter, inputsPinned,
    trustVerified, releaseAuthorized, sandboxReady, childSpaceIsolated,
    childWorkerActive, workerBusIsolated, stagedRev, phase, verified,
    promoteAuthorized, reconnectTargetValid, parentPromoted, lastActorWriter
>>

TypeOK ==
    /\ wsRev \in 1..MaxRev
    /\ boardAdapter \in Providers
    /\ baseRootProv \in Providers
    /\ kernelProv \in Providers
    /\ boardEditsIntact \in BOOLEAN
    /\ preservedDrafts \subseteq Providers
    /\ uncarriedLogged \in BOOLEAN
    /\ callerIsWriter \in BOOLEAN
    /\ inputsPinned \in BOOLEAN
    /\ trustVerified \in BOOLEAN
    /\ releaseAuthorized \in BOOLEAN
    /\ sandboxReady \in BOOLEAN
    /\ childSpaceIsolated \in BOOLEAN
    /\ childWorkerActive \in BOOLEAN
    /\ workerBusIsolated \in BOOLEAN
    /\ stagedRev \in 0..MaxRev
    /\ phase \in {"idle", "staging", "assembled", "failed", "incompatible", "denied", "stale"}
    /\ verified \in BOOLEAN
    /\ promoteAuthorized \in BOOLEAN
    /\ reconnectTargetValid \in BOOLEAN
    /\ parentPromoted \in BOOLEAN
    /\ lastActorWriter \in BOOLEAN

Init ==
    /\ wsRev = 1
    /\ boardAdapter \in BoardProviders
    /\ baseRootProv = boardAdapter
    /\ kernelProv = boardAdapter
    /\ boardEditsIntact = TRUE
    /\ preservedDrafts = {}
    /\ uncarriedLogged = TRUE
    /\ callerIsWriter \in BOOLEAN
    /\ inputsPinned = FALSE
    /\ trustVerified = FALSE
    /\ releaseAuthorized = FALSE
    /\ sandboxReady = FALSE
    /\ childSpaceIsolated = FALSE
    /\ childWorkerActive = FALSE
    /\ workerBusIsolated = FALSE
    /\ stagedRev = 0
    /\ phase = "idle"
    /\ verified = FALSE
    /\ promoteAuthorized = FALSE
    /\ reconnectTargetValid = TRUE
    /\ parentPromoted = FALSE
    /\ lastActorWriter = TRUE

\* PreviewProviderChange is strictly read-only: verifies pins/trust without mutating workspace or parent Space.
PreviewChange(isWriter) ==
    /\ phase = "idle"
    /\ callerIsWriter' = isWriter
    /\ UNCHANGED <<
        wsRev, boardAdapter, baseRootProv, kernelProv, boardEditsIntact,
        preservedDrafts, uncarriedLogged, inputsPinned, trustVerified,
        releaseAuthorized, sandboxReady, childSpaceIsolated,
        childWorkerActive, workerBusIsolated, stagedRev, phase, verified,
        promoteAuthorized, reconnectTargetValid, parentPromoted, lastActorWriter
       >>

\* ApplyProviderSelection switches base_root or kernel with writer authority,
\* verified pins, preserved board edits, preserved prior draft, and explicit uncarried settings.
ApplyBaseRootSwitch(nextProv, nextBoard, isWriter, pinned) ==
    /\ phase = "idle"
    /\ wsRev < MaxRev
    /\ isWriter
    /\ pinned
    /\ nextProv \in Providers
    /\ nextProv # baseRootProv
    /\ nextBoard \in BoardProviders
    /\ wsRev' = wsRev + 1
    /\ boardAdapter' = nextBoard
    /\ baseRootProv' = nextProv
    /\ boardEditsIntact' = TRUE
    /\ preservedDrafts' = preservedDrafts \cup {baseRootProv}
    /\ uncarriedLogged' = TRUE
    /\ callerIsWriter' = isWriter
    /\ lastActorWriter' = isWriter
    /\ UNCHANGED <<
        kernelProv, inputsPinned, trustVerified, releaseAuthorized,
        sandboxReady, childSpaceIsolated, childWorkerActive,
        workerBusIsolated, stagedRev, phase, verified, promoteAuthorized,
        reconnectTargetValid, parentPromoted
       >>

ApplyKernelSwitch(nextProv, isWriter, pinned) ==
    /\ phase = "idle"
    /\ wsRev < MaxRev
    /\ isWriter
    /\ pinned
    /\ nextProv \in Providers
    /\ nextProv # kernelProv
    /\ wsRev' = wsRev + 1
    /\ kernelProv' = nextProv
    /\ boardEditsIntact' = TRUE
    /\ preservedDrafts' = preservedDrafts \cup {kernelProv}
    /\ uncarriedLogged' = TRUE
    /\ callerIsWriter' = isWriter
    /\ lastActorWriter' = isWriter
    /\ UNCHANGED <<
        boardAdapter, baseRootProv, inputsPinned, trustVerified,
        releaseAuthorized, sandboxReady, childSpaceIsolated,
        childWorkerActive, workerBusIsolated, stagedRev, phase, verified,
        promoteAuthorized, reconnectTargetValid, parentPromoted
       >>

\* StartStage enters child-Space Forge Bubblewrap staging on a dedicated per-handoff
\* bus only when writer, pinned Space inputs, cryptographic trust, and approved bwrap
\* sandbox all pass.
StartStage(expectedRev, isWriter, pinned, trusted, sboxOk, allowPromote) ==
    /\ phase = "idle"
    /\ expectedRev \in 1..MaxRev
    /\ isWriter
    /\ expectedRev = wsRev
    /\ pinned
    /\ trusted
    /\ sboxOk
    /\ callerIsWriter' = isWriter
    /\ lastActorWriter' = isWriter
    /\ inputsPinned' = TRUE
    /\ trustVerified' = TRUE
    /\ releaseAuthorized' = FALSE
    /\ sandboxReady' = TRUE
    /\ childSpaceIsolated' = TRUE
    /\ childWorkerActive' = TRUE
    /\ workerBusIsolated' = TRUE
    /\ stagedRev' = wsRev
    /\ phase' = "staging"
    /\ verified' = FALSE
    /\ promoteAuthorized' = allowPromote
    /\ UNCHANGED <<
        wsRev, boardAdapter, baseRootProv, kernelProv, boardEditsIntact,
        preservedDrafts, uncarriedLogged, reconnectTargetValid, parentPromoted
       >>

\* Refuse unauthorized, unapproved-device, or stale stage requests fail-closed.
RefuseStage(expectedRev, isWriter, sboxOk) ==
    /\ phase = "idle"
    /\ expectedRev \in 1..MaxRev
    /\ (~isWriter \/ ~sboxOk \/ expectedRev # wsRev)
    /\ phase' = IF (~isWriter \/ ~sboxOk) THEN "denied" ELSE "stale"
    /\ verified' = FALSE
    /\ UNCHANGED <<
        wsRev, boardAdapter, baseRootProv, kernelProv, boardEditsIntact,
        preservedDrafts, uncarriedLogged, callerIsWriter, inputsPinned,
        trustVerified, releaseAuthorized, sandboxReady, childSpaceIsolated,
        childWorkerActive, workerBusIsolated, stagedRev, promoteAuthorized,
        reconnectTargetValid, parentPromoted, lastActorWriter
       >>

\* CompleteStage transitions a staging run to assembled (when compat passes),
\* incompatible, or failed, and immediately disposes the live child worker and runBus.
CompleteStage(compatOk, stageOk) ==
    /\ phase = "staging"
    /\ inputsPinned
    /\ trustVerified
    /\ sandboxReady
    /\ childSpaceIsolated
    /\ childWorkerActive
    /\ IF stageOk /\ compatOk THEN
           /\ phase' = "assembled"
           /\ verified' = TRUE
           /\ childWorkerActive' = FALSE
       ELSE IF ~stageOk THEN
           /\ phase' = "failed"
           /\ verified' = FALSE
           /\ childWorkerActive' = FALSE
       ELSE
           /\ phase' = "incompatible"
           /\ verified' = FALSE
           /\ childWorkerActive' = FALSE
    /\ UNCHANGED <<
        wsRev, boardAdapter, baseRootProv, kernelProv, boardEditsIntact,
        preservedDrafts, uncarriedLogged, callerIsWriter, inputsPinned,
        trustVerified, releaseAuthorized, sandboxReady, childSpaceIsolated,
        workerBusIsolated, stagedRev, promoteAuthorized,
        reconnectTargetValid, parentPromoted, lastActorWriter
       >>

\* PromoteHandoff reopens the persisted child Space read-only after worker disposal
\* and copies verified immutable UnixFS outputs to parent Space only when writer-
\* authorized, assembled + verified, target key pre-authorized, and child_space_id
\* is strictly bound to this parent Space (never targeting parent or foreign Space).
PromoteHandoff(isWriter, targetIsParent, targetBelongsToParent) ==
    /\ phase = "assembled"
    /\ verified
    /\ ~childWorkerActive
    /\ isWriter
    /\ promoteAuthorized
    /\ ~targetIsParent
    /\ targetBelongsToParent
    /\ ~parentPromoted
    /\ reconnectTargetValid' = (~targetIsParent /\ targetBelongsToParent)
    /\ parentPromoted' = TRUE
    /\ callerIsWriter' = isWriter
    /\ lastActorWriter' = isWriter
    /\ UNCHANGED <<
        wsRev, boardAdapter, baseRootProv, kernelProv, boardEditsIntact,
        preservedDrafts, uncarriedLogged, inputsPinned, trustVerified,
        releaseAuthorized, sandboxReady, childSpaceIsolated,
        childWorkerActive, workerBusIsolated, stagedRev, phase, verified,
        promoteAuthorized
       >>

TerminalStutter ==
    /\ phase \in {"assembled", "failed", "incompatible", "denied", "stale"}
    /\ UNCHANGED vars

Next ==
    \/ \E w \in BOOLEAN : PreviewChange(w)
    \/ \E p \in Providers, b \in BoardProviders, w \in BOOLEAN, pin \in BOOLEAN :
         ApplyBaseRootSwitch(p, b, w, pin)
    \/ \E p \in Providers, w \in BOOLEAN, pin \in BOOLEAN :
         ApplyKernelSwitch(p, w, pin)
    \/ \E r \in 1..MaxRev, w \in BOOLEAN, pin \in BOOLEAN, tr \in BOOLEAN, sb \in BOOLEAN, ap \in BOOLEAN :
         StartStage(r, w, pin, tr, sb, ap)
    \/ \E r \in 1..MaxRev, w \in BOOLEAN, sb \in BOOLEAN :
         RefuseStage(r, w, sb)
    \/ \E c \in BOOLEAN, s \in BOOLEAN :
         CompleteStage(c, s)
    \/ \E w \in BOOLEAN, tp \in BOOLEAN, own \in BOOLEAN :
         PromoteHandoff(w, tp, own)
    \/ TerminalStutter

Spec == Init /\ [][Next]_vars

\* Invariants.

NoUnauthorizedMutation ==
    lastActorWriter

BoardAdapterPreserved ==
    /\ boardAdapter \in BoardProviders
    /\ boardEditsIntact
    /\ uncarriedLogged

NoUnverifiedOrUnsandboxedStage ==
    (phase \in {"staging", "assembled"}) =>
        /\ inputsPinned
        /\ trustVerified
        /\ ~releaseAuthorized
        /\ sandboxReady
        /\ childSpaceIsolated

NoParentWriteBeforeVerifiedPromote ==
    parentPromoted =>
        /\ phase = "assembled"
        /\ verified
        /\ promoteAuthorized

NoStaleAssembledHandoff ==
    (phase = "assembled") => (stagedRev = wsRev /\ verified)

NoLeakedChildWorker ==
    /\ (phase # "staging") => ~childWorkerActive
    /\ childWorkerActive => (phase = "staging" /\ workerBusIsolated)

ReconnectChildBoundToParent ==
    parentPromoted =>
        /\ ~childWorkerActive
        /\ reconnectTargetValid

====

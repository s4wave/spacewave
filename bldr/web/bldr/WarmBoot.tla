---- MODULE WarmBoot ----
\* Warm-cache browser boot reconciliation between a ServiceWorker-persisted
\* Pinned Boot Snapshot (Track A: cached UI shell) and the booting GoScript
\* runtime worker (Track B: local Volume open and Manifest root selection).
\*
\* Invariant: runtime streams never attach to a document whose mounted UI
\* modules came from a different manifest root than the active runtime root.

Generations == {"g1", "g2"}
Roots == {"r1", "r2"}
Phases == {
  "ColdBoot",
  "WarmOptimisticShell",
  "ReconcilingRoots",
  "WarmAttached",
  "GenerationMismatch"
}

VARIABLES
  snapshotGen,  \* "none" or generation ID stored in the Pinned Boot Snapshot
  snapshotRoot, \* "none" or pinned manifest root in the Pinned Boot Snapshot
  runtimeGen,   \* promoted generation ID active in the ServiceWorker
  runtimeRoot,  \* manifest root selected by the booting GoScript runtime
  phase,        \* current WarmBoot state machine phase
  uiRoot,       \* "none" or manifest root whose UI modules loaded in Track A
  streamsRoot   \* "none" or manifest root attached to live runtime streams

vars == <<snapshotGen, snapshotRoot, runtimeGen, runtimeRoot, phase, uiRoot, streamsRoot>>

Init ==
  /\ snapshotGen \in {"none"} \cup Generations
  /\ snapshotRoot \in IF snapshotGen = "none" THEN {"none"} ELSE Roots
  /\ runtimeGen \in Generations
  /\ runtimeRoot \in Roots
  /\ phase = "ColdBoot"
  /\ uiRoot = "none"
  /\ streamsRoot = "none"

\* Navigate starts a boot. When the ServiceWorker holds a Pinned Boot Snapshot
\* for the promoted generation, Track A mounts pinned cached UI immediately in
\* parallel with Track B. Otherwise it stays in ColdBoot.
Navigate ==
  /\ phase \in {"ColdBoot", "WarmAttached", "GenerationMismatch"}
  /\ IF snapshotGen = runtimeGen /\ snapshotRoot # "none"
     THEN /\ phase' = "WarmOptimisticShell"
          /\ uiRoot' = snapshotRoot
          /\ streamsRoot' = "none"
     ELSE /\ phase' = "ColdBoot"
          /\ uiRoot' = "none"
          /\ streamsRoot' = "none"
  /\ UNCHANGED <<snapshotGen, snapshotRoot, runtimeGen, runtimeRoot>>

\* ColdComplete finishes a cold runtime-first boot and persists the Pinned Boot
\* Snapshot for the next warm navigation.
ColdComplete ==
  /\ phase = "ColdBoot"
  /\ snapshotGen' = runtimeGen
  /\ snapshotRoot' = runtimeRoot
  /\ uiRoot' = runtimeRoot
  /\ streamsRoot' = runtimeRoot
  /\ phase' = "WarmAttached"
  /\ UNCHANGED <<runtimeGen, runtimeRoot>>

\* RuntimeStartsReconciling marks Track B ready to compare its selected root
\* against the optimistic UI root passed in initWebRuntime.
RuntimeStartsReconciling ==
  /\ phase = "WarmOptimisticShell"
  /\ phase' = "ReconcilingRoots"
  /\ UNCHANGED <<snapshotGen, snapshotRoot, runtimeGen, runtimeRoot, uiRoot, streamsRoot>>

\* ReconcileMatch attaches runtime streams directly when Track B's selected
\* root matches Track A's mounted UI root.
ReconcileMatch ==
  /\ phase = "ReconcilingRoots"
  /\ uiRoot = runtimeRoot
  /\ streamsRoot' = runtimeRoot
  /\ phase' = "WarmAttached"
  /\ UNCHANGED <<snapshotGen, snapshotRoot, runtimeGen, runtimeRoot, uiRoot>>

\* ReconcileMismatch refuses to attach streams when Track B selected a newer
\* root, atomically updates the Pinned Boot Snapshot, and signals one clean
\* reload.
ReconcileMismatch ==
  /\ phase = "ReconcilingRoots"
  /\ uiRoot # runtimeRoot
  /\ snapshotGen' = runtimeGen
  /\ snapshotRoot' = runtimeRoot
  /\ streamsRoot' = "none"
  /\ phase' = "GenerationMismatch"
  /\ UNCHANGED <<runtimeGen, runtimeRoot, uiRoot>>

\* PromoteNewRelease models a release or manifest root advancing between
\* navigations (never mid-stream without a fresh navigation).
PromoteNewRelease ==
  /\ phase \in {"ColdBoot", "WarmAttached", "GenerationMismatch"}
  /\ \E g \in Generations, r \in Roots :
       /\ runtimeGen' = g
       /\ runtimeRoot' = r
  /\ phase' = "ColdBoot"
  /\ uiRoot' = "none"
  /\ streamsRoot' = "none"
  /\ UNCHANGED <<snapshotGen, snapshotRoot>>

Next ==
  \/ Navigate
  \/ ColdComplete
  \/ RuntimeStartsReconciling
  \/ ReconcileMatch
  \/ ReconcileMismatch
  \/ PromoteNewRelease

TypeOK ==
  /\ snapshotGen \in {"none"} \cup Generations
  /\ snapshotRoot \in {"none"} \cup Roots
  /\ runtimeGen \in Generations
  /\ runtimeRoot \in Roots
  /\ phase \in Phases
  /\ uiRoot \in {"none"} \cup Roots
  /\ streamsRoot \in {"none"} \cup Roots

\* Safety: live streams never attach when Track A's UI root differs from Track B.
NoMixedRoots ==
  streamsRoot # "none" => (uiRoot = streamsRoot /\ streamsRoot = runtimeRoot)

\* Safety: WarmAttached always has aligned UI and runtime roots.
WarmAttachedMatchesRuntime ==
  phase = "WarmAttached" => (uiRoot = runtimeRoot /\ streamsRoot = runtimeRoot)

\* Safety: a detected mismatch never leaves runtime streams attached.
MismatchBlocksStreams ==
  phase = "GenerationMismatch" => streamsRoot = "none"
====

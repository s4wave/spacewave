--------------------------- MODULE PreparedSwap ---------------------------
EXTENDS FiniteSets, Naturals

CONSTANTS Generations

VARIABLES
  active,
  candidate,
  candState,
  visible

vars == <<active, candidate, candState, visible>>

TypeOK ==
  /\ active \in Generations \cup {0}
  /\ candidate \in Generations \cup {0}
  /\ candState \in {"idle", "starting", "prepared", "discarded"}
  /\ visible \subseteq Generations

Init ==
  /\ active = 1
  /\ candidate = 0
  /\ candState = "idle"
  /\ visible = {1}

\* Start a candidate generation beside the active worker.
StartCandidate(g) ==
  /\ candidate = 0
  /\ candState = "idle"
  /\ g \in Generations
  /\ g /= active
  /\ candidate' = g
  /\ candState' = "starting"
  /\ UNCHANGED <<active, visible>>

\* Candidate completes startup and holds its hidden registration scope.
CandidatePrepared ==
  /\ candidate /= 0
  /\ candState = "starting"
  /\ candState' = "prepared"
  /\ UNCHANGED <<active, candidate, visible>>

\* Candidate fails startup or is superseded before activation: discard without
\* touching the active generation or visible registrations.
DiscardCandidate ==
  /\ candidate /= 0
  /\ candState \in {"starting", "prepared"}
  /\ candState' = "discarded"
  /\ UNCHANGED <<active, candidate, visible>>

\* Clean up a discarded candidate slot.
CleanupDiscarded ==
  /\ candState = "discarded"
  /\ candidate' = 0
  /\ candState' = "idle"
  /\ UNCHANGED <<active, visible>>

\* Atomic activation: switch visible registrations and family RPC alias from
\* active to candidate in one step, then release the old generation.
ActivateCandidate ==
  /\ candidate /= 0
  /\ candState = "prepared"
  /\ active' = candidate
  /\ visible' = {candidate}
  /\ candidate' = 0
  /\ candState' = "idle"

Next ==
  \/ \E g \in Generations : StartCandidate(g)
  \/ CandidatePrepared
  \/ DiscardCandidate
  \/ CleanupDiscarded
  \/ ActivateCandidate

Spec == Init /\ [][Next]_vars

\* Two generations never serve together.
SingleVisibleGeneration == Cardinality(visible) <= 1

\* Active generation always serves continuously through prepared swaps.
ContinuousService == visible = {active} /\ active /= 0

\* A discarded candidate is never visible.
DiscardedNeverVisible ==
  (candState = "discarded") => ~(candidate \in visible)

=============================================================================

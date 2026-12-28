----------------------- MODULE PreparedRevisionResume -----------------------
EXTENDS Naturals, FiniteSets

(* Models a second caller preparing a candidate Flowgraph revision without
   mutating the active running selection, resuming against an exact reviewed
   revision or reporting it unavailable, racing two editors on the live graph,
   and retrying the same caller selection after a post-selection interruption
   without creating a second activation.

   Safety properties checked:
   - PrepareDoesNotChangeSelection: preparing or withdrawing a staged revision
     never alters the live revision or the run's pinned revision/selection.
   - ExactReviewedRevisionOnly: resuming with an exact target revision never
     silently pins a newer live revision, and resuming against an unavailable
     or withdrawn prepared revision never mutates the run.
   - EditorRaceNoSilentOverwrite: concurrent live edits with expected_revision
     commit at most one winner per base revision.
   - OneActivationPerAcceptedAssignment: retrying an interrupted selection
     keeps at most one activation and one extra-visit grant per accepted
     assignment. *)

CONSTANTS MaxLiveRev

PreparedIDs == {"p1", "p2"}
SelectionIDs == {"sel1"}

VARIABLES
  liveRev,              \* current live Flowgraph revision (1..MaxLiveRev)
  editor1Base,          \* base revision Editor 1 read before racing
  editor2Base,          \* base revision Editor 2 read before racing
  editor1Committed,     \* whether Editor 1 committed its live edit
  editor2Committed,     \* whether Editor 2 committed its live edit
  preparedState,        \* [PreparedIDs -> {"absent", "ready", "withdrawn"}]
  preparedBase,         \* [PreparedIDs -> 0..MaxLiveRev]
  runPhase,             \* "paused", "running", or "complete"
  runPinnedRev,         \* Flowgraph revision pinned by the run
  runSelectedPrepared,  \* "" or element of PreparedIDs
  acceptedSelections,   \* subset of SelectionIDs durably recorded on the run
  acceptedPrepared,     \* [SelectionIDs -> {"", "p1", "p2"}]
  acceptedTargetRev,    \* [SelectionIDs -> 0..MaxLiveRev]
  activations,          \* total activations created for the assignment Step
  extraVisitsGranted,   \* total extra-visit grants applied for the selection
  interruptedAfterSel,  \* TRUE after caller interrupted post-commit
  retriedAfterInterrupt \* TRUE after caller retried the same selection

vars == <<liveRev, editor1Base, editor2Base, editor1Committed, editor2Committed,
          preparedState, preparedBase, runPhase, runPinnedRev,
          runSelectedPrepared, acceptedSelections, acceptedPrepared,
          acceptedTargetRev, activations, extraVisitsGranted,
          interruptedAfterSel, retriedAfterInterrupt>>

Init ==
  /\ liveRev = 1
  /\ editor1Base = 1
  /\ editor2Base = 1
  /\ editor1Committed = FALSE
  /\ editor2Committed = FALSE
  /\ preparedState = [p \in PreparedIDs |-> "absent"]
  /\ preparedBase = [p \in PreparedIDs |-> 0]
  /\ runPhase = "paused"
  /\ runPinnedRev = 1
  /\ runSelectedPrepared = ""
  /\ acceptedSelections = {}
  /\ acceptedPrepared = [s \in SelectionIDs |-> ""]
  /\ acceptedTargetRev = [s \in SelectionIDs |-> 0]
  /\ activations = 0
  /\ extraVisitsGranted = 0
  /\ interruptedAfterSel = FALSE
  /\ retriedAfterInterrupt = FALSE

\* Editor 1 attempts a live edit guarded by expected_revision = editor1Base.
Editor1Commit ==
  /\ ~editor1Committed
  /\ liveRev < MaxLiveRev
  /\ editor1Base = liveRev
  /\ liveRev' = liveRev + 1
  /\ editor1Committed' = TRUE
  /\ UNCHANGED <<editor1Base, editor2Base, editor2Committed, preparedState,
                 preparedBase, runPhase, runPinnedRev, runSelectedPrepared,
                 acceptedSelections, acceptedPrepared, acceptedTargetRev,
                 activations, extraVisitsGranted, interruptedAfterSel,
                 retriedAfterInterrupt>>

\* Editor 2 attempts a live edit guarded by expected_revision = editor2Base.
\* When Editor 1 already advanced liveRev, Editor 2 sees a stale error and
\* must not silently overwrite Editor 1.
Editor2Commit ==
  /\ ~editor2Committed
  /\ liveRev < MaxLiveRev
  /\ editor2Base = liveRev
  /\ liveRev' = liveRev + 1
  /\ editor2Committed' = TRUE
  /\ UNCHANGED <<editor1Base, editor2Base, editor1Committed, preparedState,
                 preparedBase, runPhase, runPinnedRev, runSelectedPrepared,
                 acceptedSelections, acceptedPrepared, acceptedTargetRev,
                 activations, extraVisitsGranted, interruptedAfterSel,
                 retriedAfterInterrupt>>

\* Second caller prepares a candidate revision without touching liveRev or the run.
PrepareRevision(p) ==
  /\ preparedState[p] = "absent"
  /\ preparedState' = [preparedState EXCEPT ![p] = "ready"]
  /\ preparedBase' = [preparedBase EXCEPT ![p] = liveRev]
  /\ UNCHANGED <<liveRev, editor1Base, editor2Base, editor1Committed,
                 editor2Committed, runPhase, runPinnedRev, runSelectedPrepared,
                 acceptedSelections, acceptedPrepared, acceptedTargetRev,
                 activations, extraVisitsGranted, interruptedAfterSel,
                 retriedAfterInterrupt>>

\* Author withdraws a pending prepared revision before selection.
WithdrawPrepared(p) ==
  /\ preparedState[p] = "ready"
  /\ runSelectedPrepared # p
  /\ preparedState' = [preparedState EXCEPT ![p] = "withdrawn"]
  /\ UNCHANGED <<liveRev, editor1Base, editor2Base, editor1Committed,
                 editor2Committed, preparedBase, runPhase, runPinnedRev,
                 runSelectedPrepared, acceptedSelections, acceptedPrepared,
                 acceptedTargetRev, activations, extraVisitsGranted,
                 interruptedAfterSel, retriedAfterInterrupt>>

\* Caller resumes against an exact live revision targetRev. Refused if liveRev # targetRev.
ResumeExactLive(targetRev, sel) ==
  /\ targetRev \in 1..MaxLiveRev
  /\ sel \notin acceptedSelections
  /\ runPhase = "paused"
  /\ targetRev = liveRev
  /\ runPhase' = "running"
  /\ runPinnedRev' = liveRev
  /\ runSelectedPrepared' = ""
  /\ acceptedSelections' = acceptedSelections \cup {sel}
  /\ acceptedPrepared' = [acceptedPrepared EXCEPT ![sel] = ""]
  /\ acceptedTargetRev' = [acceptedTargetRev EXCEPT ![sel] = targetRev]
  /\ activations' = activations + 1
  /\ extraVisitsGranted' = extraVisitsGranted + 1
  /\ UNCHANGED <<liveRev, editor1Base, editor2Base, editor1Committed,
                 editor2Committed, preparedState, preparedBase,
                 interruptedAfterSel, retriedAfterInterrupt>>

\* Caller resumes against an exact prepared revision p with idempotent selection sel.
\* Refused if p is absent or withdrawn.
ResumePrepared(p, sel) ==
  /\ sel \notin acceptedSelections
  /\ runPhase = "paused"
  /\ preparedState[p] = "ready"
  /\ runPhase' = "running"
  /\ runPinnedRev' = preparedBase[p]
  /\ runSelectedPrepared' = p
  /\ acceptedSelections' = acceptedSelections \cup {sel}
  /\ acceptedPrepared' = [acceptedPrepared EXCEPT ![sel] = p]
  /\ acceptedTargetRev' = [acceptedTargetRev EXCEPT ![sel] = preparedBase[p]]
  /\ activations' = activations + 1
  /\ extraVisitsGranted' = extraVisitsGranted + 1
  /\ UNCHANGED <<liveRev, editor1Base, editor2Base, editor1Committed,
                 editor2Committed, preparedState, preparedBase,
                 interruptedAfterSel, retriedAfterInterrupt>>

\* Caller is interrupted after selection committed on the run.
InterruptCaller ==
  /\ acceptedSelections # {}
  /\ ~interruptedAfterSel
  /\ interruptedAfterSel' = TRUE
  /\ UNCHANGED <<liveRev, editor1Base, editor2Base, editor1Committed,
                 editor2Committed, preparedState, preparedBase, runPhase,
                 runPinnedRev, runSelectedPrepared, acceptedSelections,
                 acceptedPrepared, acceptedTargetRev, activations,
                 extraVisitsGranted, retriedAfterInterrupt>>

\* Caller retries the exact same selection after interruption: idempotent no-op.
RetrySelection(sel) ==
  /\ interruptedAfterSel
  /\ sel \in acceptedSelections
  /\ ~retriedAfterInterrupt
  /\ retriedAfterInterrupt' = TRUE
  /\ UNCHANGED <<liveRev, editor1Base, editor2Base, editor1Committed,
                 editor2Committed, preparedState, preparedBase, runPhase,
                 runPinnedRev, runSelectedPrepared, acceptedSelections,
                 acceptedPrepared, acceptedTargetRev, activations,
                 extraVisitsGranted, interruptedAfterSel>>

\* Running activation settles the run to complete.
CompleteRun ==
  /\ runPhase = "running"
  /\ runPhase' = "complete"
  /\ UNCHANGED <<liveRev, editor1Base, editor2Base, editor1Committed,
                 editor2Committed, preparedState, preparedBase,
                 runPinnedRev, runSelectedPrepared, acceptedSelections,
                 acceptedPrepared, acceptedTargetRev, activations,
                 extraVisitsGranted, interruptedAfterSel,
                 retriedAfterInterrupt>>

\* Stutter once the run has settled and all pending retries finished.
Settled ==
  /\ runPhase = "complete"
  /\ UNCHANGED vars

Next ==
  \/ Editor1Commit
  \/ Editor2Commit
  \/ \E p \in PreparedIDs : PrepareRevision(p)
  \/ \E p \in PreparedIDs : WithdrawPrepared(p)
  \/ \E r \in 1..MaxLiveRev, s \in SelectionIDs : ResumeExactLive(r, s)
  \/ \E p \in PreparedIDs, s \in SelectionIDs : ResumePrepared(p, s)
  \/ InterruptCaller
  \/ \E s \in SelectionIDs : RetrySelection(s)
  \/ CompleteRun
  \/ Settled

Spec == Init /\ [][Next]_vars

\* Preparing or withdrawing never mutates live or active run selection.
PrepareDoesNotChangeSelection ==
  /\ (acceptedSelections = {}) => (runPhase = "paused" /\ runPinnedRev = 1 /\ runSelectedPrepared = "")
  /\ (acceptedSelections # {}) => (\E s \in acceptedSelections : runSelectedPrepared = acceptedPrepared[s])

\* Exact reviewed revision check: never silently runs a mismatched live revision
\* or a withdrawn/absent prepared revision.
ExactReviewedRevisionOnly ==
  /\ (runSelectedPrepared # "") => (preparedState[runSelectedPrepared] = "ready")
  /\ (runSelectedPrepared = "" /\ acceptedSelections # {}) =>
       (\E s \in acceptedSelections : runPinnedRev = acceptedTargetRev[s])

\* Two editors starting from the same base revision cannot both commit blindly.
EditorRaceNoSilentOverwrite ==
  ~(editor1Committed /\ editor2Committed)

\* Retrying an interrupted selection keeps strictly one activation and one
\* extra-visit grant per accepted assignment.
OneActivationPerAcceptedAssignment ==
  /\ activations = Cardinality(acceptedSelections)
  /\ extraVisitsGranted = Cardinality(acceptedSelections)
=============================================================================

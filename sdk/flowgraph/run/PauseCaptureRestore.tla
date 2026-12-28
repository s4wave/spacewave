------------------------- MODULE PauseCaptureRestore -------------------------
EXTENDS Naturals, FiniteSets

(* Models FlowgraphRun pause with safe points surviving restart (Iteration 4),
   per-capture reuse vs new capture with dependent staleness (Iteration 5),
   and restoring an earlier graph revision as a new revision (Iteration 6).

   Safety properties checked:
   - NoStartWhilePaused: no new Step starts while the run is paused.
   - SafePointAccurate: safePointReached holds only when zero Steps are in flight.
   - ReusePreservesOrigin: reusing a capture keeps its original time and source.
   - NewCaptureStalesDependent: taking a new capture marks its dependent stale
     until the dependent recomputes, and never marks unrelated dependents stale.
   - HistoryAppendOnly: restore appends a new revision and preserves both old
     and later revisions in history.
   - RestorePreservesPinnedAndEffects: restore keeps existing runs pinned and
     never repeats an effect without explicit approval. *)

CONSTANTS MaxRev

Captures == {"c1", "c2"}
Dependents == {"d1", "d2"}

VARIABLES
  phase,              \* "running" or "paused"
  pauseMode,          \* "none", "finish", or "cancel"
  safePointReached,   \* TRUE once no activation remains in flight while paused
  inFlight,           \* subset of Dependents currently running
  waiting,            \* subset of Dependents waiting to start
  captureTime,        \* [Captures -> 1..2]
  captureSource,      \* [Captures -> {"s1", "s2"}]
  captureReused,      \* subset of Captures explicitly reused on resume
  stale,              \* subset of Dependents marked stale by a new capture
  graphRev,           \* latest authored revision of the Flowgraph
  history,            \* retained revisions in the changelog
  pinnedRev,          \* revision pinned by an existing run
  effectCalls,        \* total invocations of effectful dependent "d2"
  approvedEffect,     \* explicit APPROVE_RERUN grants for "d2"
  restarted,          \* whether a controller restart occurred
  startedWhilePaused  \* latched TRUE if a Step starts while paused

vars == <<phase, pauseMode, safePointReached, inFlight, waiting,
          captureTime, captureSource, captureReused, stale,
          graphRev, history, pinnedRev, effectCalls, approvedEffect,
          restarted, startedWhilePaused>>

Init ==
  /\ phase = "running"
  /\ pauseMode = "none"
  /\ safePointReached = FALSE
  /\ inFlight = {"d1"}
  /\ waiting = {}
  /\ captureTime = [c \in Captures |-> 1]
  /\ captureSource = [c \in Captures |-> IF c = "c1" THEN "s1" ELSE "s2"]
  /\ captureReused = {}
  /\ stale = {}
  /\ graphRev = 2
  /\ history = {1, 2}
  /\ pinnedRev = 1
  /\ effectCalls = 1
  /\ approvedEffect = 0
  /\ restarted = FALSE
  /\ startedWhilePaused = FALSE

\* PauseFinish pauses the run and lets in-flight Steps finish without starting new ones.
PauseFinish ==
  /\ phase = "running"
  /\ phase' = "paused"
  /\ pauseMode' = "finish"
  /\ safePointReached' = (inFlight = {})
  /\ UNCHANGED <<inFlight, waiting, captureTime, captureSource, captureReused,
                 stale, graphRev, history, pinnedRev, effectCalls,
                 approvedEffect, restarted, startedWhilePaused>>

\* PauseCancel cancels in-flight Steps immediately, requeuing them as waiting.
PauseCancel ==
  /\ phase = "running"
  /\ phase' = "paused"
  /\ pauseMode' = "cancel"
  /\ inFlight' = {}
  /\ waiting' = waiting \cup inFlight
  /\ safePointReached' = TRUE
  /\ UNCHANGED <<captureTime, captureSource, captureReused, stale,
                 graphRev, history, pinnedRev, effectCalls, approvedEffect,
                 restarted, startedWhilePaused>>

\* FinishInFlight completes an already-running activation and updates safePointReached.
FinishInFlight(s) ==
  /\ s \in inFlight
  /\ LET rem == inFlight \ {s}
     IN /\ inFlight' = rem
        /\ stale' = stale \ {s}
        /\ safePointReached' = IF phase = "paused" THEN (rem = {}) ELSE FALSE
  /\ UNCHANGED <<phase, pauseMode, waiting, captureTime, captureSource,
                 captureReused, graphRev, history, pinnedRev, effectCalls,
                 approvedEffect, restarted, startedWhilePaused>>

\* StartWaiting starts a waiting Step only while running (never while paused).
StartWaiting(s) ==
  /\ s \in waiting
  /\ phase = "running"
  /\ waiting' = waiting \ {s}
  /\ inFlight' = inFlight \cup {s}
  /\ startedWhilePaused' = (startedWhilePaused \/ phase = "paused")
  /\ UNCHANGED <<phase, pauseMode, safePointReached, captureTime, captureSource,
                 captureReused, stale, graphRev, history, pinnedRev,
                 effectCalls, approvedEffect, restarted>>

\* ControllerRestart models a daemon/controller restart: durable state survives intact.
ControllerRestart ==
  /\ ~restarted
  /\ restarted' = TRUE
  /\ UNCHANGED <<phase, pauseMode, safePointReached, inFlight, waiting,
                 captureTime, captureSource, captureReused, stale,
                 graphRev, history, pinnedRev, effectCalls, approvedEffect,
                 startedWhilePaused>>

\* ResumeWithCaptures resumes from a reached safe point with per-capture choices.
ResumeWithCaptures(c1Choice, c2Choice, approveD2) ==
  /\ phase = "paused"
  /\ safePointReached
  /\ c1Choice \in {"reuse", "new"}
  /\ c2Choice \in {"reuse", "new"}
  /\ approveD2 \in BOOLEAN
  /\ (c1Choice # "new" \/ captureTime["c1"] < 2)
  /\ (c2Choice # "new" \/ captureTime["c2"] < 2)
  \* Taking a new c2 marks effectful dependent d2 stale/rerun, requiring approval.
  /\ (c2Choice # "new" \/ approveD2)
  /\ LET newC1 == (c1Choice = "new")
         newC2 == (c2Choice = "new")
         addedStale == (IF newC1 THEN {"d1"} ELSE {}) \cup (IF newC2 THEN {"d2"} ELSE {})
         reusedNow == (IF ~newC1 /\ captureTime["c1"] = 1 THEN {"c1"} ELSE {})
                      \cup (IF ~newC2 /\ captureTime["c2"] = 1 THEN {"c2"} ELSE {})
     IN /\ phase' = "running"
        /\ pauseMode' = "none"
        /\ safePointReached' = FALSE
        /\ captureTime' = [c \in Captures |->
             IF (c = "c1" /\ newC1) \/ (c = "c2" /\ newC2) THEN 2 ELSE captureTime[c]]
        /\ captureReused' = (captureReused \ ((IF newC1 THEN {"c1"} ELSE {}) \cup (IF newC2 THEN {"c2"} ELSE {}))) \cup reusedNow
        /\ stale' = stale \cup addedStale
        /\ inFlight' = inFlight \cup addedStale
        /\ waiting' = waiting \ addedStale
        /\ approvedEffect' = IF newC2 /\ approveD2 THEN approvedEffect + 1 ELSE approvedEffect
        /\ effectCalls' = IF newC2 THEN effectCalls + 1 ELSE effectCalls
  /\ UNCHANGED <<captureSource, graphRev, history, pinnedRev, restarted, startedWhilePaused>>

\* RestoreEarlier restores revision 1 as a new revision without repeating effects.
RestoreEarlier ==
  /\ graphRev < MaxRev
  /\ 1 \in history
  /\ graphRev' = graphRev + 1
  /\ history' = history \cup {graphRev + 1}
  /\ UNCHANGED <<phase, pauseMode, safePointReached, inFlight, waiting,
                 captureTime, captureSource, captureReused, stale,
                 pinnedRev, effectCalls, approvedEffect, restarted,
                 startedWhilePaused>>

Next ==
  \/ PauseFinish
  \/ PauseCancel
  \/ \E s \in Dependents : FinishInFlight(s)
  \/ \E s \in Dependents : StartWaiting(s)
  \/ ControllerRestart
  \/ \E c1 \in {"reuse", "new"}, c2 \in {"reuse", "new"}, a \in BOOLEAN :
       ResumeWithCaptures(c1, c2, a)
  \/ RestoreEarlier

Spec == Init /\ [][Next]_vars

\* No new Step starts while the run is paused.
NoStartWhilePaused == ~startedWhilePaused

\* Safe point is reported reached only when zero activations remain in flight.
SafePointAccurate == (phase = "paused" /\ safePointReached) => (inFlight = {})

\* Reusing a capture preserves its original capture time and source.
ReusePreservesOrigin ==
  /\ ("c1" \in captureReused) => (captureTime["c1"] = 1 /\ captureSource["c1"] = "s1")
  /\ ("c2" \in captureReused) => (captureTime["c2"] = 1 /\ captureSource["c2"] = "s2")

\* A new capture marks its dependent stale while recomputing and leaves the
\* other capture's reused dependent clean.
NewCaptureStalesDependent ==
  /\ (captureTime["c1"] = 2 /\ "d1" \in inFlight) => ("d1" \in stale)
  /\ (captureTime["c2"] = 2 /\ "d2" \in inFlight) => ("d2" \in stale)
  /\ ("c1" \in captureReused) => ("d1" \notin stale)
  /\ ("c2" \in captureReused) => ("d2" \notin stale)

\* Restoring an earlier revision appends to history and preserves earlier revisions.
HistoryAppendOnly ==
  /\ {1, 2} \subseteq history
  /\ graphRev \in history

\* Existing runs stay pinned and no effect repeats without explicit approval.
RestorePreservesPinnedAndEffects ==
  /\ pinnedRev = 1
  /\ effectCalls <= 1 + approvedEffect
=============================================================================

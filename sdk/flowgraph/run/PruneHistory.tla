--------------------------- MODULE PruneHistory ---------------------------
EXTENDS Naturals, FiniteSets
CONSTANTS MaxSeq, Retain, PruneEnabled
VARIABLES nextSeq, visits, taskState, allocated, reused, retired,
          hasKeypair, extRef, pinnedByArrivals, childPinned, activeActs, scanCand,
          settled
vars == <<nextSeq, visits, taskState, allocated, reused, retired,
          hasKeypair, extRef, pinnedByArrivals, childPinned, activeActs, scanCand, settled>>

(* Models standing FlowgraphRun Forge Task pruning (prune-history.go) running
   concurrently with advance (activate/route), RepinStandingRun/ResumeRun
   dropping Visits, worker completion/retirement drain, and external graph
   references (such as Forge cached-task edges).

   Abstraction and bounds:
   - Task sequence numbers range over 1..MaxSeq. Legacy tasks 1 and 2 start
     already complete and retired with nextSeq = 0, modeling an upgraded
     standing run whose NextActivationSeq has not yet been seeded.
   - ScanRead computes an unlocked candidate set into scanCand so concurrent
     Activate, Route, AddExtRef, and RepinDropVisits can interleave before
     PruneCommit re-checks every guard inside the write transaction.
   - settled is the last Task the run names for one modeled Step, or 0. The
     Step may start quiet, with its last Task older than those of other Steps.
   - BumpWatermark models the first write transaction that persists
     NextActivationSeq above all existing Tasks before any deletion commits. *)

Seqs == 1..MaxSeq
Existing == {s \in Seqs : taskState[s] \in {"running", "complete"}}
MaxOf(S) == IF S = {} THEN 0 ELSE CHOOSE m \in S : \A x \in S : m >= x
Max2(a, b) == IF a >= b THEN a ELSE b
Max3(a, b, c) == Max2(Max2(a, b), c)

\* A task s is outside the newest Retain existing tasks when at least Retain
\* existing tasks have a strictly larger sequence number than s.
OutsideRetain(s) == Cardinality({t \in Existing : t > s}) >= Retain

Init == /\ nextSeq = 0
        /\ visits = 2
        /\ taskState = [s \in Seqs |-> IF s \in {1, 2} THEN "complete" ELSE "absent"]
        /\ allocated = {1, 2}
        /\ reused = FALSE
        /\ retired = [s \in Seqs |-> s \in {1, 2}]
        /\ hasKeypair = [s \in Seqs |-> FALSE]
        /\ extRef = [s \in Seqs |-> FALSE]
        /\ pinnedByArrivals = {}
        /\ childPinned = {}
        /\ activeActs = {}
        /\ scanCand = {}
        /\ settled \in {0, 1}

\* newTaskName starts at max(nextSeq, visits, 1) and picks the first sequence
\* whose object does not currently exist in World ("absent" or "pruned").
Activate ==
  LET start == Max3(nextSeq, visits, 1)
      free == {s \in Seqs : s >= start /\ taskState[s] \notin {"running", "complete"}}
  IN /\ free # {}
     /\ LET s == CHOOSE x \in free : \A y \in free : x <= y
        IN /\ taskState' = [taskState EXCEPT ![s] = "running"]
           /\ nextSeq' = Max2(nextSeq, s + 1)
           /\ visits' = IF visits < MaxSeq THEN visits + 1 ELSE visits
           /\ activeActs' = activeActs \cup {s}
           /\ hasKeypair' = [hasKeypair EXCEPT ![s] = TRUE]
           /\ retired' = [retired EXCEPT ![s] = FALSE]
           /\ allocated' = allocated \cup {s}
           /\ reused' = (reused \/ (s \in allocated))
           /\ UNCHANGED <<extRef, pinnedByArrivals, childPinned, scanCand, settled>>

\* A worker finishes a running Task.
WorkerFinish(s) ==
  /\ taskState[s] = "running"
  /\ taskState' = [taskState EXCEPT ![s] = "complete"]
  /\ UNCHANGED <<nextSeq, visits, allocated, reused, retired, hasKeypair, extRef, pinnedByArrivals, childPinned, activeActs, scanCand, settled>>

\* runner.route retires the completed activation, removes it from activeActs,
\* and either delivers its output to a downstream arrival or finishes cleanly.
\* The run then names s as the last Task when s belongs to the modeled Step.
Route(s, delivers) ==
  /\ s \in activeActs
  /\ taskState[s] = "complete"
  /\ activeActs' = activeActs \ {s}
  /\ retired' = [retired EXCEPT ![s] = TRUE]
  /\ pinnedByArrivals' = IF delivers THEN pinnedByArrivals \cup {s} ELSE pinnedByArrivals
  /\ settled' \in {settled, s}
  /\ UNCHANGED <<nextSeq, visits, taskState, allocated, reused, hasKeypair, extRef, childPinned, scanCand>>

\* A downstream Step finishes consuming a queued arrival referencing Task s.
ConsumeArrival(s) ==
  /\ s \in pinnedByArrivals
  /\ pinnedByArrivals' = pinnedByArrivals \ {s}
  /\ UNCHANGED <<nextSeq, visits, taskState, allocated, reused, retired, hasKeypair, extRef, childPinned, activeActs, scanCand, settled>>

\* StartChildRun links an unsettled dynamic child run referencing Task s.
StartChildPin(s) ==
  /\ taskState[s] = "complete"
  /\ s \notin childPinned
  /\ childPinned' = childPinned \cup {s}
  /\ UNCHANGED <<nextSeq, visits, taskState, allocated, reused, retired, hasKeypair, extRef, pinnedByArrivals, activeActs, scanCand, settled>>

\* deliverParentCallback settles the dynamic child run and drops PredActiveChildRun.
DeliverChildPin(s) ==
  /\ s \in childPinned
  /\ childPinned' = childPinned \ {s}
  /\ UNCHANGED <<nextSeq, visits, taskState, allocated, reused, retired, hasKeypair, extRef, pinnedByArrivals, activeActs, scanCand, settled>>

\* ReconcileRetiredObject clears worker keypair demand once complete and retired.
WorkerDrain(s) ==
  /\ taskState[s] = "complete"
  /\ retired[s]
  /\ hasKeypair[s]
  /\ hasKeypair' = [hasKeypair EXCEPT ![s] = FALSE]
  /\ UNCHANGED <<nextSeq, visits, taskState, allocated, reused, retired, extRef, pinnedByArrivals, childPinned, activeActs, scanCand, settled>>

\* ReactivateTask restores worker keypair demand on an existing retired Task.
Reactivate(s) ==
  /\ taskState[s] = "complete"
  /\ retired[s]
  /\ ~hasKeypair[s]
  /\ hasKeypair' = [hasKeypair EXCEPT ![s] = TRUE]
  /\ UNCHANGED <<nextSeq, visits, taskState, allocated, reused, retired, extRef, pinnedByArrivals, childPinned, activeActs, scanCand, settled>>

\* RepinStandingRun forgets the last Task of a Step the graph removed.
RepinDropSettled ==
  /\ settled # 0
  /\ settled' = 0
  /\ UNCHANGED <<nextSeq, visits, taskState, allocated, reused, retired, hasKeypair, extRef, pinnedByArrivals, childPinned, activeActs, scanCand>>

\* RepinStandingRun or ResumeRun drops Visits counters.
RepinDropVisits ==
  /\ visits > 0
  /\ visits' = 0
  /\ UNCHANGED <<nextSeq, taskState, allocated, reused, retired, hasKeypair, extRef, pinnedByArrivals, childPinned, activeActs, scanCand, settled>>

\* Another Task or external object links to an existing Task (e.g. cached result).
AddExtRef(s) ==
  /\ taskState[s] \in {"running", "complete"}
  /\ ~extRef[s]
  /\ extRef' = [extRef EXCEPT ![s] = TRUE]
  /\ UNCHANGED <<nextSeq, visits, taskState, allocated, reused, retired, hasKeypair, pinnedByArrivals, childPinned, activeActs, scanCand, settled>>

\* A downstream arrival references an existing complete Task (e.g. requeued input).
AddArrivalPin(s) ==
  /\ taskState[s] = "complete"
  /\ s \notin pinnedByArrivals
  /\ pinnedByArrivals' = pinnedByArrivals \cup {s}
  /\ UNCHANGED <<nextSeq, visits, taskState, allocated, reused, retired, hasKeypair, extRef, childPinned, activeActs, scanCand, settled>>

\* Pruner phase 1: persist NextActivationSeq above every existing Task before deleting.
BumpWatermark ==
  /\ PruneEnabled
  /\ Existing # {}
  /\ nextSeq <= MaxOf(Existing)
  /\ nextSeq' = MaxOf(Existing) + 1
  /\ UNCHANGED <<visits, taskState, allocated, reused, retired, hasKeypair, extRef, pinnedByArrivals, childPinned, activeActs, scanCand, settled>>

\* Pruner unlocked read snapshot gathers candidate Tasks into scanCand.
ScanRead ==
  /\ PruneEnabled
  /\ LET cands == {s \in Existing :
                     /\ taskState[s] = "complete"
                     /\ retired[s]
                     /\ ~hasKeypair[s]
                     /\ ~extRef[s]
                     /\ s \notin activeActs
                     /\ s \notin pinnedByArrivals
                     /\ s \notin childPinned
                     /\ s # settled
                     /\ OutsideRetain(s)}
     IN /\ cands # {}
        /\ scanCand' = scanCand \cup cands
        /\ UNCHANGED <<nextSeq, visits, taskState, allocated, reused, retired, hasKeypair, extRef, pinnedByArrivals, childPinned, activeActs, settled>>

\* Pruner write transaction re-checks every guard under the writer lock before deleting s.
PruneCommit(s) ==
  /\ PruneEnabled
  /\ s \in scanCand
  /\ s < nextSeq
  /\ taskState[s] = "complete"
  /\ retired[s]
  /\ ~hasKeypair[s]
  /\ ~extRef[s]
  /\ s \notin activeActs
  /\ s \notin pinnedByArrivals
  /\ s \notin childPinned
  /\ s # settled
  /\ OutsideRetain(s)
  /\ taskState' = [taskState EXCEPT ![s] = "pruned"]
  /\ scanCand' = scanCand \ {s}
  /\ UNCHANGED <<nextSeq, visits, allocated, reused, retired, hasKeypair, extRef, pinnedByArrivals, childPinned, activeActs, settled>>

Next == \/ Activate
        \/ RepinDropVisits
        \/ RepinDropSettled
        \/ BumpWatermark
        \/ ScanRead
        \/ \E s \in Seqs : \/ WorkerFinish(s)
                           \/ \E d \in BOOLEAN : Route(s, d)
                           \/ ConsumeArrival(s)
                           \/ StartChildPin(s)
                           \/ DeliverChildPin(s)
                           \/ WorkerDrain(s)
                           \/ Reactivate(s)
                           \/ AddExtRef(s)
                           \/ AddArrivalPin(s)
                           \/ PruneCommit(s)

Spec == Init /\ [][Next]_vars

\* No previously allocated Task sequence ID is ever reused after pruning.
NoKeyReuse == ~reused
\* No active activation's Task is ever pruned.
NoPruneActive == \A s \in activeActs : taskState[s] # "pruned"
\* No Task referenced by a queued arrival, live input, or composite child is ever pruned.
NoPrunePinned == \A s \in pinnedByArrivals : taskState[s] # "pruned"
\* No Task referenced by an unsettled dynamic StartChildRun child is ever pruned.
NoPruneChildPinned == \A s \in childPinned : taskState[s] # "pruned"
\* The Task the run names as a Step's last one is never pruned.
NoPruneSettled == settled # 0 => taskState[settled] # "pruned"
\* Every pruned Task was already retired and drained of worker keypair demand.
NoPruneLiveWorker == \A s \in Seqs : taskState[s] = "pruned" => (retired[s] /\ ~hasKeypair[s])
\* No Task referenced by an external graph quad is ever pruned.
NoPruneExternalRef == \A s \in Seqs : extRef[s] => taskState[s] # "pruned"
\* When the runtime switch is off, nothing is ever pruned.
NoPruneWhenDisabled == ~PruneEnabled => \A s \in Seqs : taskState[s] # "pruned"
\* Pruning always preserves at least Retain existing Tasks whenever any Task was pruned.
RetainPreserved == (\E s \in Seqs : taskState[s] = "pruned") => Cardinality(Existing) >= Retain
=============================================================================

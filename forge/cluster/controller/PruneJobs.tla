----------------------------- MODULE PruneJobs -----------------------------
EXTENDS Naturals, FiniteSets
CONSTANTS Jobs, Retain, PruneEnabled
VARIABLES jobState, active, failed, extOwned, reactive, oldEnough, scanCand
vars == <<jobState, active, failed, extOwned, reactive, oldEnough, scanCand>>

(* Models Cluster-level completed Forge Job pruning (prune-jobs.go) running
   concurrently with Job reopening, failure completion, external ownership
   edges, reactive Tasks, and minimum-age aging.

   Abstraction and bounds:
   - Jobs are ordered by integer creation index in Jobs = 1..MaxJob.
   - ScanRead evaluates candidates outside the World writer lock into scanCand;
     concurrent Reopen, AddExtOwner, or MarkReactive steps can interleave
     before PruneCommit re-checks every guard inside the write transaction.
   - PruneEnabled models the SPACEWAVE_FORGE_PRUNE_COMPLETED_JOBS runtime switch. *)

Existing == {j \in Jobs : jobState[j] # "pruned"}
Completed == {j \in Jobs : jobState[j] = "complete"}
OutsideRetain(j) == Cardinality({k \in Completed : k > j}) >= Retain

Eligible(j) ==
  /\ jobState[j] = "complete"
  /\ ~active[j]
  /\ ~failed[j]
  /\ ~extOwned[j]
  /\ ~reactive[j]
  /\ oldEnough[j]
  /\ OutsideRetain(j)

Init ==
  /\ jobState = [j \in Jobs |-> "running"]
  /\ active = [j \in Jobs |-> TRUE]
  /\ failed = [j \in Jobs |-> FALSE]
  /\ extOwned = [j \in Jobs |-> FALSE]
  /\ reactive = [j \in Jobs |-> FALSE]
  /\ oldEnough = [j \in Jobs |-> FALSE]
  /\ scanCand = {}

\* A running Job completes (either succeeding or failing) and deactivates.
Complete(j, isFail) ==
  /\ jobState[j] = "running"
  /\ jobState' = [jobState EXCEPT ![j] = "complete"]
  /\ active' = [active EXCEPT ![j] = FALSE]
  /\ failed' = [failed EXCEPT ![j] = isFail]
  /\ UNCHANGED <<extOwned, reactive, oldEnough, scanCand>>

\* A completed Job ages past MinAge.
AgeOut(j) ==
  /\ jobState[j] = "complete"
  /\ ~oldEnough[j]
  /\ oldEnough' = [oldEnough EXCEPT ![j] = TRUE]
  /\ UNCHANGED <<jobState, active, failed, extOwned, reactive, scanCand>>

\* A writer reopens a completed Job (for example LinkTask or StartJob).
Reopen(j) ==
  /\ jobState[j] = "complete"
  /\ jobState' = [jobState EXCEPT ![j] = "running"]
  /\ active' = [active EXCEPT ![j] = TRUE]
  /\ failed' = [failed EXCEPT ![j] = FALSE]
  /\ oldEnough' = [oldEnough EXCEPT ![j] = FALSE]
  /\ UNCHANGED <<extOwned, reactive, scanCand>>

\* An external owner or graph reference pins an existing Job.
AddExtOwner(j) ==
  /\ jobState[j] # "pruned"
  /\ ~extOwned[j]
  /\ extOwned' = [extOwned EXCEPT ![j] = TRUE]
  /\ UNCHANGED <<jobState, active, failed, reactive, oldEnough, scanCand>>

\* A Job acquires a reactive (WatchChanges) Task.
MarkReactive(j) ==
  /\ jobState[j] # "pruned"
  /\ ~reactive[j]
  /\ reactive' = [reactive EXCEPT ![j] = TRUE]
  /\ UNCHANGED <<jobState, active, failed, extOwned, oldEnough, scanCand>>

\* Unlocked scan collects eligible candidates into scanCand.
ScanRead ==
  /\ PruneEnabled
  /\ scanCand' = {j \in Jobs : Eligible(j)}
  /\ UNCHANGED <<jobState, active, failed, extOwned, reactive, oldEnough>>

\* Write transaction re-checks every guard under the writer lock before pruning.
PruneCommit(j) ==
  /\ PruneEnabled
  /\ j \in scanCand
  /\ Eligible(j)
  /\ jobState' = [jobState EXCEPT ![j] = "pruned"]
  /\ scanCand' = scanCand \ {j}
  /\ UNCHANGED <<active, failed, extOwned, reactive, oldEnough>>

Next ==
  \/ ScanRead
  \/ UNCHANGED vars
  \/ \E j \in Jobs :
       \/ Complete(j, FALSE) \/ Complete(j, TRUE)
       \/ AgeOut(j) \/ Reopen(j)
       \/ AddExtOwner(j) \/ MarkReactive(j)
       \/ PruneCommit(j)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ jobState \in [Jobs -> {"running", "complete", "pruned"}]
  /\ scanCand \subseteq Jobs

\* Disabled runtime switch never prunes any Job.
DisabledNeverPrunes == ~PruneEnabled => \A j \in Jobs : jobState[j] # "pruned"

\* Failed, externally owned, reactive, active, or young Jobs are never pruned.
SafetyNoUnsafePrune ==
  \A j \in Jobs :
    jobState[j] = "pruned" => (~active[j] /\ ~failed[j] /\ ~extOwned[j] /\ ~reactive[j] /\ oldEnough[j])

\* Once any Job is pruned, at least Retain Jobs remain unpruned in the Cluster.
RetainTailPreserved ==
  (\E j \in Jobs : jobState[j] = "pruned") => Cardinality(Existing) >= Retain
=============================================================================

----------------------------- MODULE StagedCommit ------------------------------
EXTENDS FiniteSets
(* Models single-commit staged World transactions over Engine's bounded
   PendingStore, Volume overflow stages, SetRoots adoption, and publishedHead's
   lazy base-head pinning.

   1. Opening a stage holds the published head in memory without writing a
      PinBucketRoot commit. If a concurrent writer replaces the head while the
      stage is open, publishedHead pins it before the collector grace expires.
   2. Small staged object writes stay in Engine's PendingStore (zero s4db
      commits). Writes exceeding the bound spill to an inner Volume stage,
      which holds them durably until adopted or released.
   3. EngineTx.Commit gathers kept PendingStore blocks into candidate.Entries
      and lands them with the World root swap in one atomic SetRoots commit.
   4. Releasing an unadopted stage drops its PendingStore and Volume stage
      holds with zero leaked holds; crashing wipes volatile memory while
      keeping every committed block durable. *)

Blocks == {"b1", "b2"}

VARIABLES stage, baseHead, pending, volStage, durable, committed

vars == <<stage, baseHead, pending, volStage, durable, committed>>

Init ==
    /\ stage = "closed"
    /\ baseHead = "current"
    /\ pending = {}
    /\ volStage = {}
    /\ durable = {}
    /\ committed = {}

OpenStage ==
    /\ stage = "closed"
    /\ baseHead = "current"
    /\ stage' = "open"
    /\ UNCHANGED <<baseHead, pending, volStage, durable, committed>>

(* Keep a staged block in Engine's in-memory PendingStore (0 s4db commits). *)
PutPending(b) ==
    /\ stage = "open"
    /\ b \notin pending
    /\ b \notin volStage
    /\ pending' = pending \cup {b}
    /\ UNCHANGED <<stage, baseHead, volStage, durable, committed>>

(* Spill a staged block past the PendingStore bound into the Volume stage. *)
PutOverflow(b) ==
    /\ stage = "open"
    /\ b \notin volStage
    /\ volStage' = volStage \cup {b}
    /\ durable' = durable \cup {b}
    /\ pending' = pending \ {b}
    /\ UNCHANGED <<stage, baseHead, committed>>

(* Another writer moves the World head; baseHead enters the collector grace window. *)
ReplaceHead ==
    /\ baseHead = "current"
    /\ baseHead' = "replaced_grace"
    /\ UNCHANGED <<stage, pending, volStage, durable, committed>>

(* publishedHead's delayed pin fires before the grace window expires. *)
PinReplacedHead ==
    /\ stage = "open"
    /\ baseHead = "replaced_grace"
    /\ baseHead' = "pinned"
    /\ UNCHANGED <<stage, pending, volStage, durable, committed>>

(* EngineTx.Commit adopts all staged blocks (PendingStore + overflow) in one
   atomic SetRoots commit, then marks the landed PendingStore blocks stored. *)
AdoptInSetRoots ==
    /\ stage = "open"
    /\ (pending \cup volStage) # {}
    /\ durable' = durable \cup pending
    /\ committed' = committed \cup pending \cup volStage
    /\ pending' = {}
    /\ UNCHANGED <<stage, baseHead, volStage>>

(* Release ends the stage and drops both in-memory and Volume stage holds. *)
ReleaseStage ==
    /\ stage = "open"
    /\ stage' = "released"
    /\ pending' = {}
    /\ volStage' = {}
    /\ UNCHANGED <<baseHead, durable, committed>>

(* Collector sweeps unreferenced durable blocks and unpinned replaced heads
   after the stage has released. *)
GCSweep ==
    /\ durable' = durable \ (durable \ (committed \cup volStage))
    /\ baseHead' = IF stage # "open" /\ baseHead \in {"replaced_grace", "pinned"}
                   THEN "collected"
                   ELSE baseHead
    /\ UNCHANGED <<stage, pending, volStage, committed>>

(* Process crash drops volatile PendingStore and open stage handles; durable
   blocks and committed roots survive. *)
CrashAndReopen ==
    /\ stage' = "released"
    /\ pending' = {}
    /\ volStage' = {}
    /\ baseHead' = IF baseHead = "pinned" THEN "replaced_grace" ELSE baseHead
    /\ UNCHANGED <<durable, committed>>

Done ==
    /\ stage = "released"
    /\ UNCHANGED vars

Next ==
    \/ OpenStage
    \/ \E b \in Blocks : PutPending(b)
    \/ \E b \in Blocks : PutOverflow(b)
    \/ ReplaceHead
    \/ PinReplacedHead
    \/ AdoptInSetRoots
    \/ ReleaseStage
    \/ GCSweep
    \/ CrashAndReopen
    \/ Done

Spec == Init /\ [][Next]_vars

(* Every block reachable from a committed World root is durable in s4db. *)
NoDanglingCommittedRoot == committed \subseteq durable

(* Every overflowed block held by the Volume stage is durable in s4db. *)
NoUnheldOverflow == volStage \subseteq durable

(* A stage's base head is never collected while the stage is open. *)
BaseHeadProtectedWhileStaged == stage = "open" => baseHead # "collected"

(* Releasing a stage leaves no dangling PendingStore or Volume stage holds. *)
AbandonedStageNoLeak == stage = "released" => pending = {} /\ volStage = {}

================================================================================

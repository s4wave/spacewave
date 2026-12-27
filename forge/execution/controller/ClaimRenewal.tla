---------------------------- MODULE ClaimRenewal ----------------------------
\* A claimWorker commits the claim renewals of one Worker's Executions in shared
\* batches, while another Worker reclaims the claims that expire. Each World
\* transaction is one step, since the World orders writes. A lease fences its run
\* Skew before the last expiry it knows committed, and leaves a batch it no longer
\* waits for. A crash stops every run and drops the batch, before or after its
\* commit. The clock is shared: Skew stands for the clock difference and drain
\* time that forge_execution.ClaimClockSkew allows. The reclaim spread is the
\* free choice of when an expired claim is admitted, and WF bounds it.
EXTENDS Naturals, FiniteSets
CONSTANTS Execs, Lease, Skew, Slots, MaxTime
VARIABLES clock, alive, run, fence, want, batch, committed, expiry, epoch, slots, crashedAt
vars == <<clock, alive, run, fence, want, batch, committed, expiry, epoch, slots, crashedAt>>

None == 0
Max(a, b) == IF a > b THEN a ELSE b

\* want[e] is the expiry the lease of e waits for, or None.
Init == /\ clock = 1 /\ alive = TRUE /\ crashedAt = None
        /\ run = [e \in Execs |-> TRUE]
        /\ expiry = [e \in Execs |-> 1 + Lease]
        /\ fence = [e \in Execs |-> 1 + Lease - Skew]
        /\ want = [e \in Execs |-> None]
        /\ batch = {} /\ committed = FALSE
        /\ epoch = [e \in Execs |-> 1] /\ slots = {}

\* Time passes only while no run is at its fence: the fence cancels it first.
Tick == /\ clock < MaxTime /\ \A e \in Execs : run[e] => clock < fence[e]
        /\ clock' = clock + 1
        /\ UNCHANGED <<alive, run, fence, want, batch, committed, expiry, epoch, slots, crashedAt>>

\* fenceAtDeadline ends the run and its lease leaves any batch.
Fence(e) == /\ run[e] /\ clock >= fence[e]
            /\ run' = [run EXCEPT ![e] = FALSE] /\ want' = [want EXCEPT ![e] = None]
            /\ UNCHANGED <<clock, alive, fence, batch, committed, expiry, epoch, slots, crashedAt>>

\* claimWorker.renew queues a renewal requested now.
Queue(e) == /\ run[e] /\ clock < fence[e] /\ want[e] = None
            /\ clock + Lease > expiry[e]
            /\ want' = [want EXCEPT ![e] = clock + Lease]
            /\ UNCHANGED <<clock, alive, run, fence, batch, committed, expiry, epoch, slots, crashedAt>>

\* takePending starts the only batch.
Take == /\ alive /\ batch = {} /\ \E e \in Execs : want[e] # None
        /\ batch' = {e \in Execs : want[e] # None} /\ committed' = FALSE
        /\ UNCHANGED <<clock, alive, run, fence, want, expiry, epoch, slots, crashedAt>>

\* commitBatch extends every lease that still waits and whose claim is current.
Renews(e) == e \in batch /\ want[e] # None /\ epoch[e] = 1
Commit == /\ batch # {} /\ ~committed /\ committed' = TRUE
          /\ expiry' = [e \in Execs |-> IF Renews(e) THEN Max(expiry[e], want[e]) ELSE expiry[e]]
          /\ UNCHANGED <<clock, alive, run, fence, want, batch, epoch, slots, crashedAt>>

\* A lease moves its fence only once its renewal committed.
Answer(e) == /\ e \in batch /\ committed
             /\ batch' = batch \ {e}
             /\ fence' = [fence EXCEPT ![e] = IF run[e] /\ want[e] # None THEN want[e] - Skew ELSE @]
             /\ want' = [want EXCEPT ![e] = None]
             /\ UNCHANGED <<clock, alive, run, committed, expiry, epoch, slots, crashedAt>>

\* renewBatch sets aside a renewal that breaks the transaction.
SetAside(e) == /\ e \in batch /\ ~committed
               /\ batch' = batch \ {e} /\ want' = [want EXCEPT ![e] = None]
               /\ UNCHANGED <<clock, alive, run, fence, committed, expiry, epoch, slots, crashedAt>>

\* The Worker process dies.
Crash == /\ alive /\ alive' = FALSE /\ crashedAt' = clock
         /\ run' = [e \in Execs |-> FALSE] /\ want' = [e \in Execs |-> None] /\ batch' = {}
         /\ UNCHANGED <<clock, fence, committed, expiry, epoch, slots>>

\* reclaimExpiredClaim takes a slot after the expiry it observed, and leaves it
\* when a renewal changed the claim.
Admit(e) == /\ clock >= expiry[e] /\ epoch[e] = 1 /\ e \notin slots
            /\ Cardinality(slots) < Slots /\ slots' = slots \cup {e}
            /\ UNCHANGED <<clock, alive, run, fence, want, batch, committed, expiry, epoch, crashedAt>>
Reclaim(e) == /\ e \in slots /\ slots' = slots \ {e}
              /\ epoch' = [epoch EXCEPT ![e] = IF clock >= expiry[e] THEN 2 ELSE @]
              /\ UNCHANGED <<clock, alive, run, fence, want, batch, committed, expiry, crashedAt>>

Next == \/ Tick \/ Take \/ Commit \/ Crash
        \/ \E e \in Execs : Fence(e) \/ Queue(e) \/ Answer(e) \/ SetAside(e) \/ Admit(e) \/ Reclaim(e)
Spec == Init /\ [][Next]_vars
FairSpec == /\ Spec /\ WF_vars(Tick)
            /\ \A e \in Execs : WF_vars(Fence(e)) /\ SF_vars(Admit(e)) /\ WF_vars(Reclaim(e))

TypeOK == /\ clock \in 1..MaxTime /\ batch \subseteq Execs /\ slots \subseteq Execs
          /\ epoch \in [Execs -> 1..2] /\ expiry \in [Execs -> 1..(MaxTime + Lease)]

\* A reclaimed Execution never still runs under the claim it replaced.
NoOverlap == \A e \in Execs : epoch[e] = 2 => ~run[e]
\* A run never trusts an expiry that did not commit.
FenceCommitted == \A e \in Execs : run[e] => fence[e] + Skew <= expiry[e]
\* A crashed Worker's claims all expire within one lease of the crash.
CrashExpiry == crashedAt # None => \A e \in Execs : epoch[e] = 1 => expiry[e] <= crashedAt + Lease
\* Reclaims never exceed their slots.
Bounded == Cardinality(slots) <= Slots
\* A crashed Worker's claims are all reclaimed, unless the bounded clock ends.
CrashRecovers == (crashedAt # None /\ crashedAt + Lease <= MaxTime) ~> (\A e \in Execs : epoch[e] = 2)
=============================================================================

----------------------------- MODULE ActiveJob -----------------------------
\* The Cluster tracks a Job only while it has an active link. Each World write
\* is one step, since the Authority orders writes and rebases a stale one onto
\* the head it commits on. Writers that give a Job work activate it in the same
\* write: ClusterAssignJob, ClusterStartJob, forge_job.LinkTask (flowgraph advance, ForgeTaskCreate,
\* GLaDOS turn admission and checkpoints, whose session reopen is the same
\* write) and a Task leaving COMPLETE (TxUpdateInputs, TxRetry). CompleteJob and
\* Settle deactivate it after checking every Task in their own write. The
\* tracker decides from a stale snapshot; the ops recheck current state.
EXTENDS Naturals, FiniteSets
CONSTANTS Tasks, MaxRestarts
VARIABLES assigned, linked, done, claimed, jstate, canceled, active, tracker,
          view, restarts
vars == <<assigned, linked, done, claimed, jstate, canceled, active, tracker,
          view, restarts>>

States == {"pending", "running", "complete"}
AllDone(l, d) == \A t \in l : d[t]
Work == assigned /\ ~canceled /\ (jstate # "complete" \/ ~AllDone(linked, done))
Snapshot == [js |-> jstate, l |-> linked, d |-> done, c |-> claimed,
             a |-> active, x |-> canceled]

Init == /\ assigned = FALSE /\ linked = {} /\ done = [t \in Tasks |-> FALSE]
        /\ claimed = {} /\ jstate = "pending" /\ canceled = FALSE
        /\ active = FALSE /\ tracker = FALSE /\ view = Snapshot
        /\ restarts = 0

\* ClusterAssignJob links the Job and activates it.
Assign == /\ ~assigned /\ assigned' = TRUE /\ active' = TRUE
          /\ UNCHANGED <<linked, done, claimed, jstate, canceled, tracker, view, restarts>>

\* LinkTask: link a new Task and activate every Cluster holding the Job. A
\* GLaDOS session reopen of an idle Job happens in the same write.
AddTask(t, reopen) ==
    /\ t \notin linked /\ ~canceled
    /\ linked' = linked \cup {t} /\ done' = [done EXCEPT ![t] = FALSE]
    /\ active' = (active \/ assigned)
    /\ jstate' = IF reopen /\ jstate = "complete" THEN "pending" ELSE jstate
    /\ UNCHANGED <<assigned, claimed, canceled, tracker, view, restarts>>

\* A claimed Task's worker completes it.
Finish(t) == /\ t \in linked /\ t \in claimed /\ ~done[t]
             /\ done' = [done EXCEPT ![t] = TRUE]
             /\ UNCHANGED <<assigned, linked, claimed, jstate, canceled, active, tracker, view, restarts>>

\* TxUpdateInputs or TxRetry move a completed Task back to PENDING and
\* activate its Jobs in the same write. The Task keeps its claim.
Restart(t) == /\ t \in linked /\ done[t] /\ restarts < MaxRestarts
              /\ done' = [done EXCEPT ![t] = FALSE] /\ restarts' = restarts + 1
              /\ active' = (active \/ assigned)
              /\ UNCHANGED <<assigned, linked, claimed, jstate, canceled, tracker, view>>

\* forge_job.Settle cancels a Job whose Tasks are all complete.
Settle == /\ ~canceled /\ AllDone(linked, done)
          /\ canceled' = TRUE /\ jstate' = "complete" /\ active' = FALSE
          /\ UNCHANGED <<assigned, linked, done, claimed, tracker, view, restarts>>

\* The Cluster's watch loop syncs tracker routines to the active links.
Sync == /\ tracker # active /\ tracker' = active
        /\ UNCHANGED <<assigned, linked, done, claimed, jstate, canceled, active, view, restarts>>

\* The tracker reads a snapshot, then acts on it in later writes.
Read == /\ tracker /\ view' = Snapshot
        /\ UNCHANGED <<assigned, linked, done, claimed, jstate, canceled, active, tracker, restarts>>

\* StartJob: a pending Job, or a completed one with unfinished Tasks. A stale
\* tracker can send it after CompleteJob deactivated the Job, so the write that
\* makes the Job RUNNING activates it, like every write that gives it work.
Start == /\ tracker /\ ~view.x
         /\ (view.js = "pending" \/ (view.js = "complete" /\ ~AllDone(view.l, view.d)))
         /\ jstate' = "running" /\ active' = TRUE
         /\ UNCHANGED <<assigned, linked, done, claimed, canceled, tracker, view, restarts>>

\* AssignTaskToCluster claims an unclaimed Task the snapshot listed.
Claim(t) == /\ tracker /\ ~view.x /\ view.js # "pending" /\ t \in view.l
            /\ t \notin view.c /\ t \notin claimed
            /\ claimed' = claimed \cup {t}
            /\ UNCHANGED <<assigned, linked, done, jstate, canceled, active, tracker, view, restarts>>

\* CompleteJob, sent when the snapshot shows every Task done and the Job not
\* yet complete, or still active. The op rechecks the current Tasks.
Complete == /\ tracker /\ AllDone(view.l, view.d)
            /\ (view.x \/ view.js # "complete" \/ view.a)
            /\ IF canceled
               THEN /\ active' = FALSE /\ UNCHANGED jstate
               ELSE IF AllDone(linked, done)
                    THEN /\ jstate' = "complete" /\ active' = FALSE
                    ELSE UNCHANGED <<jstate, active>>
            /\ UNCHANGED <<assigned, linked, done, claimed, canceled, tracker, view, restarts>>

Next == \/ Assign \/ Settle \/ Sync \/ Read \/ Start \/ Complete
        \/ UNCHANGED vars
        \/ \E t \in Tasks : \/ AddTask(t, TRUE) \/ AddTask(t, FALSE)
                            \/ Finish(t) \/ Restart(t) \/ Claim(t)
Spec == Init /\ [][Next]_vars
FairSpec == /\ Spec /\ WF_vars(Sync) /\ WF_vars(Read) /\ WF_vars(Start)
            /\ WF_vars(Complete) /\ \A t \in Tasks : WF_vars(Finish(t) \/ Claim(t))

TypeOK == /\ jstate \in States /\ linked \subseteq Tasks /\ claimed \subseteq Tasks
          /\ restarts \in 0..MaxRestarts
\* A Job with work is always active, so a tracker exists or is being started.
WorkActive == Work => active
\* Work is eventually done, and the Job's tracker then stops.
WorkEnds == Work ~> (~active /\ ~tracker)
=============================================================================

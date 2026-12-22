-------------------------------- MODULE Slot --------------------------------
\* One Slot, which holds at most one running transport. A caller of Ensure
\* follows the running transport or replaces it, then waits until it is ready.
\* The caller that started a transport stops it again when it gives up before
\* the transport is ready. Stop takes the transport out for good.
\* Each transport has one routine, which outlives its cancellation until it
\* closes. mtx serializes replacing and stopping; waiting for readiness holds no
\* lock.
\* N transports and the callers below bound the model. The backoff between two
\* startup attempts and the deadline of a stop are outside it.
EXTENDS Naturals, FiniteSets
CONSTANT N, Design
VARIABLES cur, next, phase, routine, mtx, pc, target, own, result
vars == <<cur, next, phase, routine, mtx, pc, target, own, result>>
Gens == 1..N
\* The "follow" caller takes any running transport, each "match" caller only one
\* of its own configuration, and "stop" calls Stop.
Callers == {"follow", "matchA", "matchB", "stop"}
\* The configuration a transport runs is the caller that started it; no two
\* callers here share one.
Live(g) == g # 0 /\ phase[g] \in {"starting", "ready"}
Usable(c) == Live(cur) /\ (c = "follow" \/ own[cur] = c)

Init == /\ cur = 0 /\ next = 1 /\ mtx = "free"
        /\ phase = [g \in Gens |-> "none"] /\ routine = [g \in Gens |-> "none"]
        /\ own = [g \in Gens |-> "none"]
        /\ pc = [c \in Callers |-> "lock"] /\ target = [c \in Callers |-> 0]
        /\ result = [c \in Callers |-> "none"]

Goto(c, l) == pc' = [pc EXCEPT ![c] = l]
Return(c, r) == Goto(c, "done") /\ result' = [result EXCEPT ![c] = r]

\* Retire marks the current transport and cancels its routine. An exited one
\* keeps its phase, which holds the reason.
Retire(g, p) == /\ phase' = IF Live(g) THEN [phase EXCEPT ![g] = p] ELSE phase
                /\ routine' = IF routine[g] = "running" THEN [routine EXCEPT ![g] = "closing"] ELSE routine

Lock(c) == /\ pc[c] = "lock" /\ mtx = "free"
           /\ IF c # "stop" /\ Usable(c)
                THEN /\ target' = [target EXCEPT ![c] = cur] /\ Goto(c, "wait")
                     /\ UNCHANGED <<mtx, phase, routine, result>>
                ELSE /\ UNCHANGED target
                     /\ mtx' = c
                     /\ IF cur = 0
                          THEN Goto(c, IF c = "stop" THEN "unlock" ELSE "start") /\ UNCHANGED <<phase, routine>>
                          ELSE Retire(cur, IF c = "stop" THEN "stopped" ELSE "replaced") /\ Goto(c, "join")
                     /\ UNCHANGED result
           /\ UNCHANGED <<cur, next, own>>

\* Join waits for the retired routine to close, then empties the slot.
Join(c) == /\ pc[c] = "join" /\ (routine[cur] = "closed" \/ Design = "nojoin")
           /\ cur' = 0
           /\ Goto(c, IF c = "stop" \/ target[c] # 0 THEN "unlock" ELSE "start")
           /\ UNCHANGED <<next, phase, routine, mtx, target, own, result>>

Start(c) == /\ pc[c] = "start" /\ mtx' = "free"
            /\ IF next <= N
                 THEN /\ cur' = next /\ next' = next + 1
                      /\ phase' = [phase EXCEPT ![next] = "starting"]
                      /\ routine' = [routine EXCEPT ![next] = "running"]
                      /\ own' = [own EXCEPT ![next] = c]
                      /\ target' = [target EXCEPT ![c] = next]
                      /\ Goto(c, "wait") /\ UNCHANGED result
                 ELSE Return(c, "bound") /\ UNCHANGED <<cur, next, phase, routine, own, target>>

Unlock(c) == /\ pc[c] = "unlock" /\ mtx' = "free" /\ Goto(c, "done")
             /\ UNCHANGED <<cur, next, phase, routine, target, own, result>>

Again(c) == Goto(c, "lock") /\ target' = [target EXCEPT ![c] = 0] /\ UNCHANGED result

\* A waiter acts on the phase of the transport it waits for.
Wait(c) == /\ pc[c] = "wait"
           /\ LET g == target[c] IN
              \/ phase[g] = "ready" /\ Return(c, "ready") /\ UNCHANGED target
              \/ phase[g] = "replaced" /\ (IF c = "follow" THEN Again(c)
                                           ELSE Return(c, "superseded") /\ UNCHANGED target)
              \/ phase[g] = "stopped" /\ (IF own[g] # c THEN Again(c)
                                          ELSE Return(c, "stopped") /\ UNCHANGED target)
              \/ phase[g] = "exited" /\ UNCHANGED target
                 /\ (IF own[g] = c THEN Goto(c, "cleanup") /\ UNCHANGED result ELSE Return(c, "failed"))
           /\ UNCHANGED <<cur, next, phase, routine, mtx, own>>

\* The caller's context ends before the transport is ready.
GiveUp(c) == /\ pc[c] = "wait" /\ phase[target[c]] # "ready"
             /\ IF own[target[c]] = c THEN Goto(c, "cleanup") /\ UNCHANGED result ELSE Return(c, "canceled")
             /\ UNCHANGED <<cur, next, phase, routine, mtx, target, own>>

\* Cleanup stops the transport this caller started if it is still current.
Cleanup(c) == /\ pc[c] = "cleanup" /\ mtx = "free"
              /\ IF cur = target[c] \/ (Design = "anycurrent" /\ cur # 0)
                   THEN mtx' = c /\ Retire(cur, "stopped") /\ Goto(c, "join")
                   ELSE Goto(c, "done") /\ UNCHANGED <<mtx, phase, routine>>
              /\ UNCHANGED <<cur, next, target, own, result>>

Ready(g) == /\ phase[g] = "starting" /\ phase' = [phase EXCEPT ![g] = "ready"]
            /\ UNCHANGED <<cur, next, routine, mtx, pc, target, own, result>>
FailStart(g) == /\ phase[g] = "starting" /\ phase' = [phase EXCEPT ![g] = "exited"]
                /\ routine' = [routine EXCEPT ![g] = "closing"]
                /\ UNCHANGED <<cur, next, mtx, pc, target, own, result>>
\* A ready transport that ends on its own empties the slot.
ReadyExit(g) == /\ phase[g] = "ready" /\ routine[g] = "running"
                /\ phase' = [phase EXCEPT ![g] = "exited"] /\ routine' = [routine EXCEPT ![g] = "closed"]
                /\ cur' = IF cur = g THEN 0 ELSE cur
                /\ UNCHANGED <<next, mtx, pc, target, own, result>>
Close(g) == /\ routine[g] = "closing" /\ routine' = [routine EXCEPT ![g] = "closed"]
            /\ UNCHANGED <<cur, next, phase, mtx, pc, target, own, result>>

Done == (\A c \in Callers : pc[c] = "done") /\ UNCHANGED vars
Next == Done
        \/ \E c \in Callers : Lock(c) \/ Join(c) \/ Start(c) \/ Unlock(c) \/ Wait(c) \/ GiveUp(c) \/ Cleanup(c)
        \/ \E g \in Gens : Ready(g) \/ FailStart(g) \/ ReadyExit(g) \/ Close(g)
Spec == Init /\ [][Next]_vars
        /\ \A c \in Callers : SF_vars(Lock(c)) /\ WF_vars(Join(c)) /\ WF_vars(Start(c)) /\ WF_vars(Unlock(c))
                              /\ WF_vars(Wait(c)) /\ SF_vars(Cleanup(c))
        /\ \A g \in Gens : WF_vars(Ready(g) \/ FailStart(g)) /\ WF_vars(Close(g))

\* Two transports never run at once, so a Device never has two links to a peer
\* from one Session.
OneRoutine == Cardinality({g \in Gens : routine[g] \in {"running", "closing"}}) <= 1
\* A transport that no longer runs is not the current one once the lock is free,
\* unless its starter is about to clean it up.
CurrentRuns == mtx = "free" /\ cur # 0 => Live(cur) \/ pc[own[cur]] \in {"wait", "cleanup"}
\* Giving up stops only the transport the caller started.
KeepsReplacement == \A c \in Callers : pc[c] = "join" /\ target[c] # 0 => cur = target[c]
\* Every call returns.
Returns == \A c \in Callers : <>(pc[c] = "done")
=============================================================================

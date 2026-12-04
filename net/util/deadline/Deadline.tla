------------------------------- MODULE Deadline -------------------------------
EXTENDS Naturals, FiniteSets

\* Models Deadline in deadline.go and the operations that wait on it. dl is
\* the deadline relative to now: none, future or past. An epoch is the context
\* that operations wait on; expiring it ends every operation waiting on it.
\* Set runs under the mutex. When the timer has fired but its callback has not
\* yet expired the epoch, timer.Stop fails and Set waits on the epoch, which
\* WaitForCallback models. The callback expires the epoch it was armed
\* for, without the mutex.
WaitForCallback == TRUE
Ops == {1, 2}
MaxEpoch == 3
VARIABLES dl, epoch, expired, timer, fired, op
vars == <<dl, epoch, expired, timer, fired, op>>

Timers == [state : {"off", "armed"}, ep : 0..MaxEpoch]
OpStates == [state : {"idle", "waiting", "timedout"}, ep : 0..MaxEpoch]

Init == /\ dl = "none"
        /\ epoch = 0
        /\ expired = {}
        /\ timer = [state |-> "off", ep |-> 0]
        /\ fired = {}
        /\ op = [o \in Ops |-> [state |-> "idle", ep |-> 0]]

\* Set moves the deadline to v. Stop succeeds on an armed timer; on a fired
\* one Set waits for the callback when WaitForCallback holds.
Set(v) ==
    /\ WaitForCallback => fired = {}
    /\ dl' = v
    /\ IF v = "past"
          THEN /\ expired' = expired \cup {epoch}
               /\ timer' = [state |-> "off", ep |-> epoch]
               /\ UNCHANGED epoch
          ELSE LET ep == IF epoch \in expired THEN epoch + 1 ELSE epoch
               IN /\ ep <= MaxEpoch
                  /\ epoch' = ep
                  /\ timer' = [state |-> IF v = "future" THEN "armed" ELSE "off",
                               ep |-> ep]
                  /\ UNCHANGED expired
    /\ UNCHANGED <<fired, op>>

\* Time reaches a future deadline and its armed timer fires, starting its
\* callback; timer.Stop fails from here on.
Elapse == /\ dl = "future"
          /\ dl' = "past"
          /\ timer' = [timer EXCEPT !.state = "off"]
          /\ fired' = IF timer.state = "armed" THEN fired \cup {timer.ep} ELSE fired
          /\ UNCHANGED <<epoch, expired, op>>

\* The timer callback expires the epoch it was armed for.
Callback == \E e \in fired :
            /\ expired' = expired \cup {e}
            /\ fired' = fired \ {e}
            /\ UNCHANGED <<dl, epoch, timer, op>>

\* An operation starts on the current epoch, failing at once if it expired.
Start(o) == /\ op[o].state = "idle"
            /\ op' = [op EXCEPT ![o] = [state |-> IF epoch \in expired
                                                     THEN "timedout"
                                                     ELSE "waiting",
                                        ep |-> epoch]]
            /\ UNCHANGED <<dl, epoch, expired, timer, fired>>

\* A waiting operation wakes when its epoch expires.
Wake(o) == /\ op[o].state = "waiting"
           /\ op[o].ep \in expired
           /\ op' = [op EXCEPT ![o].state = "timedout"]
           /\ UNCHANGED <<dl, epoch, expired, timer, fired>>

\* An operation completes its I/O, or its caller starts over after a timeout.
Finish(o) == /\ op[o].state /= "idle"
             /\ op' = [op EXCEPT ![o].state = "idle"]
             /\ UNCHANGED <<dl, epoch, expired, timer, fired>>

Next == \/ \E v \in {"none", "future", "past"} : Set(v)
        \/ Elapse \/ Callback
        \/ \E o \in Ops : Start(o) \/ Wake(o) \/ Finish(o)

Spec == /\ Init /\ [][Next]_vars
        /\ WF_vars(Callback)
        /\ \A o \in Ops : WF_vars(Wake(o))

TypeOK == /\ timer \in Timers
          /\ op \in [Ops -> OpStates]
          /\ expired \subseteq 0..epoch
          /\ fired \subseteq 0..epoch

\* The current epoch expires only once the deadline has passed, so an
\* extended or cleared deadline never ends an operation waiting on it.
NoEarlyExpiry == epoch \in expired => dl = "past"

\* A waiting operation waits on the current epoch or on one already expired,
\* so every later Set reaches it.
WaitsOnCurrent == \A o \in Ops :
    op[o].state = "waiting" => op[o].ep = epoch \/ op[o].ep \in expired

\* A future deadline always has an armed timer for the current epoch.
FutureArmed == dl = "future" => timer = [state |-> "armed", ep |-> epoch]

\* Once the deadline passes and stays passed, every operation waiting on the
\* current epoch times out.
PastWakes == \A o \in Ops :
    [](dl = "past" /\ op[o].state = "waiting" /\ op[o].ep = epoch
        => <>(dl /= "past" \/ op[o].state /= "waiting"))
===============================================================================

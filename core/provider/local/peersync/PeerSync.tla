------------------------------ MODULE PeerSync ------------------------------
\* Peer sync of one account. The account's transport slot runs one transport at
\* a time, and closes it before it starts the next. Start makes a generation on
\* the running transport, or joins the current one when it already runs there.
\* Each generation waits until the one before it released everything, starts,
\* follows the object list, and releases what it holds once it is stopped or
\* its transport closes.
\* The account also records whether anybody wants a link to a peer. The current
\* generation holds the link while they do. Adding a link takes two steps, since
\* the bus may block: read the demand, then keep the link under the lock.
\* N generations on N transports and one peer bound the model. The object list,
\* the controllers and the block reads are outside it.
EXTENDS Naturals, FiniteSets
CONSTANTS N, Design
VARIABLES transport, open, cur, last, next, phase, on, prev, runner, want, link,
          adding, stopper
vars == <<transport, open, cur, last, next, phase, on, prev, runner, want, link,
          adding, stopper>>
Gens == 1..N
\* The actors that add a link: the generation's own start, and a caller.
Adders == {"runner", "caller"}
Live(g) == phase[g] \in {"starting", "running"}
Stopping(g) == IF Live(g) THEN [phase EXCEPT ![g] = "stopping"] ELSE phase

Init == /\ transport = 1 /\ open = TRUE /\ cur = 0 /\ last = 0 /\ next = 1
        /\ phase = [g \in Gens |-> "none"] /\ on = [g \in Gens |-> 0]
        /\ prev = [g \in Gens |-> 0] /\ runner = [g \in Gens |-> "none"]
        /\ want = FALSE /\ link = [g \in Gens |-> FALSE]
        /\ adding = [a \in Adders |-> 0] /\ stopper = 0

\* The slot closes the transport, and starts another once it closed.
CloseTransport == /\ open /\ open' = FALSE
                  /\ UNCHANGED <<transport, cur, last, next, phase, on, prev, runner, want, link, adding, stopper>>
OpenTransport == /\ ~open /\ transport < N /\ open' = TRUE /\ transport' = transport + 1
                 /\ UNCHANGED <<cur, last, next, phase, on, prev, runner, want, link, adding, stopper>>

\* Start replaces a generation on another transport, and one that is stopping.
\* A Start that joins changes nothing.
Start == /\ open /\ next <= N
         /\ ~(cur # 0 /\ on[cur] = transport)
         /\ LET g == next IN
            /\ phase' = [(IF cur = 0 THEN phase ELSE Stopping(cur)) EXCEPT ![g] = "starting"]
            /\ on' = [on EXCEPT ![g] = transport]
            /\ prev' = [prev EXCEPT ![g] = IF Design = "current" THEN cur ELSE last]
            /\ runner' = [runner EXCEPT ![g] = "wait"]
            /\ cur' = g /\ last' = g /\ next' = g + 1
         /\ UNCHANGED <<transport, open, want, link, adding, stopper>>

\* Stop takes the current generation out, then waits for the last one made.
Stop == /\ stopper = 0 /\ last # 0
        /\ phase' = IF cur = 0 THEN phase ELSE Stopping(cur)
        /\ cur' = 0 /\ stopper' = last
        /\ UNCHANGED <<transport, open, last, next, on, prev, runner, want, link, adding>>
StopReturns == /\ stopper # 0 /\ phase[stopper] = "stopped" /\ stopper' = 0
               /\ UNCHANGED <<transport, open, cur, last, next, phase, on, prev, runner, want, link, adding>>

\* The run goroutine of a generation. A generation that was stopped while it
\* waited skips its start.
WaitPrev(g) == /\ runner[g] = "wait"
               /\ IF prev[g] = 0 \/ Design = "overlap" THEN TRUE ELSE phase[prev[g]] = "stopped"
               /\ runner' = [runner EXCEPT ![g] = IF Live(g) THEN "start" ELSE "clean"]
               /\ UNCHANGED <<transport, open, cur, last, next, phase, on, prev, want, link, adding, stopper>>

\* The start pass links the peer if anybody wants it, then runs. It may also
\* fail, or find that its transport closed.
StartPass(g) == /\ runner[g] = "start"
                /\ runner' = [runner EXCEPT ![g] = "started"]
                /\ adding' = [adding EXCEPT !["runner"] = IF want /\ Live(g) /\ ~link[g] THEN g ELSE 0]
                /\ UNCHANGED <<transport, open, cur, last, next, phase, on, prev, want, link, stopper>>
FinishStart(g) == /\ runner[g] = "started" /\ adding["runner"] = 0
                  /\ IF phase[g] = "starting" /\ open /\ on[g] = transport
                       THEN /\ phase' = [phase EXCEPT ![g] = "running"] /\ UNCHANGED cur
                            /\ runner' = [runner EXCEPT ![g] = "follow"]
                       ELSE /\ phase' = Stopping(g) /\ cur' = IF cur = g THEN 0 ELSE cur
                            /\ runner' = [runner EXCEPT ![g] = "clean"]
                  /\ UNCHANGED <<transport, open, last, next, on, prev, want, link, adding, stopper>>
FailStart(g) == /\ runner[g] = "started" /\ adding["runner"] = 0
                /\ phase' = Stopping(g) /\ cur' = IF cur = g THEN 0 ELSE cur
                /\ runner' = [runner EXCEPT ![g] = "clean"]
                /\ UNCHANGED <<transport, open, last, next, on, prev, want, link, adding, stopper>>

\* A running generation ends when it is stopped or its transport closes.
FollowEnds(g) == /\ runner[g] = "follow"
                 /\ phase[g] = "stopping" \/ ~open \/ on[g] # transport
                 /\ phase' = Stopping(g) /\ cur' = IF cur = g THEN 0 ELSE cur
                 /\ runner' = [runner EXCEPT ![g] = "clean"]
                 /\ UNCHANGED <<transport, open, last, next, on, prev, want, link, adding, stopper>>
Clean(g) == /\ runner[g] = "clean"
            /\ link' = [link EXCEPT ![g] = FALSE]
            /\ phase' = [phase EXCEPT ![g] = "stopped"]
            /\ runner' = [runner EXCEPT ![g] = "done"]
            /\ UNCHANGED <<transport, open, cur, last, next, on, prev, want, adding, stopper>>

\* A caller wants the link. It adds the link to a generation past its wait; one
\* still waiting reads the demand when it starts.
Want == /\ ~want /\ adding["caller"] = 0 /\ want' = TRUE
        /\ adding' = [adding EXCEPT !["caller"] =
             IF cur # 0 /\ runner[cur] # "wait" /\ ~link[cur] THEN cur ELSE 0]
        /\ UNCHANGED <<transport, open, cur, last, next, phase, on, prev, runner, link, stopper>>
\* The last one that wanted the link leaves.
Unwant == /\ want /\ want' = FALSE
          /\ link' = IF cur = 0 THEN link ELSE [link EXCEPT ![cur] = FALSE]
          /\ UNCHANGED <<transport, open, cur, last, next, phase, on, prev, runner, adding, stopper>>
\* The bus returned the link. It is kept only on a live generation that lacks it
\* while somebody still wants it.
Keep(a) == /\ adding[a] # 0
           /\ LET g == adding[a] IN
              link' = IF Live(g) /\ (want \/ Design = "nocheck") THEN [link EXCEPT ![g] = TRUE] ELSE link
           /\ adding' = [adding EXCEPT ![a] = 0]
           /\ UNCHANGED <<transport, open, cur, last, next, phase, on, prev, runner, want, stopper>>

Runner(g) == WaitPrev(g) \/ StartPass(g) \/ FinishStart(g) \/ FollowEnds(g) \/ Clean(g)
Next == \/ CloseTransport \/ OpenTransport \/ Start \/ Stop \/ StopReturns \/ Want \/ Unwant
        \/ \E a \in Adders : Keep(a)
        \/ \E g \in Gens : Runner(g) \/ FailStart(g)
        \/ UNCHANGED vars
Spec == /\ Init /\ [][Next]_vars
        /\ \A g \in Gens : WF_vars(Runner(g))
        /\ \A a \in Adders : WF_vars(Keep(a))
        /\ WF_vars(StopReturns)

\* At most one generation holds resources, so no two serve one object.
OneAtATime == Cardinality({g \in Gens : runner[g] \in {"start", "started", "follow", "clean"}}) <= 1
\* Reads use the current generation, which never released its stores.
CurrentLive == cur # 0 => Live(cur)
\* Only the current generation is live, so no other keeps running unseen.
LiveIsCurrent == \A g \in Gens : Live(g) => cur = g
\* A link outlives nobody's demand for it.
LinkWanted == \A g \in Gens : Live(g) /\ link[g] => want
\* A running generation has the link somebody wants, or is about to.
WantedLinked == cur # 0 /\ phase[cur] = "running" /\ want
                  => link[cur] \/ \E a \in Adders : adding[a] = cur
\* What stopped releases everything.
StoppedClean == \A g \in Gens : phase[g] = "stopped" => ~link[g]
StartEnds == \A g \in Gens : phase[g] = "starting" ~> phase[g] # "starting"
StopCompletes == stopper # 0 ~> stopper = 0
=============================================================================

---- MODULE ForkedWrite ----
\* When a write that ran on a private fork may commit, and that it finishes. The
\* fork starts at the published World without the writer slot, so other
\* candidates join the queue while it runs. Commit takes the slot at the queue's
\* newest World and checks, candidate by candidate back to the fork's World,
\* that none changed what the write read. Then it applies the write there. A
\* write refused Tries times holds the slot from its open instead, on the newest
\* World, so nothing can change what it reads.
\* Callers: Engine.openFork (Open), NewBlockEngineTransaction (OpenHeld),
\* forkedTx.Commit with Engine.readsTouched (Commit), EngineTx.expire (Expire),
\* EngineTx.waitDurable and followHead (Accept, Refuse, Foreign), and the
\* pendingChanges ring (Evict). world.ExecTransaction counts the losses.
\*
\* One write runs against an arbitrary environment: whether a commit is safe
\* depends only on its own fork and on what others did meanwhile.
\* A World root names its content and seqno, not the candidate it came from, so
\* two candidates can share a root, and evidence outlives a refused candidate.
\* A write that sets a key to the value it holds still names the key.
\* A held write's base can still be refused by the Authority. That is today's
\* behavior of every write and outside this spec, so Refuse and Foreign wait for
\* a held write to end.
EXTENDS Naturals, Sequences, FiniteSets
CONSTANTS Keys, MaxSeq, Ring, Tries
VARIABLES pub, queue, evidence, fork, held, losses, client, stale, overlapped
vars == <<pub, queue, evidence, fork, held, losses, client, stale, overlapped>>

Values == 0..1
Newest == IF queue = <<>> THEN pub ELSE queue[Len(queue)]

\* The World after key k is set to v on World r.
Set(r, k, v) == [c |-> [r.c EXCEPT ![k] = v], n |-> r.n + 1]

Start == [c |-> [k \in Keys |-> 0], n |-> 0]
\* held marks a write that holds the slot. pinned is set while the write keeps
\* its World from the collector.
Closed == [open |-> FALSE, pinned |-> FALSE, base |-> Start, read |-> CHOOSE k \in Keys : TRUE]

\* client is "running", or "gone" once it went quiet, or "done" once the write
\* committed.
Init == /\ pub = Start /\ queue = <<>> /\ evidence = {} /\ fork = Closed
        /\ held = FALSE /\ losses = 0 /\ client = "running"
        /\ stale = FALSE /\ overlapped = FALSE

\* The fork opens at the published World and reads one key of it.
Open == /\ ~fork.open /\ client = "running" /\ losses < Tries
        /\ \E r \in Keys : fork' = [open |-> TRUE, pinned |-> TRUE, base |-> pub, read |-> r]
        /\ UNCHANGED <<pub, queue, evidence, held, losses, client, stale, overlapped>>

\* A write that lost every forked try takes the slot, then opens at the newest
\* World.
OpenHeld == /\ ~fork.open /\ client = "running" /\ losses >= Tries
            /\ held' = TRUE
            /\ \E r \in Keys : fork' = [open |-> TRUE, pinned |-> TRUE, base |-> Newest, read |-> r]
            /\ UNCHANGED <<pub, queue, evidence, losses, client, stale, overlapped>>

\* A candidate joins the queue on the newest World and leaves its evidence.
Admit(k, v) ==
    LET next == Set(Newest, k, v)
    IN /\ Cardinality(evidence) < Ring
       /\ queue' = Append(queue, next)
       /\ evidence' = evidence \cup {[from |-> Newest, to |-> next, keys |-> {k}]}

\* Another writer of this engine, forked or not, admits a candidate. It needs
\* the slot.
Other == /\ ~held
         /\ Newest.n < MaxSeq
         /\ \E k \in Keys, v \in Values : Admit(k, v)
         /\ UNCHANGED <<pub, fork, held, losses, client, stale, overlapped>>

\* Unchanged holds when retained evidence links World to back to World base and
\* no link changed key r.
RECURSIVE Unchanged(_, _, _)
Unchanged(base, to, r) ==
    \/ to = base
    \/ \E e \in evidence :
         /\ e.to = to
         /\ r \notin e.keys
         /\ Unchanged(base, e.from, r)

\* Commit applies the write to the newest World, or refuses it. A held write
\* commits without the check, since it kept every other writer out.
Commit ==
    /\ fork.open /\ client = "running"
    /\ Newest.n < MaxSeq
    /\ IF held \/ Unchanged(fork.base, Newest, fork.read)
       THEN /\ \E k \in Keys, v \in Values : Admit(k, v)
            /\ stale' = (stale \/ fork.base.c[fork.read] # Newest.c[fork.read])
            /\ overlapped' = (overlapped \/ fork.base # Newest)
            /\ client' = "done"
            /\ UNCHANGED losses
       ELSE /\ losses' = losses + 1
            /\ UNCHANGED <<queue, evidence, client, stale, overlapped>>
    /\ fork' = Closed /\ held' = FALSE
    /\ UNCHANGED pub

\* The client goes quiet, and its idle lease then ends the write, which drops
\* its hold and its slot.
Quiet == /\ client = "running" /\ fork.open /\ client' = "gone"
         /\ UNCHANGED <<pub, queue, evidence, fork, held, losses, stale, overlapped>>
Expire == /\ client = "gone" /\ fork.open
          /\ fork' = Closed
          /\ held' = FALSE
          /\ UNCHANGED <<pub, queue, evidence, losses, client, stale, overlapped>>

\* The Authority accepts the oldest candidate, or refuses it with every
\* candidate built on it.
Accept == /\ queue # <<>>
          /\ pub' = Head(queue) /\ queue' = Tail(queue)
          /\ UNCHANGED <<evidence, fork, held, losses, client, stale, overlapped>>
Refuse == /\ ~held /\ queue # <<>> /\ queue' = <<>>
          /\ UNCHANGED <<pub, evidence, fork, held, losses, client, stale, overlapped>>

\* Another device's operation becomes the head. It leaves no evidence, and its
\* World may equal one a refused candidate proposed.
Foreign == /\ ~held /\ pub.n < MaxSeq
           /\ \E k \in Keys, v \in Values : pub' = Set(pub, k, v)
           /\ queue' = <<>>
           /\ UNCHANGED <<evidence, fork, held, losses, client, stale, overlapped>>

\* The ring holds Ring links, and may drop any before it is full.
Evict == \E e \in evidence :
           /\ evidence' = evidence \ {e}
           /\ UNCHANGED <<pub, queue, fork, held, losses, client, stale, overlapped>>

Next == Open \/ OpenHeld \/ Other \/ Commit \/ Quiet \/ Expire \/ Accept \/ Refuse \/ Foreign \/ Evict
Spec == Init /\ [][Next]_vars /\ WF_vars(Expire)

\* A mutant checks that writes do commit past others' candidates, so
\* NoStaleCommit does not hold only because every overlapping write is refused.
NoOverlap == ~overlapped

\* No committed write read a value the World it commits onto no longer holds.
\* Every commit is then the same as running the whole write at that World.
NoStaleCommit == ~stale

\* A write loses at most Tries times: the try after them commits, so a rerunning
\* loop with more tries than that always finishes.
Finishes == losses <= Tries

\* A write whose client went quiet ends and frees the World it held.
QuietEnds == (client = "gone") ~> ~fork.pinned
====

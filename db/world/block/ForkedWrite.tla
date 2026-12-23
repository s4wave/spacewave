---- MODULE ForkedWrite ----
\* When a write that ran on a private fork may commit. The fork starts at the
\* published World without the writer slot, so other candidates join the queue
\* while it runs. Commit takes the slot at the queue's newest World and checks,
\* candidate by candidate back to the fork's World, that none changed what the
\* write read. Then it applies the write there.
\* Callers: Engine.newOptimisticTx (Open), optimisticTx.Commit with
\* Engine.readsTouched (Commit), EngineTx.waitDurable and followHead (Accept,
\* Refuse, Foreign), and the pendingChanges ring (Evict).
\*
\* One fork runs against an arbitrary environment: whether a commit is safe
\* depends only on its own fork and on what others did meanwhile.
\* A World root names its content and seqno, not the candidate it came from, so
\* two candidates can share a root, and evidence outlives a refused candidate.
\* A write that sets a key to the value it holds still names the key.
EXTENDS Naturals, Sequences, FiniteSets
CONSTANTS Keys, MaxSeq, Ring
VARIABLES pub, queue, evidence, fork, stale, overlapped
vars == <<pub, queue, evidence, fork, stale, overlapped>>

Values == 0..1
Newest == IF queue = <<>> THEN pub ELSE queue[Len(queue)]

\* The World after key k is set to v on World r.
Set(r, k, v) == [c |-> [r.c EXCEPT ![k] = v], n |-> r.n + 1]

Start == [c |-> [k \in Keys |-> 0], n |-> 0]
Closed == [open |-> FALSE, base |-> Start, read |-> CHOOSE k \in Keys : TRUE]

Init == /\ pub = Start /\ queue = <<>> /\ evidence = {} /\ fork = Closed
        /\ stale = FALSE /\ overlapped = FALSE

\* The fork opens at the published World and reads one key of it.
Open == /\ ~fork.open
        /\ \E r \in Keys : fork' = [open |-> TRUE, base |-> pub, read |-> r]
        /\ UNCHANGED <<pub, queue, evidence, stale, overlapped>>

\* A candidate joins the queue on the newest World and leaves its evidence.
Admit(k, v) ==
    LET next == Set(Newest, k, v)
    IN /\ Cardinality(evidence) < Ring
       /\ queue' = Append(queue, next)
       /\ evidence' = evidence \cup {[from |-> Newest, to |-> next, keys |-> {k}]}

\* Another writer of this engine, forked or not, admits a candidate.
Other == /\ Newest.n < MaxSeq
         /\ \E k \in Keys, v \in Values : Admit(k, v)
         /\ UNCHANGED <<pub, fork, stale, overlapped>>

\* Unchanged holds when retained evidence links World to back to World base and
\* no link changed key r.
RECURSIVE Unchanged(_, _, _)
Unchanged(base, to, r) ==
    \/ to = base
    \/ \E e \in evidence :
         /\ e.to = to
         /\ r \notin e.keys
         /\ Unchanged(base, e.from, r)

\* Commit applies the fork's write to the newest World, or refuses it.
Commit ==
    /\ fork.open
    /\ Newest.n < MaxSeq
    /\ IF Unchanged(fork.base, Newest, fork.read)
       THEN /\ \E k \in Keys, v \in Values : Admit(k, v)
            /\ stale' = (stale \/ fork.base.c[fork.read] # Newest.c[fork.read])
            /\ overlapped' = (overlapped \/ fork.base # Newest)
       ELSE UNCHANGED <<queue, evidence, stale, overlapped>>
    /\ fork' = Closed
    /\ UNCHANGED pub

\* The Authority accepts the oldest candidate, or refuses it with every
\* candidate built on it.
Accept == /\ queue # <<>>
          /\ pub' = Head(queue) /\ queue' = Tail(queue)
          /\ UNCHANGED <<evidence, fork, stale, overlapped>>
Refuse == /\ queue # <<>> /\ queue' = <<>>
          /\ UNCHANGED <<pub, evidence, fork, stale, overlapped>>

\* Another device's operation becomes the head. It leaves no evidence, and its
\* World may equal one a refused candidate proposed.
Foreign == /\ pub.n < MaxSeq
           /\ \E k \in Keys, v \in Values : pub' = Set(pub, k, v)
           /\ queue' = <<>>
           /\ UNCHANGED <<evidence, fork, stale, overlapped>>

\* The ring holds Ring links, and may drop any before it is full.
Evict == \E e \in evidence :
           /\ evidence' = evidence \ {e}
           /\ UNCHANGED <<pub, queue, fork, stale, overlapped>>

Next == Open \/ Other \/ Commit \/ Accept \/ Refuse \/ Foreign \/ Evict
Spec == Init /\ [][Next]_vars

\* A mutant checks that writes do commit past others' candidates, so
\* NoStaleCommit does not hold only because every overlapping write is refused.
NoOverlap == ~overlapped

\* No committed write read a value the World it commits onto no longer holds.
\* Every commit is then the same as running the whole write at that World.
NoStaleCommit == ~stale
====

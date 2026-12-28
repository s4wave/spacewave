------------------------- MODULE ExpectedRevision -------------------------
EXTENDS Naturals

\* Clients read one node of a Flowgraph and replace it. UpdateFlowgraph reads
\* the graph, compares the expected revision and writes inside one World write
\* transaction, and a World has one writer. A guarded client sends the revision
\* it read. An unguarded client sends zero and replaces whatever is there.
\* A value is the client that wrote it, and 0 is the value both clients first
\* read. Edits of other nodes and a client's retry after a refusal are outside
\* the model.
CONSTANTS Clients, Guarded
VARIABLES rev, node, writer, seenRev, seen, phase, replaced, shown
vars == <<rev, node, writer, seenRev, seen, phase, replaced, shown>>

None == 99

Init == /\ rev = 1
        /\ node = 0
        /\ writer = None
        /\ seenRev = [c \in Clients |-> 0]
        /\ seen = [c \in Clients |-> None]
        /\ phase = [c \in Clients |-> "idle"]
        /\ replaced = [c \in Clients |-> None]
        /\ shown = [c \in Clients |-> 0]

\* A client reads the graph before composing its edit.
Read(c) == /\ phase[c] = "idle"
           /\ seenRev' = [seenRev EXCEPT ![c] = rev]
           /\ seen' = [seen EXCEPT ![c] = node]
           /\ phase' = [phase EXCEPT ![c] = "read"]
           /\ UNCHANGED <<rev, node, writer, replaced, shown>>

\* The edit opens the write transaction.
Begin(c) == /\ phase[c] = "read"
            /\ writer = None
            /\ writer' = c
            /\ phase' = [phase EXCEPT ![c] = "open"]
            /\ UNCHANGED <<rev, node, seenRev, seen, replaced, shown>>

\* A stale guarded edit is refused with the revision it lost to.
Refuse(c) == /\ phase[c] = "open"
             /\ c \in Guarded
             /\ rev # seenRev[c]
             /\ shown' = [shown EXCEPT ![c] = rev]
             /\ phase' = [phase EXCEPT ![c] = "refused"]
             /\ writer' = None
             /\ UNCHANGED <<rev, node, seenRev, seen, replaced>>

\* Any other edit commits its node and the next revision together.
Commit(c) == /\ phase[c] = "open"
             /\ (c \notin Guarded \/ rev = seenRev[c])
             /\ replaced' = [replaced EXCEPT ![c] = node]
             /\ node' = c
             /\ rev' = rev + 1
             /\ phase' = [phase EXCEPT ![c] = "committed"]
             /\ writer' = None
             /\ UNCHANGED <<seenRev, seen, shown>>

Next == \E c \in Clients : Read(c) \/ Begin(c) \/ Refuse(c) \/ Commit(c)
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)

\* A guarded edit replaces only the value its client read.
GuardedReplacesWhatItRead ==
  \A c \in Guarded : phase[c] = "committed" => replaced[c] = seen[c]
\* A refused client is shown a newer revision than it read.
RefusedSeesNewer ==
  \A c \in Clients : phase[c] = "refused" => shown[c] > seenRev[c]
\* An unguarded edit is never refused.
UnguardedCommits == \A c \in Clients \ Guarded : phase[c] # "refused"
\* Every edit settles, so a refusal never keeps the writer.
EverySettles ==
  <>(\A c \in Clients : phase[c] \in {"committed", "refused"})
=============================================================================

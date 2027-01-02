---------------------------- MODULE CopyPasses ----------------------------
(* A copy moves what a World root reaches into a new store in passes. Each pass
   walks from a pinned head, parents first, and may be killed at any step. The
   next pass walks the same head or a newer one that shares blocks with it.

   A read block joins the open batch unless the target holds it, and its
   children are queued. A cut batch becomes a flight, which stores the child
   lists of its blocks, then its pack, then its proofs. Flights run at once,
   and their proofs commit in the order the batches were cut. A flight carries
   the proof of each block whose whole subtree is in it, in an earlier one, or
   under an earlier proof.

   A proof is the only thing that ends the walk at a block. A block may be
   packed before some of its children, so a block the target holds may have
   children it lacks.

   A proof holds only under the rule that found the children of its blocks. When
   the rule changes, the caller raises the stamp, and a proof of an older stamp
   counts as none. Such a pass starts as the first one here does, over a target
   that holds blocks without proofs.

   Abstraction: blocks are names and the graph is a constant, as a block's
   children are in its bytes; holes, types and byte budgets are left out; a
   crash loses all memory and no store. Bounds: a six-block graph under two
   heads, batches of two blocks, two flights and MaxCrashes crashes. *)
EXTENDS FiniteSets, Naturals, Sequences

CONSTANTS MaxCrashes

\* The old head o reaches s; the new head n shares s and reaches x. s and x
\* share c, which reaches d.
Blocks == {"o", "n", "s", "x", "c", "d"}
Heads == <<"o", "n">>
Kids == [b \in Blocks |->
            CASE b = "o" -> {"s"}
              [] b = "n" -> {"s", "x"}
              [] b = "s" -> {"c"}
              [] b = "x" -> {"c"}
              [] b = "c" -> {"d"}
              [] OTHER -> {}]
BatchMax == 2
Uploads == 2

VARIABLES
    head,       \* the index in Heads of the pass's head
    status,     \* "idle", "running" or "done"
    queue,      \* blocks waiting for a read
    read,       \* blocks this pass read
    batch,      \* blocks of the open batch
    issued,     \* blocks whose proof is on its way or committed, in this pass
    flights,    \* cut batches in order, each at its next step
    lists,      \* blocks with a durable child list
    target,     \* blocks in a durable pack
    proofs,     \* blocks with a durable proof
    crashes     \* crashes so far

vars == <<head, status, queue, read, batch, issued, flights, lists, target, proofs, crashes>>

\* Reached returns the blocks reachable from s, s included, not going below the
\* blocks in stop.
RECURSIVE ReachFrom(_, _, _)
ReachFrom(s, stop, n) ==
    IF n = 0 THEN s
    ELSE ReachFrom(s \cup UNION {Kids[b] : b \in s \ stop}, stop, n - 1)
Reached(s, stop) == ReachFrom(s, stop, Cardinality(Blocks))

\* Skip is the blocks at which the walk ends.
Skip == proofs \cup issued

\* Finished is the blocks this pass may prove: read, with all below them read
\* or under an earlier proof.
Finished == {b \in read : Reached({b}, Skip) \subseteq read \cup Skip}

Flight == [blocks : SUBSET Blocks, proofs : SUBSET Blocks, step : {"lists", "pack", "proofs"}]

TypeOK ==
    /\ head \in 1..Len(Heads)
    /\ status \in {"idle", "running", "done"}
    /\ queue \subseteq Blocks /\ read \subseteq Blocks
    /\ batch \subseteq Blocks /\ Cardinality(batch) <= BatchMax
    /\ issued \subseteq Blocks
    /\ Len(flights) <= Uploads
    /\ \A i \in 1..Len(flights) : flights[i] \in Flight
    /\ lists \subseteq Blocks /\ target \subseteq Blocks /\ proofs \subseteq Blocks
    /\ crashes \in 0..MaxCrashes

Init ==
    /\ head = 1 /\ status = "idle"
    /\ queue = {} /\ read = {} /\ batch = {} /\ issued = {} /\ flights = <<>>
    /\ lists = {} /\ target = {} /\ proofs = {}
    /\ crashes = 0

\* A pass starts from the last pass's head or a newer one.
Start(h) ==
    /\ status = "idle"
    /\ h >= head
    /\ head' = h
    /\ status' = "running"
    /\ queue' = {Heads[h]} \ proofs
    /\ UNCHANGED <<read, batch, issued, flights, lists, target, proofs, crashes>>

\* The walk reads a queued block, adds it to the batch unless the target holds
\* it, and queues its children not proven or reached before.
Read(b) ==
    /\ status = "running"
    /\ b \in queue
    /\ b \in target \/ Cardinality(batch) < BatchMax
    /\ read' = read \cup {b}
    /\ batch' = IF b \in target THEN batch ELSE batch \cup {b}
    /\ queue' = (queue \cup (Kids[b] \ (read \cup Skip))) \ {b}
    /\ UNCHANGED <<head, status, issued, flights, lists, target, proofs, crashes>>

\* The walk cuts the batch when it is full or nothing is left to read.
Cut ==
    /\ status = "running"
    /\ Len(flights) < Uploads
    /\ Cardinality(batch) = BatchMax \/ queue = {}
    /\ batch # {} \/ Finished \ Skip # {}
    /\ flights' = Append(flights, [blocks |-> batch, proofs |-> Finished \ Skip, step |-> "lists"])
    /\ issued' = issued \cup Finished
    /\ batch' = {}
    /\ UNCHANGED <<head, status, queue, read, lists, target, proofs, crashes>>

\* A flight stores the child lists of its blocks.
PutLists(i) ==
    /\ i <= Len(flights) /\ flights[i].step = "lists"
    /\ lists' = lists \cup flights[i].blocks
    /\ flights' = [flights EXCEPT ![i].step = "pack"]
    /\ UNCHANGED <<head, status, queue, read, batch, issued, target, proofs, crashes>>

\* A flight stores its pack.
PutPack(i) ==
    /\ i <= Len(flights) /\ flights[i].step = "pack"
    /\ target' = target \cup flights[i].blocks
    /\ flights' = [flights EXCEPT ![i].step = "proofs"]
    /\ UNCHANGED <<head, status, queue, read, batch, issued, lists, proofs, crashes>>

\* The first flight commits its proofs.
PutProofs ==
    /\ Len(flights) > 0 /\ flights[1].step = "proofs"
    /\ proofs' = proofs \cup flights[1].proofs
    /\ flights' = Tail(flights)
    /\ UNCHANGED <<head, status, queue, read, batch, issued, lists, target, crashes>>

\* A pass ends once its head is proven, and another follows from a newer head.
End ==
    /\ status = "running"
    /\ queue = {} /\ batch = {} /\ flights = <<>>
    /\ Heads[head] \in proofs
    /\ status' = IF head = Len(Heads) THEN "done" ELSE "idle"
    /\ head' = IF head = Len(Heads) THEN head ELSE head + 1
    /\ read' = {} /\ issued' = {}
    /\ UNCHANGED <<queue, batch, flights, lists, target, proofs, crashes>>

\* A crash loses the walk and the flights, and keeps the stores.
Crash ==
    /\ status = "running"
    /\ crashes < MaxCrashes
    /\ status' = "idle"
    /\ queue' = {} /\ read' = {} /\ batch' = {} /\ issued' = {} /\ flights' = <<>>
    /\ crashes' = crashes + 1
    /\ UNCHANGED <<head, lists, target, proofs>>

\* A finished copy stays so.
Rest ==
    /\ status = "done"
    /\ UNCHANGED vars

Next ==
    \/ \E h \in 1..Len(Heads) : Start(h)
    \/ \E b \in Blocks : Read(b)
    \/ Cut
    \/ \E i \in 1..Uploads : PutLists(i) \/ PutPack(i)
    \/ PutProofs
    \/ End
    \/ Crash
    \/ Rest

FairSpec ==
    /\ Init /\ [][Next]_vars
    /\ WF_vars(Next)

-----------------------------------------------------------------------------
\* A proven block and everything below it are in the target.
ProofsTrue == Reached(proofs, {}) \subseteq target

\* Every block in the target has its child list.
ListsLead == target \subseteq lists

\* A finished copy holds everything the newest head reaches.
EndComplete == status = "done" => Reached({Heads[Len(Heads)]}, {}) \subseteq target

\* The copy finishes, whatever crashed.
Ends == <>(status = "done")
=============================================================================

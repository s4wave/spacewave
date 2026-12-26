---- MODULE BlockKeySwitch ----
\* The World's block key across removals, as replay and the writers move it.
\*
\* Epoch 0 is the key epoch a Space starts with, and block key 0 is the key its
\* World was initialized with. Rotate is a removal: it starts the next epoch,
\* whose key the removed participant never gets, while it keeps every earlier
\* one. Block key k is derived from the key of epoch k.
\*
\* Devices A and B write operations. Each writes on the World it replayed from
\* the operations it saw (seen) without the ones it knows a removal dropped
\* (knows). An operation records the epoch that sealed it (e), the block key its
\* payload is under (p, or -1 for none), the block keys its author held beyond
\* the checkpoint (held), whether it carries BlockKeys at all (sw), and whether
\* its payload was built in the turn that wrote it (new). A payload staged
\* earlier may be under any key its device's Worlds wrote under (served).
\*
\* ord is the agreed order. An operation lands at any place after the operations
\* its author saw and after the checkpoint, as a Merge order places it. Drop
\* refuses some of A's operations above the checkpoint, as a removal of A does,
\* also after B built on them. ckpt operations of the order are covered by the
\* checkpoint both devices installed.
\*
\* An operation sealed under an epoch its writer had not seen when it wrote the
\* payload is left out: it is concurrent with the removal.
EXTENDS Integers, Sequences, FiniteSets

NOps == 3
NEpoch == 2
Dev == {"A", "B"}
Keys == 0..NEpoch

VARIABLES epoch, sees, ops, ord, seen, drop, knows, served, ckpt
vars == <<epoch, sees, ops, ord, seen, drop, knows, served, ckpt>>

\* A World is its block key and the keys its head lists.
Empty == [cur |-> 0, tab |-> {0}]

\* Moves decides whether an operation of epoch e moves a World at key c.
Moves(e, c) == e > c

\* Derive is the block key of an operation sealed under epoch e.
Derive(e) == e

\* Switch is the World after it moves to key k.
Switch(w, k) == [cur |-> k, tab |-> w.tab \cup {k}]

\* Hold is the World that also reads under the keys h.
Hold(w, h) == [w EXCEPT !.tab = @ \cup h]

\* Restore is the World replay resumes from at a checkpoint.
Restore(w) == w

\* Apply is the World after operation o.
Apply(w, o) ==
  IF ~ops[o].sw THEN w
  ELSE LET h == Hold(w, ops[o].held) IN
       IF Moves(ops[o].e, h.cur) THEN Switch(h, Derive(ops[o].e)) ELSE h

RECURSIVE Replay(_, _)
Replay(seq, w) ==
  IF seq = <<>> THEN w ELSE Replay(Tail(seq), Apply(w, Head(seq)))

\* Covered is the World of the checkpoint, and After the World after the first
\* n operations of the order without the dropped ones d, replayed from it.
Covered == Replay(SubSeq(ord, 1, ckpt), Empty)
View(n, s, d) ==
  SelectSeq(SubSeq(ord, ckpt + 1, n), LAMBDA o : o \in s /\ o \notin d)
After(n, s, d) == Replay(View(n, s, d), Restore(Covered))

\* World is the World device d replayed.
World(d) == After(Len(ord), seen[d], knows[d])

Init ==
  /\ epoch = 0 /\ sees = [d \in Dev |-> 0]
  /\ ops = <<>> /\ ord = <<>> /\ seen = [d \in Dev |-> {}]
  /\ drop = {} /\ knows = [d \in Dev |-> {}]
  /\ served = [d \in Dev |-> {0}] /\ ckpt = 0

Rotate ==
  /\ epoch < NEpoch /\ epoch' = epoch + 1
  /\ UNCHANGED <<sees, ops, ord, seen, drop, knows, served, ckpt>>

\* See gives device d the current epoch.
See(d) ==
  /\ sees[d] < epoch /\ sees' = [sees EXCEPT ![d] = epoch]
  /\ UNCHANGED <<epoch, ops, ord, seen, drop, knows, served, ckpt>>

\* Sync gives device d every operation and the drop, and replays them.
Sync(d) ==
  /\ seen[d] /= DOMAIN ops \/ knows[d] /= drop
  /\ seen' = [seen EXCEPT ![d] = DOMAIN ops]
  /\ knows' = [knows EXCEPT ![d] = drop]
  /\ served' = [served EXCEPT ![d] =
       @ \cup After(Len(ord), DOMAIN ops, drop).tab]
  /\ UNCHANGED <<epoch, sees, ops, ord, drop, ckpt>>

\* Due reports that device d's writes would be sealed under a newer epoch than
\* its World's block key.
Due(d) == sees[d] > World(d).cur

\* Held is the keys an operation of device d carries.
Held(d) == served[d] \ (Covered.tab \cup {0})

\* Land adds operation r of device d at any place its order allows.
Land(d, r) ==
  LET n == Len(ops) + 1
      last == {i \in 1..Len(ord) : ord[i] \in seen[d]}
      from == IF last = {} THEN 0 ELSE CHOOSE i \in last : \A j \in last : j <= i
  IN \E at \in (IF from > ckpt THEN from ELSE ckpt)..Len(ord) :
       /\ ops' = Append(ops, r)
       /\ ord' = SubSeq(ord, 1, at) \o <<n>> \o SubSeq(ord, at + 1, Len(ord))
       /\ seen' = [seen EXCEPT ![d] = @ \cup {n}]

\* SwitchKey is the operation that only moves the block key.
SwitchKey(d) ==
  /\ Len(ops) < NOps /\ Due(d)
  /\ Land(d, [dev |-> d, e |-> sees[d], p |-> -1, held |-> Held(d), sw |-> TRUE, new |-> TRUE])
  /\ served' = [served EXCEPT ![d] = @ \cup {sees[d]}]
  /\ UNCHANGED <<epoch, sees, drop, knows, ckpt>>

\* Write is a write whose payload is under the World's key, or was staged
\* earlier under another key the device served.
Write(d) ==
  /\ Len(ops) < NOps /\ ~Due(d)
  /\ \E p \in served[d] :
       Land(d, [dev |-> d, e |-> sees[d], p |-> p, held |-> Held(d),
                sw |-> Held(d) /= {}, new |-> p = World(d).cur])
  /\ UNCHANGED <<epoch, sees, drop, knows, served, ckpt>>

\* Drop refuses some of A's operations above the checkpoint.
Drop ==
  /\ drop = {}
  /\ \E s \in SUBSET {o \in DOMAIN ops : ops[o].dev = "A"} :
       /\ s /= {} /\ \A i \in 1..ckpt : ord[i] \notin s
       /\ drop' = s
  /\ UNCHANGED <<epoch, sees, ops, ord, seen, knows, served, ckpt>>

\* Checkpoint covers a longer prefix both devices replayed alike.
Checkpoint ==
  /\ \A d \in Dev : seen[d] = DOMAIN ops /\ knows[d] = drop
  /\ \E n \in (ckpt + 1)..Len(ord) :
       /\ \A i \in 1..n : ord[i] \notin drop
       /\ ckpt' = n
  /\ UNCHANGED <<epoch, sees, ops, ord, seen, drop, knows, served>>

Next ==
  \/ Rotate \/ Drop \/ Checkpoint
  \/ \E d \in Dev : See(d) \/ Sync(d) \/ SwitchKey(d) \/ Write(d)
Spec == Init /\ [][Next]_vars

\* Final is the World after the operation at place i, on every replica that has
\* all operations and the drop.
Final(i) == After(i, DOMAIN ops, drop)
Kept == {i \in (ckpt + 1)..Len(ord) : ord[i] \notin drop}

TypeOK ==
  /\ epoch \in Keys /\ ckpt \in 0..Len(ord) /\ Len(ord) = Len(ops)
  /\ \A d \in Dev : World(d).cur \in Keys /\ World(d).tab \subseteq Keys

\* PayloadReads: the World that applied an operation reads its payload.
PayloadReads ==
  \A i \in Kept : ops[ord[i]].p >= 0 => ops[ord[i]].p \in Final(i).tab

\* PagesFresh: the pages an operation writes are under a block key of the epoch
\* that sealed it or a later one, so a participant removed before that epoch
\* opens none of them.
PagesFresh == \A i \in Kept : Final(i).cur >= ops[ord[i]].e

\* PayloadFresh: so is a payload its writer built in the turn that wrote it.
PayloadFresh ==
  \A o \in DOMAIN ops : ops[o].p >= 0 /\ ops[o].new => ops[o].p >= ops[o].e

\* KeepsReading: a later operation never takes a key from the World, nor moves
\* it back to an earlier epoch's key.
KeepsReading ==
  \A i, j \in ckpt..Len(ord) : i <= j =>
    Final(i).tab \subseteq Final(j).tab /\ Final(i).cur <= Final(j).cur

\* CheckpointAgrees: replay from the checkpoint reaches the World that replay of
\* the whole order reaches.
CheckpointAgrees ==
  Final(Len(ord)) = Replay(SelectSeq(ord, LAMBDA o : o \notin drop), Empty)
====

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
\* the checkpoint (held), whether it carries BlockKeys at all (sw), and the
\* newest epoch its device had seen when it built the payload (b, or -1 for no
\* payload).
\*
\* A device builds payloads through a stage it may hold for any time, also across
\* a removal and a replaced World. stage is the key of the stage it holds, or -1.
\* A stage opens under the World's key once no switch is due, and Put builds the
\* payload the device's next write may carry (built, with its epoch). A stage
\* that sees a newer epoch than its key takes no Put. What it built before stays
\* adoptable: those blocks predate the removal, as far as their device knew.
\*
\* All writes change one object, whose ref names the key its last write was
\* under (obj). A stage follows the ref to build on it, and Follow is the key it
\* then writes under.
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

VARIABLES turn, epoch, sees, ops, ord, seen, drop, knows, served, ckpt, stage, built
replayVars == <<epoch, sees, ops, ord, seen, drop, knows, served, ckpt, stage, built>>

vars == <<turn, replayVars>>

\* One local writer can span a removal, installation and engine replacement.
\* The pipeline config explores this gap separately from replica ordering.
\* A switch leaves the root hash unchanged, so only the transforms distinguish
\* the old candidate. The two generations stand for the old and new keys.
Idle == [phase |-> "idle", epoch |-> 0, head |-> 0, engine |-> 0,
         base |-> -1, stamp |-> -1, admitted |-> -1, adopted |-> -1,
         acked |-> -1, read |-> -1]
Begin ==
  /\ turn.phase = "idle" /\ turn.epoch = turn.head /\ turn.head = turn.engine
  /\ turn' = [turn EXCEPT !.phase = "building", !.base = turn.head]
Admit ==
  /\ turn.phase = "building"
  /\ turn.epoch = turn.head /\ turn.base = turn.head
  /\ turn' = [turn EXCEPT !.phase = "queued", !.stamp = turn.base, !.admitted = turn.epoch]
ApplyCandidate ==
  /\ turn.phase = "queued"
  /\ turn' = [turn EXCEPT !.phase = "done",
              !.adopted = IF turn.stamp = turn.head THEN turn.head ELSE -1,
              !.acked = turn.head]

\* Read opens a snapshot once the write was acknowledged. An engine reads only
\* heads under the keys it was built at, so a read on an engine behind the head
\* would miss the write.
Read ==
  /\ turn.phase = "done" /\ turn.read = -1
  /\ turn.engine = turn.head
  /\ turn' = [turn EXCEPT !.read = turn.engine]
PipelineNext ==
  /\ UNCHANGED replayVars
  /\ \/ Begin \/ Admit \/ ApplyCandidate \/ Read
     \/ turn.epoch = 0 /\ turn' = [turn EXCEPT !.epoch = 1]
     \/ turn.head < turn.epoch /\ turn' = [turn EXCEPT !.head = 1]
     \/ turn.engine < turn.head /\ turn' = [turn EXCEPT !.engine = 1]
FreshAdmission == turn.admitted <= turn.base
FreshAdoption == turn.adopted <= turn.base
\* ReadsAcknowledged: a read opened after a write was acknowledged sees it.
ReadsAcknowledged == turn.read >= 0 => turn.read >= turn.acked

\* None is the built payload of a device that has none to adopt.
None == [p |-> -1, b |-> -1]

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

\* ObjKey is the key the object's ref names in device d's World: the key of the
\* last payload it applied, or the key the object was created under.
ObjKey(d) ==
  LET at == {i \in 1..Len(ord) : ord[i] \in seen[d] \ knows[d] /\ ops[ord[i]].p >= 0} IN
  IF at = {} THEN 0 ELSE ops[ord[CHOOSE i \in at : \A j \in at : j <= i]].p

\* Follow is the key a cursor under key s writes under once it followed a ref
\* that names key r.
Follow(s, r) == IF s > r THEN s ELSE r

Init ==
  /\ turn = Idle
  /\ epoch = 0 /\ sees = [d \in Dev |-> 0]
  /\ ops = <<>> /\ ord = <<>> /\ seen = [d \in Dev |-> {}]
  /\ drop = {} /\ knows = [d \in Dev |-> {}]
  /\ served = [d \in Dev |-> {0}] /\ ckpt = 0
  /\ stage = [d \in Dev |-> -1] /\ built = [d \in Dev |-> None]

Rotate ==
  /\ epoch < NEpoch /\ epoch' = epoch + 1
  /\ UNCHANGED <<sees, ops, ord, seen, drop, knows, served, ckpt, stage, built>>

\* See gives device d the current epoch.
See(d) ==
  /\ sees[d] < epoch /\ sees' = [sees EXCEPT ![d] = epoch]
  /\ UNCHANGED <<epoch, ops, ord, seen, drop, knows, served, ckpt, stage, built>>

\* Sync gives device d every operation and the drop, and replays them.
Sync(d) ==
  /\ seen[d] /= DOMAIN ops \/ knows[d] /= drop
  /\ seen' = [seen EXCEPT ![d] = DOMAIN ops]
  /\ knows' = [knows EXCEPT ![d] = drop]
  /\ served' = [served EXCEPT ![d] =
       @ \cup After(Len(ord), DOMAIN ops, drop).tab]
  /\ UNCHANGED <<epoch, sees, ops, ord, drop, ckpt, stage, built>>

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
  /\ Land(d, [dev |-> d, e |-> sees[d], p |-> -1, held |-> Held(d), sw |-> TRUE, b |-> -1])
  /\ served' = [served EXCEPT ![d] = @ \cup {sees[d]}]
  /\ UNCHANGED <<epoch, sees, drop, knows, ckpt, stage, built>>

\* Open gives device d a stage under its World's key once no switch is due.
Open(d) ==
  /\ ~Due(d) /\ stage[d] /= World(d).cur
  /\ stage' = [stage EXCEPT ![d] = World(d).cur]
  /\ UNCHANGED <<epoch, sees, ops, ord, seen, drop, knows, served, ckpt, built>>

\* Takes reports whether device d's stage takes a Put: no epoch it saw, and no
\* key its World moved to, is newer than the stage's key.
Takes(d) == stage[d] >= sees[d] /\ stage[d] >= World(d).cur

\* Put builds a payload of the object through device d's stage.
Put(d) ==
  /\ Len(ops) < NOps /\ stage[d] >= 0 /\ Takes(d)
  /\ built' = [built EXCEPT ![d] = [p |-> Follow(stage[d], ObjKey(d)), b |-> sees[d]]]
  /\ built' /= built
  /\ UNCHANGED <<epoch, sees, ops, ord, seen, drop, knows, served, ckpt, stage>>

\* Write is a write that adopts the payload device d built, however long ago.
Write(d) ==
  /\ Len(ops) < NOps /\ ~Due(d) /\ built[d] /= None
  /\ Land(d, [dev |-> d, e |-> sees[d], p |-> built[d].p, held |-> Held(d),
              sw |-> Held(d) /= {}, b |-> built[d].b])
  /\ built' = [built EXCEPT ![d] = None]
  /\ UNCHANGED <<epoch, sees, drop, knows, served, ckpt, stage>>

\* Drop refuses some of A's operations above the checkpoint.
Drop ==
  /\ drop = {}
  /\ \E s \in SUBSET {o \in DOMAIN ops : ops[o].dev = "A"} :
       /\ s /= {} /\ \A i \in 1..ckpt : ord[i] \notin s
       /\ drop' = s
  /\ UNCHANGED <<epoch, sees, ops, ord, seen, knows, served, ckpt, stage, built>>

\* Checkpoint covers a longer prefix both devices replayed alike.
Checkpoint ==
  /\ \A d \in Dev : seen[d] = DOMAIN ops /\ knows[d] = drop
  /\ \E n \in (ckpt + 1)..Len(ord) :
       /\ \A i \in 1..n : ord[i] \notin drop
       /\ ckpt' = n
  /\ UNCHANGED <<epoch, sees, ops, ord, seen, drop, knows, served, stage, built>>

ReplayStep ==
  \/ Rotate \/ Drop \/ Checkpoint
  \/ \E d \in Dev : See(d) \/ Sync(d) \/ SwitchKey(d) \/ Open(d) \/ Put(d) \/ Write(d)
Next == ReplayStep /\ UNCHANGED turn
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

\* PayloadFresh: a payload is under a block key of the newest epoch its device
\* had seen when it built it, or a later one, whichever stage built it and
\* whichever key the object was under before.
PayloadFresh ==
  /\ \A o \in DOMAIN ops : ops[o].p >= 0 => ops[o].p >= ops[o].b
  /\ \A d \in Dev : built[d].p >= built[d].b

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

---- MODULE RootMoveQueue ----
\* The deferred admission root move of Adapter, as rootMoveQueue implements
\* it. Two admissions take the writer turn in order, a then b, and b's
\* transaction builds on a's candidate while a is still pending (base). Each
\* may name one payload p that an outside stage holds until it releases at any
\* time, as an upload's stage does. Each may have a candidate World (kind):
\* none; kept in memory ("mem"), whose turn moves no root; spilled to its
\* overflow stage ("ovf"), which holds the spilled page until the admission
\* leaves the queue; drained to its writer's stage before Admit ("staged"),
\* which holds the page until the transaction's retirement right after the
\* turn; or built from a write that ran on a fork ("fork"), whose payload the
\* fork drained to its own stage before the commit took the turn. Only that
\* stage holds the payload. It outlives the turn, but a commit whose durability
\* wait ends early releases it while the admission is still queued. The
\* candidate reports the fork's drain as its own, so it is handled as a staged
\* one. A candidate's graph is its own page, p when it names p, and, for b
\* with share, the graph of a's candidate its pages reach.
\*
\* An admission's turn joins the queue, then takes rootMtx twice. Its payload
\* scope reads the held view (the durable roots and the queued moves) and
\* pushes a strict move of p when the view lacks p, which requires p held now
\* and at landing; an admission whose view holds p through a queued move
\* borrows that hold. Its candidate scope pushes a non-strict move of its
\* candidate root and own page. depend ends the turn behind every move the
\* turn saw, and a staged admission's moves land at once, while its writer's
\* stage still holds its page. The lander, which never holds rootMtx, lands
\* the oldest move, or drops every queued move when a strict move's block is
\* gone; it can run between any two steps of a turn. The durable step writes
\* an admission's state once none of its moves is queued, unless it failed.
\* The collector frees a block nothing holds, and a durable candidate holds
\* its graph. A background root move, such as a trim, a checkpoint or
\* backfill, lands the whole queue first. Each landing commits flushed or
\* ordered (ord is orderedHolds), and a crash drops the queue, every stage and
\* the ordered commits no flush covered.
\*
\* Ownership: a drop fails every live owner, one that has joined and still has
\* a move or a turn in flight, in the same step that empties the queue, and an
\* owner whose base admission failed fails as it joins. push refuses a failed
\* owner, and every admission move, queued or landed in the turn, is a push,
\* so no landing stores a move whose holds a drop released.
\*
\* The rules are switches, so the mutants show each is needed: GatePush
\* refuses a failed owner's push (A1), StagedThroughQueue sends a staged
\* admission's moves through push instead of landing them directly (B1),
\* InheritBase fails an owner whose base failed (B2), FailLive fails the
\* owners mid-turn as well as those with queued moves, Markers holds an
\* owner's durable step behind the moves its turn saw, LandNow lands a staged
\* admission's moves before its writer's stage ends, and StrictPayload makes
\* the payload move require p held. QueueCommit makes the queue, not the
\* lander's context, choose a landing's commit mode (F1), and UncancelledLand
\* makes a landing in the turn end landed or dropped (F2). ForkStaged reports a
\* fork's drain on the candidate, and ForkOutlivesTurn keeps the fork open until
\* its commit's turn is over. SettleReplay makes a replay's hold land the queued
\* moves it relies on, and FlushReplay makes it flush a hold that has only
\* committed ordered.
\*
\* Outside the model, and covered by tests of the code instead: a landing that
\* stores moves with different checks in several SetRoots, and a compaction that
\* lists a block the store lost (TestAdmitPassesLostPayloadAtBound); and a trim
\* that releases an imported root because a queued move holds it, while a drop
\* takes that hold (TestQueuedRootMoves).
\*
\* Replay holds p for a durable operation another device wrote. It queues no
\* move and has no owner a drop could fail, so it relies only on what is durable
\* when it returns. A landing can also fail for a reason of the store's own, such
\* as the landing bound, and then drops the queue the same way.

EXTENDS Naturals, Sequences, FiniteSets

GatePush == TRUE
StagedThroughQueue == TRUE
InheritBase == TRUE
FailLive == TRUE
Markers == TRUE
LandNow == TRUE
StrictPayload == TRUE
QueueCommit == TRUE
UncancelledLand == TRUE
ForkStaged == TRUE
ForkOutlivesTurn == TRUE
SettleReplay == TRUE
FlushReplay == TRUE


A == "a"
B == "b"
Admissions == {A, B}
Pred == [x \in Admissions |-> IF x = B THEN A ELSE "none"]
O == [x \in Admissions |-> "o" \o x]
W == [x \in Admissions |-> "w" \o x]
C == [x \in Admissions |-> "c" \o x]
F == [x \in Admissions |-> "f" \o x]
Blocks == {"p"} \cup {O[x] : x \in Admissions} \cup {W[x] : x \in Admissions}
          \cup {F[x] : x \in Admissions}
Kinds == {"none", "mem", "ovf", "staged", "fork"}
Turn == {"begun", "half", "pushed", "landing"}

\* landed is a ghost: it marks an owner once all its moves landed unfailed.
\* replayed is set once Replay held p before the collector freed it.
VARIABLES phase, kind, pay, share, base, reg, err, writer, ext, queue,
          durable, freed, landed, ord, unflushed, replayed
vars == <<phase, kind, pay, share, base, reg, err, writer, ext, queue,
          durable, freed, landed, ord, unflushed, replayed>>

Own(x) == CASE kind[x] = "ovf" -> {O[x]}
          [] kind[x] = "staged" -> {W[x]}
          [] kind[x] = "fork" -> {F[x]}
          [] OTHER -> {}
Pay(x) == IF pay[x] THEN {"p"} ELSE {}
GraphA == Own(A) \cup Pay(A)
Graph(x) == IF x = A THEN GraphA
            ELSE Own(B) \cup Pay(B) \cup (IF share /\ base[B] THEN GraphA ELSE {})
\* Staged is Candidate.Staged. ForkPay is the payload only x's fork holds.
Staged(x) == kind[x] = "staged" \/ (kind[x] = "fork" /\ ForkStaged)
HasCand(x) == kind[x] = "ovf" \/ Staged(x)
ForkPay(x) == IF kind[x] = "fork" THEN {F[x]} ELSE {}

Queued == UNION {queue[i].blocks : i \in 1..Len(queue)}
Owns(q, x) == \E i \in 1..Len(q) : q[i].owner = x
Live(x) == /\ reg[x]
           /\ \/ FailLive /\ phase[x] \in Turn
              \/ phase[x] \in {"queued", "landing"} /\ Owns(queue, x)
OvHeld(x) == /\ kind[x] = "ovf" /\ ~err[x]
             /\ phase[x] \in {"idle"} \cup Turn \/ Owns(queue, x)
Held(b) == \/ b \in durable
           \/ b = "p" /\ ext
           \/ \E x \in Admissions : b = W[x] /\ kind[x] = "staged" /\ writer[x]
           \/ \E x \in Admissions : b = F[x] /\ kind[x] = "fork" /\ writer[x]
           \/ \E x \in Admissions : b = O[x] /\ OvHeld(x)
           \/ \E x \in Admissions : C[x] \in durable /\ b \in Graph(x)

TypeOK == /\ phase \in [Admissions -> {"idle", "failed", "written", "lost",
                                       "queued"} \cup Turn]
          /\ durable \subseteq Blocks \cup {C[x] : x \in Admissions}
          /\ freed \subseteq Blocks
          /\ unflushed \subseteq durable
          /\ ord \in BOOLEAN

Init == /\ phase = [x \in Admissions |-> "idle"]
        /\ kind \in [Admissions -> Kinds]
        /\ pay \in [Admissions -> BOOLEAN]
        /\ share \in BOOLEAN
        /\ share => kind[B] # "none" /\ HasCand(A)
        /\ base = [x \in Admissions |-> FALSE]
        /\ reg = [x \in Admissions |-> FALSE]
        /\ err = [x \in Admissions |-> FALSE]
        /\ writer = [x \in Admissions |-> TRUE]
        /\ ext = TRUE
        /\ queue = <<>>
        /\ durable = {}
        /\ freed = {}
        /\ landed = [x \in Admissions |-> FALSE]
        /\ ord \in BOOLEAN
        /\ unflushed = {}
        /\ replayed = FALSE

\* A drop empties the queue and fails every live owner in one step. Its
\* stages end with it (OvHeld).
Drop == /\ queue' = <<>>
        /\ err' = [y \in Admissions |-> err[y] \/ Live(y)]

Fail(x) == phase' = [phase EXCEPT ![x] = "failed"]

\* A landing commits blocks, ordered or flushed. A flushed commit also flushes
\* every earlier ordered one; a crash loses the ordered commits not flushed.
Store(bs, ordered) ==
  /\ durable' = durable \cup bs
  /\ unflushed' = IF ordered THEN unflushed \cup (bs \ durable) ELSE {}

\* The commit mode of a landing by a lander outside the durable step, such as
\* a trim, checkpoint or backfill root move, whose own context is ordered.
BgOrdered == IF QueueCommit THEN ord ELSE TRUE

\* Land the queue, then store blocks, in the turn: moveRootsOn's landAll and
\* SetRoots. A strict SetRoots refuses a block not held.
LandIn(x, blocks, strict, next) ==
  IF \E i \in 1..Len(queue) : queue[i].strict /\ queue[i].blocks \cap freed # {}
  THEN /\ Drop /\ Fail(x)
       /\ UNCHANGED <<durable, unflushed>>
  ELSE IF strict /\ \E b \in blocks : ~Held(b)
  THEN /\ Fail(x) /\ Store(Queued, ord) /\ queue' = <<>>
       /\ UNCHANGED <<err>>
  ELSE /\ phase' = [phase EXCEPT ![x] = next]
       /\ Store(Queued \cup blocks, ord) /\ queue' = <<>>
       /\ UNCHANGED <<err>>

Push(x, m, next) ==
  IF GatePush /\ m # <<>> /\ err[x]
  THEN Fail(x) /\ UNCHANGED <<queue>>
  ELSE phase' = [phase EXCEPT ![x] = next] /\ queue' = queue \o m

Direct(x) == Staged(x) /\ ~StagedThroughQueue

\* Begin takes the turn at the writer head: a's pending candidate while a is
\* undecided.
Begin(x) == /\ phase[x] = "idle"
            /\ x = B => phase[A] \in {"queued", "written", "failed"}
            /\ phase' = [phase EXCEPT ![x] = "begun"]
            /\ base' = [base EXCEPT ![x] = x = B /\ phase[A] \in {"queued", "written"}]
            /\ UNCHANGED <<kind, pay, share, reg, err, writer, ext, queue,
                           durable, unflushed, freed>>

\* keepAdmitted joins the queue, failing at once when its base failed, then
\* the payload scope reads the view and pushes or borrows.
PayloadScope(x) ==
  LET inherited == InheritBase /\ base[x] /\ err[Pred[x]]
      need == (Pay(x) \cup ForkPay(x)) \ (durable \cup Queued)
      m == IF need # {} THEN <<[owner |-> x, blocks |-> need, strict |-> StrictPayload]>>
           ELSE <<>>
  IN /\ phase[x] = "begun"
     /\ reg' = [reg EXCEPT ![x] = TRUE]
     /\ UNCHANGED <<kind, pay, share, base, writer, ext, freed>>
     /\ IF inherited
        THEN Fail(x) /\ err' = [err EXCEPT ![x] = TRUE]
             /\ UNCHANGED <<queue, durable, unflushed>>
        ELSE IF \E b \in need : ~Held(b)
        THEN Fail(x) /\ UNCHANGED <<err, queue, durable, unflushed>>
        ELSE IF Direct(x)
        THEN IF need # {} THEN LandIn(x, need, StrictPayload, "half")
             ELSE /\ phase' = [phase EXCEPT ![x] = "half"]
                  /\ UNCHANGED <<err, queue, durable, unflushed>>
        ELSE Push(x, m, "half") /\ UNCHANGED <<err, durable, unflushed>>

\* The candidate scope: addRoot moves the pending root onto the candidate.
CandScope(x) ==
  LET m == IF HasCand(x)
           THEN <<[owner |-> x, blocks |-> {C[x]} \cup Own(x), strict |-> FALSE]>>
           ELSE <<>>
  IN /\ phase[x] = "half"
     /\ UNCHANGED <<kind, pay, share, base, reg, writer, ext, freed>>
     /\ IF Direct(x)
        THEN LandIn(x, {C[x]} \cup Own(x), FALSE, "pushed")
        ELSE Push(x, m, "pushed") /\ UNCHANGED <<err, durable, unflushed>>

\* depend ends the turn behind every move it saw. A staged admission's moves
\* land next, still in the turn.
Depend(x) ==
  /\ phase[x] = "pushed"
  /\ UNCHANGED <<kind, pay, share, base, reg, err, writer, ext, durable,
                 unflushed, freed>>
  /\ IF err[x]
     THEN Fail(x) /\ UNCHANGED <<queue>>
     ELSE /\ phase' = [phase EXCEPT ![x] =
                         IF Staged(x) /\ StagedThroughQueue /\ LandNow
                         THEN "landing" ELSE "queued"]
          /\ queue' = IF Markers /\ queue # <<>> /\ queue[Len(queue)].owner # x
                      THEN Append(queue, [owner |-> x, blocks |-> {}, strict |-> FALSE])
                      ELSE queue

\* landFor in the turn: land through the owner's moves, or fail with the drop.
LandTurn(x) ==
  /\ phase[x] = "landing"
  /\ UNCHANGED <<kind, pay, share, base, reg, writer, ext, freed>>
  /\ IF err[x]
     THEN Fail(x) /\ UNCHANGED <<err, queue, durable, unflushed>>
     ELSE LandIn(x, {}, FALSE, "queued")

\* A cancelled landing in the turn fails the admission and leaves its moves
\* queued; landTurn cannot be cancelled.
CancelLand(x) ==
  /\ ~UncancelledLand /\ phase[x] = "landing"
  /\ Fail(x)
  /\ UNCHANGED <<kind, pay, share, base, reg, err, writer, ext, queue, durable,
                 unflushed, freed>>

\* drainRetirement ends the writer's stage once the turn is over. A fork's
\* releaseFork runs when its commit returns, which is later still.
EndTurn(x) == /\ writer[x]
              /\ \/ phase[x] \notin {"idle"} \cup Turn
                 \/ ~ForkOutlivesTurn /\ kind[x] = "fork" /\ phase[x] # "idle"
              /\ writer' = [writer EXCEPT ![x] = FALSE]
              /\ UNCHANGED <<phase, kind, pay, share, base, reg, err, ext,
                             queue, durable, unflushed, freed>>

ReleaseExt == /\ ext
              /\ ext' = FALSE
              /\ UNCHANGED <<phase, kind, pay, share, base, reg, err, writer,
                             queue, durable, unflushed, freed>>

\* landLocked lands the oldest move, or drops the whole queue when a strict
\* move's block is gone.
Land == /\ queue # <<>>
        /\ UNCHANGED <<phase, kind, pay, share, base, reg, writer, ext, freed>>
        /\ IF Head(queue).strict /\ Head(queue).blocks \cap freed # {}
           THEN Drop /\ UNCHANGED <<durable, unflushed>>
           ELSE /\ Store(Head(queue).blocks, ord)
                /\ queue' = Tail(queue)
                /\ UNCHANGED <<err>>

\* A background root move lands the whole queue before its own move, or drops
\* it when the store refuses a strict move.
BgLand == /\ queue # <<>>
          /\ UNCHANGED <<phase, kind, pay, share, base, reg, writer, ext,
                         freed>>
          /\ IF \E i \in 1..Len(queue) :
                  queue[i].strict /\ queue[i].blocks \cap freed # {}
             THEN Drop /\ UNCHANGED <<durable, unflushed>>
             ELSE Store(Queued, BgOrdered) /\ queue' = <<>> /\ UNCHANGED <<err>>

\* A landing the store fails, for whatever reason, drops the whole queue.
LandFails == /\ queue # <<>> /\ Drop
             /\ UNCHANGED <<phase, kind, pay, share, base, reg, writer, ext,
                            freed, durable, unflushed>>

\* addPayloads for an operation another device wrote. settleHeld lands the
\* queue when a queued move holds p, or reads the view again when that drops it,
\* and appendRoots then holds p unless a landed move does. The append requires
\* nothing held, so it may hold a p the store already lost. flushPayloads then
\* commits flushed when p's hold is only ordered.
Replay == /\ ~replayed /\ "p" \notin freed
          /\ replayed' = TRUE
          /\ UNCHANGED <<phase, kind, pay, share, base, reg, writer, ext, freed>>
          /\ IF \/ "p" \in durable /\ (FlushReplay => "p" \notin unflushed)
                \/ "p" \in Queued /\ ~SettleReplay
             THEN UNCHANGED <<err, queue, durable, unflushed>>
             ELSE IF \E i \in 1..Len(queue) : queue[i].strict /\ queue[i].blocks \cap freed # {}
             THEN Drop /\ Store({"p"}, FALSE)
             ELSE /\ Store(Queued \cup {"p"}, ~FlushReplay /\ ord)
                  /\ queue' = <<>> /\ UNCHANGED err

\* opQueue.execute: landQueued, then queueOperation, which a drop fails. With
\* orderedHolds the state commits ordered behind the holds, so a crash that
\* keeps it keeps them; otherwise the state is durable on its own.
WriteState(x) == /\ phase[x] = "queued" /\ ~Owns(queue, x)
                 /\ phase' = [phase EXCEPT ![x] =
                                 IF err[x] THEN "failed" ELSE "written"]
                 /\ unflushed' = IF ord THEN {} ELSE unflushed
                 /\ UNCHANGED <<kind, pay, share, base, reg, err, writer, ext,
                                queue, durable, freed>>

Collect(b) == /\ b \notin freed /\ ~Held(b)
              /\ freed' = freed \cup {b}
              /\ UNCHANGED <<phase, kind, pay, share, base, reg, err, writer,
                             ext, queue, durable, unflushed>>

Crash == /\ phase' = [x \in Admissions |-> IF phase[x] \in {"written", "failed"}
                                           THEN phase[x] ELSE "lost"]
         /\ writer' = [x \in Admissions |-> FALSE]
         /\ ext' = FALSE
         /\ queue' = <<>>
         /\ durable' = durable \ unflushed
         /\ unflushed' = {}
         /\ UNCHANGED <<kind, pay, share, base, reg, err, freed>>

Step == \/ \E x \in Admissions : \/ Begin(x) \/ PayloadScope(x) \/ CandScope(x)
                                 \/ Depend(x) \/ LandTurn(x) \/ EndTurn(x)
                                 \/ WriteState(x) \/ CancelLand(x)
        \/ ReleaseExt \/ Land \/ BgLand \/ LandFails
        \/ \E b \in Blocks : Collect(b)
Landed(x) == phase[x] = "queued" /\ ~Owns(queue, x) /\ ~err[x]
\* A crash ends the run, and the next one replays the operation again.
Next == /\ \/ Step /\ UNCHANGED replayed
           \/ Crash /\ replayed' = FALSE
           \/ Replay
        /\ landed' = [x \in Admissions |-> landed[x] \/ Landed(x)]
        /\ ord' = ord
Spec == Init /\ [][Next]_vars

\* A durable state names only blocks the store still has.
DurableStateHolds == \A x \in Admissions : phase[x] = "written" => Graph(x) \cap freed = {}

\* A durable candidate root names only blocks the store still has.
DurableGraphWhole == \A x \in Admissions : C[x] \in durable => Graph(x) \cap freed = {}

\* A payload a replayed operation's hold covers is never freed.
ReplayedHolds == replayed => "p" \notin freed

\* A power loss after the replay keeps that hold, as it keeps the operation.
ReplayedDurable == replayed => "p" \in durable \ unflushed

\* A drop never fails an owner whose moves all landed: it relies only on
\* durable roots, so its state write proceeds.
LandedKept == \A x \in Admissions : landed[x] => ~err[x]

\* An admission no drop failed keeps its own blocks until its state is written,
\* so none fails because the stage holding them ended first. An outside stage
\* that holds p may end at any time, and the strict move then refuses the write.
OwnBlocksKept == \A x \in Admissions :
  phase[x] \in Turn \cup {"queued"} /\ ~err[x] => Own(x) \cap freed = {}
====

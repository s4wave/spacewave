---- MODULE CloudPublicationLanes ----
EXTENDS Naturals, FiniteSets
(* cloud-publication-lanes.go: the obligations one mounted SharedObject owes
   the cloud, and the upload queue that fences them. Each accepted operation
   is its own obligation in the operation lane; the newest local checkpoint is
   the one obligation in the checkpoint lane. Neither lane waits on the other.

   The upload queue assigns each newly marked block the next insertion
   sequence. Acceptance marks the work's blocks, then records as its fence the
   queue's last sequence and epoch. The low watermark is the lowest queued
   sequence, or last+1 when the queue is empty; an obligation is ready once its
   fence is below the low watermark of a queue of its epoch, or its fence is
   zero. A reset rebuilds the queue under a new epoch with every block not yet
   uploaded, in an order the model leaves free, as a rebuild from the block
   store would.

   A pass captures the lanes and reads the queue's last sequence (derived),
   stores derived as the fence of each captured obligation whose fence is
   unknown or from another epoch, reads the watermark (mark), then posts the
   ready checkpoint and the ready prefix of the operation lane against mark.
   A held corrupt block never uploads until repaired. The cloud may refuse a
   checkpoint, which leaves it pending and must not hold the operation lane.
   A delivered send may lose its acknowledgment, and a restart reverts
   in-flight states; a restart across a switch flip loses every fence. An
   operation leaves its lane by its own acknowledgment or as Superseded once a
   checkpoint the cloud accepted covers it, even while it is in flight. *)
CONSTANTS MaxCk, MaxReset
Ops == {"o1", "o2", "o3"}
\* Idx: acceptance order. Accept takes operations in this order.
Idx(o) == CASE o = "o1" -> 1 [] o = "o2" -> 2 [] OTHER -> 3
Blocks == {"b1", "b2"}
\* Deps: the blocks each operation's body references.
Deps(o) == CASE o = "o1" -> {"b1"}
             [] o = "o2" -> {"b2"}
             [] OTHER -> {"b1", "b2"}
DepsOf(S) == UNION {Deps(o) : o \in S}
Seqs == 0..2
Lives == {"pending", "publishing"}
States == {"none", "acked", "superseded"} \cup Lives
Min(S) == CHOOSE x \in S : \A y \in S : x <= y

\* st, known, fence, fep: each operation obligation's state and Deps.
\* q, up, held, last, epoch: each block's queued sequence (0 when absent),
\*   whether the cloud holds it, the held blocks, and the queue's summary.
\* ck: the checkpoint lane; ckSent, ckCover: the generation and cover of its
\*   unacknowledged send; ckRefused: the cloud refused a checkpoint.
\* inflight: the operations of the one unacknowledged operation send.
\* remoteOps, remoteRefs, remoteCover: what the cloud accepted.
\* phase, capt, captGen, dLast, dEpoch, mLow, mEpoch: the pass in progress.
VARIABLES st, known, fence, fep, q, up, held, last, epoch,
          ck, ckSent, ckCover, ckDelivered, ckRefused, inflight, delivered,
          remoteOps, remoteRefs, remoteCover,
          phase, capt, captGen, dLast, dEpoch, mLow, mEpoch
opVars == <<st, known, fence, fep>>
queueVars == <<q, up, held, last, epoch>>
ckVars == <<ck, ckSent, ckCover, ckDelivered, ckRefused>>
sendVars == <<inflight, delivered>>
remoteVars == <<remoteOps, remoteRefs, remoteCover>>
passVars == <<phase, capt, captGen, dLast, dEpoch, mLow, mEpoch>>
vars == <<opVars, queueVars, ckVars, sendVars, remoteVars, passVars>>
\* NoCk, NoPass: the idle values, kept canonical to bound the state space.
NoCk(gen) == [state |-> "none", gen |-> gen, cover |-> {}, known |-> FALSE, fence |-> 0, fep |-> 0]
NoPass ==
  /\ capt' = {}
  /\ captGen' = 0
  /\ dLast' = 0
  /\ dEpoch' = 0
  /\ mLow' = 1
  /\ mEpoch' = 0

Queued == {b \in Blocks : q[b] # 0}
Low == IF Queued = {} THEN last + 1 ELSE Min({q[b] : b \in Queued})
\* FenceCurrent: the fence bounds the work against the queue of epoch e.
FenceCurrent(k, f, fe, e) == k /\ (f = 0 \/ fe = e)
ReadyOp(o) == FenceCurrent(known[o], fence[o], fep[o], mEpoch) /\ fence[o] < mLow
ReadyCk == FenceCurrent(ck.known, ck.fence, ck.fep, mEpoch) /\ ck.fence < mLow
Lane == {o \in Ops : st[o] = "pending"}
ReadyPrefix == {o \in Lane : \A p \in Lane : Idx(p) <= Idx(o) => ReadyOp(p)}
\* Renumber(S, lo, hi): queue positions giving each block of S its own
\* sequence in lo..hi and leaving every other block as it is.
Renumber(S, lo, hi) ==
  {f \in [Blocks -> Seqs] :
     /\ \A b \in S : f[b] \in lo..hi
     /\ \A b \in Blocks \ S : f[b] = q[b]
     /\ \A b, c \in S : b # c => f[b] # f[c]}

TypeOK ==
  /\ st \in [Ops -> States]
  /\ known \in [Ops -> BOOLEAN]
  /\ fence \in [Ops -> Seqs]
  /\ fep \in [Ops -> 0..MaxReset]
  /\ q \in [Blocks -> Seqs]
  /\ up \in [Blocks -> BOOLEAN]
  /\ held \subseteq Blocks
  /\ last \in Seqs
  /\ epoch \in 0..MaxReset
  /\ ck \in [state : {"none"} \cup Lives, gen : 0..MaxCk, cover : SUBSET Ops,
             known : BOOLEAN, fence : Seqs, fep : 0..MaxReset]
  /\ ckSent \in 0..MaxCk
  /\ ckCover \subseteq Ops
  /\ ckDelivered \in BOOLEAN
  /\ ckRefused \in BOOLEAN
  /\ inflight \subseteq Ops
  /\ delivered \in BOOLEAN
  /\ remoteOps \subseteq Ops
  /\ remoteRefs \subseteq Blocks
  /\ remoteCover \subseteq Ops
  /\ phase \in {"idle", "captured", "derived", "marked"}
  /\ capt \subseteq Ops
  /\ captGen \in 0..MaxCk
  /\ dLast \in Seqs
  /\ dEpoch \in 0..MaxReset
  /\ mLow \in 1..3
  /\ mEpoch \in 0..MaxReset

Init ==
  /\ st = [o \in Ops |-> "none"]
  /\ known = [o \in Ops |-> FALSE]
  /\ fence = [o \in Ops |-> 0]
  /\ fep = [o \in Ops |-> 0]
  /\ q = [b \in Blocks |-> 0]
  /\ up = [b \in Blocks |-> FALSE]
  /\ held = {}
  /\ last = 0
  /\ epoch = 0
  /\ ck = NoCk(0)
  /\ ckSent = 0
  /\ ckCover = {}
  /\ ckDelivered = FALSE
  /\ ckRefused = FALSE
  /\ inflight = {}
  /\ delivered = FALSE
  /\ remoteOps = {}
  /\ remoteRefs = {}
  /\ remoteCover = {}
  /\ phase = "idle"
  /\ capt = {}
  /\ captGen = 0
  /\ dLast = 0
  /\ dEpoch = 0
  /\ mLow = 1
  /\ mEpoch = 0

\* Accept marks the operation's new blocks, then records its fence.
Accept(o) ==
  LET new == {b \in Deps(o) : q[b] = 0 /\ ~up[b]}
      next == last + Cardinality(new)
  IN /\ st[o] = "none"
     /\ \A p \in Ops : Idx(p) < Idx(o) => st[p] # "none"
     /\ q' \in Renumber(new, last + 1, next)
     /\ last' = next
     /\ st' = [st EXCEPT ![o] = "pending"]
     /\ known' = [known EXCEPT ![o] = TRUE]
     /\ fence' = [fence EXCEPT ![o] = next]
     /\ fep' = [fep EXCEPT ![o] = epoch]
     /\ UNCHANGED <<up, held, epoch, ckVars, sendVars, remoteVars, passVars>>

\* Upload pushes one queued block that is not held.
Upload(b) ==
  /\ q[b] # 0
  /\ b \notin held
  /\ up' = [up EXCEPT ![b] = TRUE]
  /\ q' = [q EXCEPT ![b] = 0]
  /\ UNCHANGED <<opVars, held, last, epoch, ckVars, sendVars, remoteVars, passVars>>

\* Hold makes a queued block unreadable; Repair writes it again intact.
Hold(b) ==
  /\ q[b] # 0
  /\ held' = held \cup {b}
  /\ UNCHANGED <<opVars, q, up, last, epoch, ckVars, sendVars, remoteVars, passVars>>
Repair(b) ==
  /\ b \in held
  /\ held' = held \ {b}
  /\ UNCHANGED <<opVars, q, up, last, epoch, ckVars, sendVars, remoteVars, passVars>>

\* Reset rebuilds the queue under a new epoch, in any order.
Reset ==
  /\ epoch < MaxReset
  /\ q' \in Renumber(Queued, 1, Cardinality(Queued))
  /\ last' = Cardinality(Queued)
  /\ epoch' = epoch + 1
  /\ UNCHANGED <<opVars, up, held, ckVars, sendVars, remoteVars, passVars>>

\* LocalCheckpoint replaces the checkpoint lane with the newest adoption.
LocalCheckpoint ==
  /\ ck.gen < MaxCk
  /\ ck' = [state |-> "pending", gen |-> ck.gen + 1, cover |-> {o \in Ops : st[o] # "none"},
            known |-> TRUE, fence |-> last, fep |-> epoch]
  /\ UNCHANGED <<opVars, queueVars, ckSent, ckCover, ckDelivered, ckRefused, sendVars, remoteVars, passVars>>

\* Capture snapshots the lanes, then reads the queue's last sequence.
Capture ==
  /\ phase = "idle"
  /\ phase' = "captured"
  /\ capt' = Lane
  /\ captGen' = IF ck.state = "none" THEN 0 ELSE ck.gen
  /\ dLast' = last
  /\ dEpoch' = epoch
  /\ UNCHANGED <<opVars, queueVars, ckVars, sendVars, remoteVars, mLow, mEpoch>>

\* Derive stores derived as the fence of each captured obligation whose fence
\* is unknown or from another epoch, matching obligations by identity.
Stale(k, f, fe) == ~FenceCurrent(k, f, fe, dEpoch)
Derive ==
  /\ phase = "captured"
  /\ phase' = "derived"
  /\ LET re(o) == o \in capt /\ st[o] \in Lives /\ Stale(known[o], fence[o], fep[o])
     IN /\ known' = [o \in Ops |-> IF re(o) THEN TRUE ELSE known[o]]
        /\ fence' = [o \in Ops |-> IF re(o) THEN dLast ELSE fence[o]]
        /\ fep' = [o \in Ops |-> IF re(o) THEN dEpoch ELSE fep[o]]
  /\ ck' = IF ck.state # "none" /\ ck.gen = captGen /\ Stale(ck.known, ck.fence, ck.fep)
           THEN [ck EXCEPT !.known = TRUE, !.fence = dLast, !.fep = dEpoch]
           ELSE ck
  /\ UNCHANGED <<st, queueVars, ckSent, ckCover, ckDelivered, ckRefused, sendVars, remoteVars,
                 capt, captGen, dLast, dEpoch, mLow, mEpoch>>

\* ReadMark reads the watermark after the flush.
ReadMark ==
  /\ phase = "derived"
  /\ phase' = "marked"
  /\ mLow' = Low
  /\ mEpoch' = epoch
  /\ UNCHANGED <<opVars, queueVars, ckVars, sendVars, remoteVars, capt, captGen, dLast, dEpoch>>

\* EndPass ends the pass once nothing it sent is outstanding.
EndPass ==
  /\ phase # "idle"
  /\ inflight = {}
  /\ ckSent = 0
  /\ phase' = "idle"
  /\ NoPass
  /\ UNCHANGED <<opVars, queueVars, ckVars, sendVars, remoteVars>>

\* CkSend posts the ready checkpoint.
CkSend ==
  /\ phase = "marked"
  /\ ck.state = "pending"
  /\ ckSent = 0
  /\ ReadyCk
  /\ ck' = [ck EXCEPT !.state = "publishing"]
  /\ ckSent' = ck.gen
  /\ ckCover' = ck.cover
  /\ ckDelivered' = FALSE
  /\ UNCHANGED <<opVars, queueVars, ckRefused, sendVars, remoteVars, passVars>>

\* CkDeliver is the cloud accepting the checkpoint it was sent.
CkDeliver ==
  /\ ckSent # 0
  /\ ~ckDelivered
  /\ ckDelivered' = TRUE
  /\ remoteCover' = remoteCover \cup ckCover
  /\ remoteRefs' = remoteRefs \cup DepsOf(ckCover)
  /\ UNCHANGED <<opVars, queueVars, ck, ckSent, ckCover, ckRefused, sendVars, remoteOps, passVars>>

\* CkRefuse is the cloud refusing the checkpoint, which stays pending.
CkRefuse ==
  /\ ckSent # 0
  /\ ~ckDelivered
  /\ ck' = IF ck.gen = ckSent THEN [ck EXCEPT !.state = "pending"] ELSE ck
  /\ ckSent' = 0
  /\ ckCover' = {}
  /\ ckRefused' = TRUE
  /\ UNCHANGED <<opVars, queueVars, ckDelivered, sendVars, remoteVars, passVars>>

\* CkAck clears the lane only when it still holds the sent generation, and
\* supersedes the operations the sent checkpoint covers.
CkAck ==
  /\ ckSent # 0
  /\ ckDelivered
  /\ ck' = IF ck.gen = ckSent THEN NoCk(ck.gen) ELSE ck
  /\ st' = [o \in Ops |-> IF o \in ckCover /\ st[o] \in Lives THEN "superseded" ELSE st[o]]
  /\ ckSent' = 0
  /\ ckCover' = {}
  /\ ckDelivered' = FALSE
  /\ UNCHANGED <<known, fence, fep, queueVars, ckRefused, sendVars, remoteVars, passVars>>

\* SendOps posts the ready prefix of the operation lane.
SendOps ==
  /\ phase = "marked"
  /\ inflight = {}
  /\ ReadyPrefix # {}
  /\ inflight' = ReadyPrefix
  /\ st' = [o \in Ops |-> IF o \in ReadyPrefix THEN "publishing" ELSE st[o]]
  /\ delivered' = FALSE
  /\ UNCHANGED <<known, fence, fep, queueVars, ckVars, remoteVars, passVars>>

\* DeliverOps is the cloud accepting the batch.
DeliverOps ==
  /\ inflight # {}
  /\ ~delivered
  /\ delivered' = TRUE
  /\ remoteOps' = remoteOps \cup inflight
  /\ remoteRefs' = remoteRefs \cup DepsOf(inflight)
  /\ UNCHANGED <<opVars, queueVars, ckVars, inflight, remoteCover, passVars>>

\* AckOps removes the operations the acknowledged batch carried.
AckOps ==
  /\ inflight # {}
  /\ delivered
  /\ st' = [o \in Ops |-> IF o \in inflight /\ st[o] = "publishing" THEN "acked" ELSE st[o]]
  /\ inflight' = {}
  /\ delivered' = FALSE
  /\ UNCHANGED <<known, fence, fep, queueVars, ckVars, remoteVars, passVars>>

\* Supersede removes an operation a cloud-accepted checkpoint covers, as a
\* verified cloud snapshot does, even while its post is in flight.
Supersede(o) ==
  /\ st[o] \in Lives
  /\ o \in remoteCover
  /\ st' = [st EXCEPT ![o] = "superseded"]
  /\ UNCHANGED <<known, fence, fep, queueVars, ckVars, sendVars, remoteVars, passVars>>

\* Restart drops the pass and in-flight sends; the stored lanes keep the
\* rest. A switch flip converts the lanes away and back, losing every fence.
Restart ==
  /\ st' = [o \in Ops |-> IF st[o] = "publishing" THEN "pending" ELSE st[o]]
  /\ \E flip \in BOOLEAN :
       /\ known' = [o \in Ops |-> known[o] /\ ~flip]
       /\ ck' = [ck EXCEPT !.state = IF @ = "publishing" THEN "pending" ELSE @,
                           !.known = @ /\ ~flip]
  /\ inflight' = {}
  /\ delivered' = FALSE
  /\ ckSent' = 0
  /\ ckCover' = {}
  /\ ckDelivered' = FALSE
  /\ phase' = "idle"
  /\ NoPass
  /\ UNCHANGED <<fence, fep, queueVars, ckRefused, remoteVars>>

Next ==
  \/ \E o \in Ops : Accept(o) \/ Supersede(o)
  \/ \E b \in Blocks : Upload(b) \/ Hold(b) \/ Repair(b)
  \/ Reset \/ LocalCheckpoint
  \/ Capture \/ Derive \/ ReadMark \/ EndPass
  \/ CkSend \/ CkDeliver \/ CkRefuse \/ CkAck
  \/ SendOps \/ DeliverOps \/ AckOps
  \/ Restart

Spec == Init /\ [][Next]_vars

\* BytesBeforeRefs: the cloud holds every block an accepted reference names.
BytesBeforeRefs == remoteRefs \subseteq {b \in Blocks : up[b]}

\* AckOnlySent: an operation acknowledged was carried by an accepted send, so
\* an older acknowledgment never erases work accepted after its send.
AckOnlySent == \A o \in Ops : st[o] = "acked" => o \in remoteOps

\* LocalCheckpointKeepsOps: only a cloud-accepted checkpoint supersedes work.
LocalCheckpointKeepsOps == \A o \in Ops : st[o] = "superseded" => o \in remoteCover

\* UnknownWaits: an obligation whose Deps are unknown is never posted.
UnknownWaits ==
  /\ \A o \in Ops : st[o] = "publishing" => known[o]
  /\ ck.state = "publishing" => ck.known

\* StaleFenceRederived: once a pass derives, every captured obligation has a
\* fence for the queue it read, so none waits on a reset queue forever.
StaleFenceRederived ==
  phase \in {"derived", "marked"} =>
    /\ \A o \in capt : st[o] \in Lives => FenceCurrent(known[o], fence[o], fep[o], dEpoch)
    /\ (ck.state # "none" /\ ck.gen = captGen) => FenceCurrent(ck.known, ck.fence, ck.fep, dEpoch)

\* LanesIndependent: a ready operation prefix posts whatever the checkpoint
\* lane or a held block does.
LanesIndependent ==
  (phase = "marked" /\ inflight = {} /\ ReadyPrefix # {}) => ENABLED SendOps

\* AuthorOrder: the cloud receives an operation only after every operation
\* accepted before it was received or superseded.
AuthorOrder ==
  \A o, p \in Ops : o \in remoteOps /\ Idx(p) < Idx(o) => p \in remoteOps \cup remoteCover

\* NoLostWork: every accepted operation is pending or held by the cloud.
NoLostWork ==
  \A o \in Ops : st[o] # "none" =>
    st[o] \in Lives \/ o \in remoteOps \/ o \in remoteCover
====

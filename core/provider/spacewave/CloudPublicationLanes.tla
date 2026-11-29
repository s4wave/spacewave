---- MODULE CloudPublicationLanes ----
EXTENDS Naturals, FiniteSets
(* cloud-publication-lanes.go: the obligations one mounted SharedObject owes
   the cloud. Each accepted operation is its own obligation in the operation
   lane; the newest local checkpoint is the one obligation in the checkpoint
   lane. Neither lane waits on the other.
   An obligation records its dependency roots at acceptance, or none when they
   are unknown, as for work migrated from the aggregate publication. A walk
   outside the writer resolves known roots against the blocks the cloud holds:
   it waits for the bytes of every missing block and becomes Ready only when
   the cloud holds them all. Sending moves an obligation to Publishing; the
   acknowledgment of a send removes only the obligations that send carried.
   A local checkpoint changes only the checkpoint lane. An operation leaves its
   lane by its own acknowledgment or as Superseded once a checkpoint the cloud
   accepted covers it.
   The cloud and the network are the environment: a delivered send may lose
   its acknowledgment, and a restart reverts in-flight states to the state
   before them, since the stored lanes keep only Retained, Waiting and Ready. *)
CONSTANTS MaxCk
Ops == {"o1", "o2", "o3"}
Blocks == {"b1", "b2"}
\* Deps: the dependency roots each operation's body references.
Deps(o) == CASE o = "o1" -> {"b1"}
             [] o = "o2" -> {"b2"}
             [] OTHER -> {"b1", "b2"}
DepsOf(S) == UNION {Deps(o) : o \in S}
Pending == {"retained", "resolving", "waiting", "ready", "publishing"}
States == {"none", "acked", "superseded"} \cup Pending
CkStates == {"none", "retained", "resolving", "waiting", "ready", "publishing"}
\* st: each operation obligation's state; known: its roots are recorded.
\* blk: whether the cloud holds each block's bytes.
\* inflight: the operations of the one unacknowledged operation send.
\* remoteOps, remoteRefs: what the cloud accepted and the blocks it references.
\* ck: the checkpoint lane; ckSent: the generation of its unacknowledged send.
\* remoteCover: the operations a checkpoint the cloud accepted covers.
VARIABLES st, known, blk, inflight, delivered, remoteOps, remoteRefs, ck, ckSent, ckDelivered, remoteCover
vars == <<st, known, blk, inflight, delivered, remoteOps, remoteRefs, ck, ckSent, ckDelivered, remoteCover>>
Uploaded == {b \in Blocks : blk[b] = "uploaded"}

TypeOK ==
  /\ st \in [Ops -> States]
  /\ known \in [Ops -> BOOLEAN]
  /\ blk \in [Blocks -> {"dirty", "uploaded"}]
  /\ inflight \subseteq Ops
  /\ delivered \in BOOLEAN
  /\ remoteOps \subseteq Ops
  /\ remoteRefs \subseteq Blocks
  /\ ck \in [state : CkStates, cover : SUBSET Ops, gen : 0..MaxCk]
  /\ ckSent \in 0..MaxCk
  /\ ckDelivered \in BOOLEAN
  /\ remoteCover \subseteq Ops

Init ==
  /\ st = [o \in Ops |-> "none"]
  /\ known = [o \in Ops |-> FALSE]
  /\ blk = [b \in Blocks |-> "dirty"]
  /\ inflight = {}
  /\ delivered = FALSE
  /\ remoteOps = {}
  /\ remoteRefs = {}
  /\ ck = [state |-> "none", cover |-> {}, gen |-> 0]
  /\ ckSent = 0
  /\ ckDelivered = FALSE
  /\ remoteCover = {}

\* Accept records an operation with its roots, or with unknown roots.
Accept(o) ==
  /\ st[o] = "none"
  /\ st' = [st EXCEPT ![o] = "retained"]
  /\ known' \in {[known EXCEPT ![o] = k] : k \in BOOLEAN}
  /\ UNCHANGED <<blk, inflight, delivered, remoteOps, remoteRefs, ck, ckSent, ckDelivered, remoteCover>>

\* Learn derives an unknown obligation's roots from its stored body.
Learn(o) ==
  /\ st[o] \in Pending
  /\ ~known[o]
  /\ known' = [known EXCEPT ![o] = TRUE]
  /\ UNCHANGED <<st, blk, inflight, delivered, remoteOps, remoteRefs, ck, ckSent, ckDelivered, remoteCover>>

\* Resolve starts the reachability walk of an obligation with known roots.
Resolve(o) ==
  /\ st[o] = "retained"
  /\ known[o]
  /\ st' = [st EXCEPT ![o] = "resolving"]
  /\ UNCHANGED <<known, blk, inflight, delivered, remoteOps, remoteRefs, ck, ckSent, ckDelivered, remoteCover>>

\* Walk ends the walk: Ready when the cloud holds every root's bytes.
Walk(o) ==
  /\ st[o] = "resolving"
  /\ st' = [st EXCEPT ![o] = IF Deps(o) \subseteq Uploaded THEN "ready" ELSE "waiting"]
  /\ UNCHANGED <<known, blk, inflight, delivered, remoteOps, remoteRefs, ck, ckSent, ckDelivered, remoteCover>>

\* Upload pushes one block's bytes through the upload pipeline.
Upload(b) ==
  /\ blk[b] = "dirty"
  /\ blk' = [blk EXCEPT ![b] = "uploaded"]
  /\ UNCHANGED <<st, known, inflight, delivered, remoteOps, remoteRefs, ck, ckSent, ckDelivered, remoteCover>>

\* Wake reruns the walk of a waiting obligation after an upload commits.
Wake(o) ==
  /\ st[o] = "waiting"
  /\ st' = [st EXCEPT ![o] = "resolving"]
  /\ UNCHANGED <<known, blk, inflight, delivered, remoteOps, remoteRefs, ck, ckSent, ckDelivered, remoteCover>>

\* SendOps posts every Ready operation as one batch.
SendOps ==
  /\ inflight = {}
  /\ \E S \in SUBSET {o \in Ops : st[o] = "ready"} :
       /\ S # {}
       /\ inflight' = S
       /\ st' = [o \in Ops |-> IF o \in S THEN "publishing" ELSE st[o]]
  /\ delivered' = FALSE
  /\ UNCHANGED <<known, blk, remoteOps, remoteRefs, ck, ckSent, ckDelivered, remoteCover>>

\* DeliverOps is the cloud accepting the batch.
DeliverOps ==
  /\ inflight # {}
  /\ ~delivered
  /\ delivered' = TRUE
  /\ remoteOps' = remoteOps \cup inflight
  /\ remoteRefs' = remoteRefs \cup DepsOf(inflight)
  /\ UNCHANGED <<st, known, blk, inflight, ck, ckSent, ckDelivered, remoteCover>>

\* AckOps removes the operations the acknowledged batch carried.
AckOps ==
  /\ inflight # {}
  /\ delivered
  /\ st' = [o \in Ops |-> IF o \in inflight /\ st[o] = "publishing" THEN "acked" ELSE st[o]]
  /\ inflight' = {}
  /\ delivered' = FALSE
  /\ UNCHANGED <<known, blk, remoteOps, remoteRefs, ck, ckSent, ckDelivered, remoteCover>>

\* LocalCheckpoint replaces the checkpoint lane with the newest adoption.
LocalCheckpoint ==
  /\ ck.gen < MaxCk
  /\ ck' = [state |-> "retained", cover |-> {o \in Ops : st[o] # "none"}, gen |-> ck.gen + 1]
  /\ UNCHANGED <<st, known, blk, inflight, delivered, remoteOps, remoteRefs, ckSent, ckDelivered, remoteCover>>

\* CkResolve starts the checkpoint walk once every covered root is known.
CkResolve ==
  /\ ck.state = "retained"
  /\ \A o \in ck.cover : known[o]
  /\ ck' = [ck EXCEPT !.state = "resolving"]
  /\ UNCHANGED <<st, known, blk, inflight, delivered, remoteOps, remoteRefs, ckSent, ckDelivered, remoteCover>>

\* CkWalk ends the checkpoint walk.
CkWalk ==
  /\ ck.state = "resolving"
  /\ ck' = [ck EXCEPT !.state = IF DepsOf(ck.cover) \subseteq Uploaded THEN "ready" ELSE "waiting"]
  /\ UNCHANGED <<st, known, blk, inflight, delivered, remoteOps, remoteRefs, ckSent, ckDelivered, remoteCover>>

\* CkWake reruns a waiting checkpoint walk.
CkWake ==
  /\ ck.state = "waiting"
  /\ ck' = [ck EXCEPT !.state = "resolving"]
  /\ UNCHANGED <<st, known, blk, inflight, delivered, remoteOps, remoteRefs, ckSent, ckDelivered, remoteCover>>

\* CkSend posts the Ready checkpoint.
CkSend ==
  /\ ck.state = "ready"
  /\ ckSent = 0
  /\ ck' = [ck EXCEPT !.state = "publishing"]
  /\ ckSent' = ck.gen
  /\ ckDelivered' = FALSE
  /\ UNCHANGED <<st, known, blk, inflight, delivered, remoteOps, remoteRefs, remoteCover>>

\* CkDeliver is the cloud accepting the checkpoint it was sent.
CkDeliver ==
  /\ ckSent # 0
  /\ ~ckDelivered
  /\ ck.gen = ckSent
  /\ ckDelivered' = TRUE
  /\ remoteCover' = remoteCover \cup ck.cover
  /\ remoteRefs' = remoteRefs \cup DepsOf(ck.cover)
  /\ UNCHANGED <<st, known, blk, inflight, delivered, remoteOps, ck, ckSent>>

\* CkAck clears the lane only when it still holds the sent generation.
CkAck ==
  /\ ckSent # 0
  /\ ckDelivered
  /\ ck' = IF ck.gen = ckSent THEN [ck EXCEPT !.state = "none", !.cover = {}] ELSE ck
  /\ ckSent' = 0
  /\ ckDelivered' = FALSE
  /\ UNCHANGED <<st, known, blk, inflight, delivered, remoteOps, remoteRefs, remoteCover>>

\* Supersede removes an operation a cloud-accepted checkpoint covers.
Supersede(o) ==
  /\ st[o] \in Pending \ {"publishing"}
  /\ o \in remoteCover
  /\ st' = [st EXCEPT ![o] = "superseded"]
  /\ UNCHANGED <<known, blk, inflight, delivered, remoteOps, remoteRefs, ck, ckSent, ckDelivered, remoteCover>>

\* Restart drops in-flight sends and walks; the stored lanes keep the rest.
Restart ==
  /\ st' = [o \in Ops |-> IF st[o] \in {"publishing", "resolving"} THEN "retained" ELSE st[o]]
  /\ ck' = IF ck.state \in {"publishing", "resolving"} THEN [ck EXCEPT !.state = "retained"] ELSE ck
  /\ inflight' = {}
  /\ delivered' = FALSE
  /\ ckSent' = 0
  /\ ckDelivered' = FALSE
  /\ UNCHANGED <<known, blk, remoteOps, remoteRefs, remoteCover>>

Next ==
  \/ \E o \in Ops : Accept(o) \/ Learn(o) \/ Resolve(o) \/ Walk(o) \/ Wake(o) \/ Supersede(o)
  \/ \E b \in Blocks : Upload(b)
  \/ SendOps \/ DeliverOps \/ AckOps
  \/ LocalCheckpoint \/ CkResolve \/ CkWalk \/ CkWake \/ CkSend \/ CkDeliver \/ CkAck
  \/ Restart

Spec == Init /\ [][Next]_vars

\* BytesBeforeRefs: the cloud holds every block an accepted reference names.
BytesBeforeRefs == remoteRefs \subseteq Uploaded

\* AckOnlySent: an operation acknowledged was carried by an accepted send, so
\* an older acknowledgment never erases work accepted after its send.
AckOnlySent == \A o \in Ops : st[o] = "acked" => o \in remoteOps

\* LocalCheckpointKeepsOps: only a cloud-accepted checkpoint supersedes work.
LocalCheckpointKeepsOps == \A o \in Ops : st[o] = "superseded" => o \in remoteCover

\* UnknownWaits: an obligation whose roots are unknown does not get past
\* Retained, nor does a checkpoint covering it.
UnknownWaits ==
  \A o \in Ops : ~known[o] =>
    /\ st[o] \in {"none", "retained", "superseded"}
    /\ (o \in ck.cover => ck.state = "retained")

\* NoLostWork: every accepted operation is pending or held by the cloud.
NoLostWork ==
  \A o \in Ops : st[o] # "none" =>
    st[o] \in Pending \/ o \in remoteOps \/ o \in remoteCover
====

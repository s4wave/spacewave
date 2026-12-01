----------------------- MODULE CloudConfigPublication -----------------------
\* The config lane of a cloud Shared Object host: signed configuration
\* changes publish without the local writer, and the accepted state holds a
\* change only once the cloud committed it.
\*
\* Two local candidates sign against the accepted head under the writer,
\* release it, and take the config writer to queue. One durable intent is
\* held at a time. The publisher posts the queued intent once the local
\* operations accepted before it are in the cloud, outside every lock. A post
\* may commit after its reply is lost, after the host closed, or never; a
\* rival writer may commit first. A restart loads a queued intent as
\* reconciling, and reconciling reads the cloud chain: holding the candidate
\* accepts it, another change of its base is a conflict, and a base still at
\* the head queues it again.
\*
\* The accepted head and the verified chain are apart: a cloud snapshot moves
\* the head without the chain. An intent records whether it was ever sent
\* without a decided reply, so a refusal of a resent change is settled from
\* the chain. The server refuses a post before its head check when the
\* account is gated, the signer revoked, or the request invalid. One
\* candidate, Removal, removes the local writer: once the cloud holds it, the
\* peer can no longer post or read the chain, and its local operations can
\* never publish. Local operations carry lane ids, and a restart may renumber
\* the pending lane. A run may have the write barrier off, which leaves the
\* lane off; a host whose barrier is off still settles after it closed.
\*
\* Signatures, recovery envelopes, chain verification, the off-lane writers
\* and liveness are outside this model.
EXTENDS Naturals, Sequences, FiniteSets, TLC

CONSTANTS Candidates, Removal, MaxPosts, MaxGeneration

Heads == Candidates \cup {"g", "o"}
Undecided == {"Queued", "Reconciling"}
Refusals == {"Gated", "Revoked", "Rejected"}
Phases == {"None", "Accepted", "Conflict", "OutcomeUnknown"} \cup Undecided
          \cup Refusals
\* The phases in which the cloud may hold the intent without the host knowing.
MayDepart == Undecided \cup {"OutcomeUnknown"}
NoIntent == [cand |-> "none", phase |-> "None", sent |-> FALSE]

VARIABLES
    cloud,       \* committed config chain
    local,       \* verified chain, durable
    head,        \* accepted state's config head, durable
    intent,      \* durable pending change, and whether it was sent
    base,        \* the head each candidate signed against
    prereq,      \* the candidate queued behind the local operation
    opBefore,    \* the local operation was in the cloud when it committed
    pc,          \* caller progress
    outcome,     \* what each caller was told
    writer,      \* holder of writeMu
    cfgMu,       \* holder of configMu
    sending,     \* number of the post in flight, 0 for none
    posts,       \* posts made, which numbers each one
    net,         \* posts the server has not processed
    replies,     \* replies not yet delivered
    op,          \* the local operation: none, lane or cloud
    opLane,      \* the operation's lane id
    laneID,      \* the highest lane id assigned
    prereqLane,  \* the lane id the intent waits for
    rival,       \* a rival writer committed
    gate,        \* the server's refusal of every post, or none
    open,
    barrierOff,  \* this run has the write barrier off
    generation,
    lateInstall, \* a closed host installed a change
    unknownWrite, \* a persist failed after the cloud accepted the change
    stranded     \* a local operation was accepted after the removal committed

chain == <<cloud, local, head>>
lanes == <<op, opLane, laneID, prereqLane, opBefore>>
callers == <<base, prereq, pc, outcome, writer, cfgMu>>
wire == <<sending, posts, net, replies>>
env == <<rival, gate, open, barrierOff, generation>>
flags == <<lateInstall, unknownWrite, stranded>>
vars == <<chain, lanes, callers, wire, env, flags, intent>>

InSeq(s, x) == \E i \in 1..Len(s) : s[i] = x
Last(s) == s[Len(s)]
Max(a, b) == IF a >= b THEN a ELSE b
\* The prefix of s ending at x, or empty when s lacks x.
Upto(s, x) ==
    IF InSeq(s, x) THEN SubSeq(s, 1, CHOOSE i \in 1..Len(s) : s[i] = x)
    ELSE <<>>

\* The chain the accepted state holds: the verified chain, or the cloud's
\* prefix up to the head a snapshot moved it to.
AcceptedChain ==
    IF Len(local) >= Len(Upto(cloud, head)) THEN local ELSE Upto(cloud, head)
Accepted(c) == InSeq(AcceptedChain, c)
\* The held state recognizes c as applied only when the verified chain holds
\* it or c is the accepted head; a snapshot head past c does not.
Holds(c) == InSeq(local, c) \/ head = c

\* The callers use the lane, and the publisher runs, only with the barrier.
LaneOn == ~barrierOff
\* A host with the barrier off never marks itself closed, so its settles
\* still run after it ended.
Admits == open \/ barrierOff
\* The server refuses a post before its head check: a removed peer is
\* revoked.
Refusal == IF InSeq(cloud, Removal) THEN "Revoked" ELSE gate
\* A removed or revoked peer cannot read the chain.
ChainReadable == ~InSeq(cloud, Removal) /\ gate # "Revoked"
\* The held intent may have removed the local writer.
Departs == ~barrierOff /\ intent.cand = Removal /\ intent.phase \in MayDepart

\* What a caller is told of a decided phase.
Told(p) ==
    CASE p = "Accepted" -> "ok"
      [] p = "Conflict" -> "conflict"
      [] p \in Refusals -> "refused"
      [] OTHER -> "unknown"

\* An accepted change the held state refuses, as when a snapshot moved the
\* head past it, is settled from the chain.
Unapplied == [intent EXCEPT !.phase = "Reconciling", !.sent = TRUE]

Init ==
    /\ cloud = <<"g">>
    /\ local = <<"g">>
    /\ head = "g"
    /\ intent = NoIntent
    /\ base = [c \in Candidates |-> "none"]
    /\ prereq = [c \in Candidates |-> FALSE]
    /\ opBefore = [c \in Candidates |-> FALSE]
    /\ pc = [c \in Candidates |-> "idle"]
    /\ outcome = [c \in Candidates |-> "none"]
    /\ writer = "none"
    /\ cfgMu = "none"
    /\ sending = 0
    /\ posts = 0
    /\ net = {}
    /\ replies = {}
    /\ op = "none"
    /\ opLane = 0
    /\ laneID = 0
    /\ prereqLane = 0
    /\ rival = FALSE
    /\ gate = "none"
    /\ open = TRUE
    /\ barrierOff \in BOOLEAN
    /\ generation = 1
    /\ lateInstall = FALSE
    /\ unknownWrite = FALSE
    /\ stranded = FALSE

\* Under writeMu the candidate reads the accepted head and signs against it.
Sign(c) ==
    /\ open /\ LaneOn /\ pc[c] = "idle" /\ writer = "none"
    /\ writer' = c /\ base' = [base EXCEPT ![c] = head]
    /\ pc' = [pc EXCEPT ![c] = "signed"]
    /\ UNCHANGED <<chain, lanes, prereq, outcome, cfgMu, wire, env, flags,
                   intent>>

\* It releases writeMu before preparing envelopes and publishing.
ReleaseWriter(c) ==
    /\ pc[c] = "signed" /\ writer = c
    /\ writer' = "none" /\ pc' = [pc EXCEPT ![c] = "prepared"]
    /\ UNCHANGED <<chain, lanes, base, prereq, outcome, cfgMu, wire, env,
                   flags, intent>>

TakeConfigWriter(c) ==
    /\ open /\ pc[c] = "prepared" /\ cfgMu = "none"
    /\ cfgMu' = c /\ pc' = [pc EXCEPT ![c] = "held"]
    /\ UNCHANGED <<chain, lanes, base, prereq, outcome, writer, wire, env,
                   flags, intent>>

\* Once no change is undecided, compare the base with the verified head. A
\* base at the accepted head that the verified chain lacks syncs the chain
\* first. A departing writer queues nothing; otherwise the intent is stored
\* behind the lanes assigned before it.
Queue(c) ==
    /\ open /\ pc[c] = "held" /\ intent.phase \notin Undecided
    /\ LET synced == base[c] # Last(local) /\ base[c] = head /\ ChainReadable
           verified == IF synced THEN cloud ELSE local
       IN
       /\ local' = verified
       /\ head' = IF synced THEN Last(cloud) ELSE head
       /\ IF Departs
          THEN /\ outcome' = [outcome EXCEPT ![c] = "departing"]
               /\ pc' = [pc EXCEPT ![c] = "done"] /\ cfgMu' = "none"
               /\ UNCHANGED <<intent, prereq, prereqLane>>
          ELSE IF base[c] = Last(verified)
          THEN /\ intent' = [cand |-> c, phase |-> "Queued", sent |-> FALSE]
               /\ prereq' = [prereq EXCEPT ![c] = (op = "lane")]
               /\ prereqLane' = laneID
               /\ pc' = [pc EXCEPT ![c] = "waiting"]
               /\ UNCHANGED <<outcome, cfgMu>>
          ELSE /\ outcome' = [outcome EXCEPT ![c] =
                     IF base[c] = head THEN "behind"
                     ELSE "stale"]
               /\ pc' = [pc EXCEPT ![c] = "done"] /\ cfgMu' = "none"
               /\ UNCHANGED <<intent, prereq, prereqLane>>
    /\ UNCHANGED <<cloud, op, opLane, laneID, opBefore, base, writer, wire,
                   env, flags>>

\* The caller learns the decision, or an unknown outcome once its host ends.
Await(c) ==
    /\ pc[c] = "waiting"
    /\ \/ /\ open /\ intent.cand = c /\ intent.phase \notin Undecided
          /\ outcome' = [outcome EXCEPT ![c] = Told(intent.phase)]
       \/ /\ ~open
          /\ outcome' = [outcome EXCEPT ![c] = "unknown"]
    /\ pc' = [pc EXCEPT ![c] = "done"] /\ cfgMu' = "none"
    /\ UNCHANGED <<chain, lanes, base, prereq, writer, wire, env, flags,
                   intent>>

\* A caller's deadline ends its wait: before its change is stored it failed,
\* after that the outcome is unknown.
Timeout(c) ==
    /\ open /\ pc[c] \in {"held", "waiting"}
    /\ outcome' = [outcome EXCEPT ![c] =
           IF pc[c] = "held" THEN "failed" ELSE "unknown"]
    /\ pc' = [pc EXCEPT ![c] = "done"] /\ cfgMu' = "none"
    /\ UNCHANGED <<chain, lanes, base, prereq, writer, wire, env, flags,
                   intent>>

\* A caller of an ended host stops with an unknown outcome.
Abort(c) ==
    /\ ~open /\ pc[c] \in {"signed", "prepared", "held"}
    /\ outcome' = [outcome EXCEPT ![c] = "unknown"]
    /\ pc' = [pc EXCEPT ![c] = "done"]
    /\ writer' = IF writer = c THEN "none" ELSE writer
    /\ cfgMu' = IF cfgMu = c THEN "none" ELSE cfgMu
    /\ UNCHANGED <<chain, lanes, base, prereq, wire, env, flags, intent>>

\* The publisher posts the retained request outside every lock, once every
\* lane up to the intent's prerequisite is in the cloud.
Post ==
    /\ open /\ LaneOn /\ sending = 0 /\ posts < MaxPosts
    /\ intent.phase = "Queued"
    /\ ~(op = "lane" /\ opLane <= prereqLane)
    /\ posts' = posts + 1 /\ sending' = posts + 1
    /\ net' = net \cup {[cand |-> intent.cand, n |-> posts + 1]}
    /\ UNCHANGED <<chain, lanes, base, prereq, pc, outcome, writer, cfgMu,
                   replies, env, flags, intent>>

\* The server refuses a post before its head check, else commits one whose
\* base is its head and reports a conflict for the rest. It may process a
\* post after the host closed.
Serve(p) ==
    /\ p \in net
    /\ net' = net \ {p}
    /\ IF Refusal # "none"
       THEN /\ replies' = replies \cup {[n |-> p.n, res |-> Refusal]}
            /\ UNCHANGED <<cloud, opBefore>>
       ELSE IF Last(cloud) = base[p.cand]
       THEN /\ cloud' = Append(cloud, p.cand)
            /\ opBefore' = [opBefore EXCEPT ![p.cand] = (op = "cloud")]
            /\ replies' = replies \cup {[n |-> p.n, res |-> "ok"]}
       ELSE /\ replies' = replies \cup {[n |-> p.n, res |-> "conflict"]}
            /\ UNCHANGED <<cloud, opBefore>>
    /\ UNCHANGED <<local, head, op, opLane, laneID, prereqLane, callers,
                   sending, posts, env, flags, intent>>

\* A reply reaches only the request that sent it. Success installs the
\* change and settles the intent in one durable write; a change the held
\* state already holds settles accepted; one a snapshot head moved past
\* reconciles from the chain.
ReplyOk(r) ==
    /\ r \in replies /\ r.res = "ok" /\ Admits /\ r.n = sending
    /\ replies' = replies \ {r} /\ sending' = 0
    /\ IF Holds(intent.cand)
       THEN /\ intent' = [intent EXCEPT !.phase = "Accepted"]
            /\ UNCHANGED <<local, head, lateInstall>>
       ELSE IF head = base[intent.cand]
       THEN /\ local' = Append(Upto(cloud, head), intent.cand)
            /\ head' = intent.cand
            /\ intent' = [intent EXCEPT !.phase = "Accepted"]
            /\ lateInstall' = (lateInstall \/ ~open)
       ELSE /\ intent' = Unapplied
            /\ UNCHANGED <<local, head, lateInstall>>
    /\ UNCHANGED <<cloud, lanes, callers, posts, net, env, unknownWrite,
                   stranded>>

\* The persist of an accepted change fails, and may have stored it: the
\* host ends with the intent as stored, and the next mount settles it.
PersistFails(r) ==
    /\ r \in replies /\ r.n = sending /\ r.res = "ok" /\ Admits
    /\ ~Holds(intent.cand) /\ head = base[intent.cand]
    /\ replies' = replies \ {r} /\ sending' = 0
    /\ open' = FALSE /\ unknownWrite' = TRUE
    /\ UNCHANGED intent
    /\ UNCHANGED <<chain, lanes, callers, posts, net, rival, gate, barrierOff,
                   generation, lateInstall, stranded>>

\* A conflict may follow an earlier copy's commit: the chain decides.
ReplyConflict(r) ==
    /\ r \in replies /\ r.res = "conflict" /\ Admits /\ r.n = sending
    /\ replies' = replies \ {r} /\ sending' = 0
    /\ intent' = [intent EXCEPT !.phase = "Reconciling", !.sent = TRUE]
    /\ UNCHANGED <<chain, lanes, callers, posts, net, env, flags>>

\* A refusal decides a change never sent. The cloud may hold a sent one, so
\* the chain decides it, and a peer that cannot read the chain cannot know.
ReplyRefused(r) ==
    /\ r \in replies /\ r.res \in Refusals /\ Admits /\ r.n = sending
    /\ replies' = replies \ {r} /\ sending' = 0
    /\ IF ~intent.sent
       THEN /\ intent' = [intent EXCEPT !.phase = r.res]
            /\ UNCHANGED <<local, head>>
       ELSE IF ~ChainReadable
       THEN /\ intent' = [intent EXCEPT !.phase = "OutcomeUnknown"]
            /\ UNCHANGED <<local, head>>
       ELSE /\ local' = cloud /\ head' = Last(cloud)
            /\ intent' = [intent EXCEPT !.phase =
                   IF InSeq(cloud, intent.cand) THEN "Accepted"
                   ELSE IF Last(cloud) = base[intent.cand] THEN r.res
                   ELSE "Conflict"]
    /\ UNCHANGED <<cloud, lanes, callers, posts, net, env, flags>>

\* A reply is lost, or the request fails without one: the outcome is unknown.
LoseReply ==
    /\ Admits /\ sending # 0
    /\ sending' = 0
    /\ intent' = [intent EXCEPT !.phase = "Reconciling", !.sent = TRUE]
    /\ replies' = {r \in replies : r.n # sending}
    /\ UNCHANGED <<chain, lanes, callers, posts, net, env, flags>>

\* A reply for a request no one is waiting on is dropped.
DropReply(r) ==
    /\ r \in replies /\ r.n # sending
    /\ replies' = replies \ {r}
    /\ UNCHANGED <<chain, lanes, callers, sending, posts, net, env, flags,
                   intent>>

\* Reconcile accepts the verified chain and decides the intent from it. A
\* peer that cannot read the chain cannot learn the outcome.
Reconcile ==
    /\ Admits /\ LaneOn /\ sending = 0 /\ intent.phase = "Reconciling"
    /\ IF ~ChainReadable
       THEN /\ intent' = [intent EXCEPT !.phase = "OutcomeUnknown"]
            /\ UNCHANGED <<local, head>>
       ELSE /\ local' = cloud /\ head' = Last(cloud)
            /\ intent' = [intent EXCEPT !.phase =
                   IF InSeq(cloud, intent.cand) THEN "Accepted"
                   ELSE IF Last(cloud) = base[intent.cand] THEN "Queued"
                   ELSE "Conflict"]
    /\ UNCHANGED <<cloud, lanes, callers, wire, env, flags>>

\* A cloud snapshot moves the accepted head to the cloud's, without the
\* verified chain.
Snapshot ==
    /\ open /\ ChainReadable /\ head # Last(cloud)
    /\ head' = Last(cloud)
    /\ UNCHANGED <<cloud, local, lanes, callers, wire, env, flags, intent>>

\* Another writer commits a change of the cloud's head.
Rival ==
    /\ ~rival
    /\ rival' = TRUE /\ cloud' = Append(cloud, "o")
    /\ UNCHANGED <<local, head, lanes, callers, wire, gate, open, barrierOff,
                   generation, flags, intent>>

\* The server starts refusing posts: the account is gated, the signer
\* revoked, or the request invalid.
Gate ==
    /\ gate = "none"
    /\ gate' \in Refusals
    /\ UNCHANGED <<chain, lanes, callers, wire, rival, open, barrierOff,
                   generation, flags, intent>>

\* A local operation is accepted onto a new lane unless the writer departs or
\* left, and its lane publishes it on its own while the peer may write.
LocalOperation ==
    /\ open /\ op = "none" /\ ~Departs /\ ~Accepted(Removal)
    /\ op' = "lane" /\ laneID' = laneID + 1 /\ opLane' = laneID + 1
    /\ stranded' = (stranded \/ (InSeq(cloud, Removal) /\ ~barrierOff))
    /\ UNCHANGED <<chain, prereqLane, opBefore, callers, wire, env,
                   lateInstall, unknownWrite, intent>>

LanePublish ==
    /\ open /\ op = "lane" /\ ~InSeq(cloud, Removal)
    /\ op' = "cloud"
    /\ UNCHANGED <<chain, opLane, laneID, prereqLane, opBefore, callers, wire,
                   env, flags, intent>>

\* The host ends with its post possibly in flight; the server may still
\* commit it and reply.
Close ==
    /\ open
    /\ open' = FALSE
    /\ UNCHANGED <<chain, lanes, callers, wire, rival, gate, barrierOff,
                   generation, flags, intent>>

\* The next mount loads the durable intent, and a queued one may have been
\* sent. It assigns lane ids above every stored lane and the intent's
\* prerequisite; a lane form conversion renumbers the pending lane, and
\* raises an undecided intent's prerequisite with it. The next run may have
\* the barrier on or off.
Restart ==
    /\ ~open /\ generation < MaxGeneration
    /\ \A c \in Candidates : pc[c] \in {"idle", "done"}
    /\ open' = TRUE /\ generation' = generation + 1
    /\ unknownWrite' = FALSE
    /\ intent' = IF intent.phase = "Queued"
                 THEN [intent EXCEPT !.phase = "Reconciling", !.sent = TRUE]
                 ELSE intent
    /\ writer' = "none" /\ cfgMu' = "none" /\ sending' = 0
    /\ \E off \in BOOLEAN, convert \in BOOLEAN :
          LET lane0 == Max(prereqLane, IF op = "lane" THEN opLane ELSE 0)
              renumber == convert /\ op = "lane"
              lane1 == IF renumber THEN lane0 + 1 ELSE lane0
          IN
          /\ barrierOff' = off
          /\ laneID' = lane1
          /\ opLane' = IF renumber THEN lane1 ELSE opLane
          /\ prereqLane' = IF lane1 # lane0 /\ intent'.phase \in Undecided
                           THEN lane1 ELSE prereqLane
    /\ UNCHANGED <<chain, op, opBefore, base, prereq, pc, outcome, posts, net,
                   replies, rival, gate, lateInstall, stranded>>

Next ==
    \/ \E c \in Candidates :
          Sign(c) \/ ReleaseWriter(c) \/ TakeConfigWriter(c) \/ Queue(c)
          \/ Await(c) \/ Timeout(c) \/ Abort(c)
    \/ Post \/ LoseReply \/ Reconcile \/ Snapshot \/ Rival \/ Gate
    \/ LocalOperation \/ LanePublish \/ Close \/ Restart
    \/ \E p \in net : Serve(p)
    \/ \E r \in replies :
          ReplyOk(r) \/ PersistFails(r) \/ ReplyConflict(r)
          \/ ReplyRefused(r) \/ DropReply(r)

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ intent.cand \in Candidates \cup {"none"}
    /\ intent.phase \in Phases
    /\ intent.sent \in BOOLEAN
    /\ head \in Heads
    /\ \A c \in Candidates :
          /\ pc[c] \in {"idle", "signed", "prepared", "held", "waiting",
                        "done"}
          /\ outcome[c] \in {"none", "ok", "conflict", "stale", "unknown",
                             "refused", "failed", "behind",
                             "departing"}
          /\ base[c] \in Heads \cup {"none"}
    /\ writer \in Candidates \cup {"none", "pub"}
    /\ cfgMu \in Candidates \cup {"none"}
    /\ op \in {"none", "lane", "cloud"}
    /\ gate \in Refusals \cup {"none"}
    /\ sending \in 0..MaxPosts /\ posts \in 0..MaxPosts
    /\ generation \in 1..MaxGeneration

\* A change the cloud committed is accepted, or its intent is still held
\* undecided, while the peer can read the chain.
NothingForgotten ==
    ChainReadable =>
        \A c \in Candidates :
            InSeq(cloud, c) =>
                Accepted(c)
                \/ (intent.cand = c /\ intent.phase \in Undecided)

\* The verified chain is a prefix of the committed one, and the accepted
\* head is in it.
AuthorityAfterServer ==
    /\ Len(local) <= Len(cloud)
    /\ \A i \in 1..Len(local) : local[i] = cloud[i]
    /\ InSeq(cloud, head)

\* No post is in flight while the publisher holds the writer.
HTTPWithoutWriter == sending # 0 => writer # "pub"

\* An ended host installs nothing.
OnlyOpenHostInstalls == ~lateInstall

\* The cloud commits a change only after the operation accepted before it.
FenceBeforeConfig ==
    \A c \in Candidates : InSeq(cloud, c) /\ prereq[c] => opBefore[c]

\* A caller told its change took effect has it accepted, and one told it
\* failed never has it committed.
CallerOutcomeTrue ==
    \A c \in Candidates :
        /\ outcome[c] = "ok" => Accepted(c)
        /\ outcome[c] \in {"conflict", "stale", "refused", "failed", "behind",
                           "departing"} => ~InSeq(cloud, c)

\* While the peer can read the chain, a change signed on the cloud's head is
\* never refused as stale or behind the verified head.
NoFalseStale ==
    ChainReadable =>
        \A c \in Candidates :
            outcome[c] \in {"stale", "behind"} => base[c] # Last(cloud)

\* No local operation is accepted after the cloud removed the local writer,
\* where it could never publish.
NoStrandedOperation == ~stranded

\* A persist that failed after the cloud accepted the change ends the host,
\* since the store may hold the write the host does not.
UnknownWriteEndsHost == unknownWrite => ~open
=============================================================================

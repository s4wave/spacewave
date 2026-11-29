----------------------- MODULE CloudConfigPublication -----------------------
\* The config lane of a cloud Shared Object host: signed configuration
\* changes publish without the local writer, and the accepted state holds a
\* change only once the cloud committed it.
\*
\* Two local candidates sign against the accepted head under the writer,
\* release it, and take the config writer to queue. One durable intent is
\* held at a time. The publisher posts the queued intent once the local
\* operation accepted before it is in the cloud, outside every lock. A post
\* may commit after its reply is lost, after the host closed, or never; a
\* rival writer may commit first. A restart loads a queued intent as
\* reconciling, and reconciling reads the cloud chain: holding the candidate
\* accepts it, another change of its base is a conflict, and a base still at
\* the head queues it again.
\*
\* Signatures, recovery envelopes, chain verification and liveness are
\* outside this model.
EXTENDS Naturals, Sequences, FiniteSets, TLC

CONSTANTS Candidates, MaxPosts, MaxGeneration

Heads == Candidates \cup {"g", "o"}
Undecided == {"Queued", "Reconciling"}
NoIntent == [cand |-> "none", phase |-> "None"]

VARIABLES
    cloud,       \* committed config chain
    local,       \* accepted chain, durable
    intent,      \* durable pending change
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
    rival,       \* a rival writer committed
    open,
    generation,
    lateInstall  \* a closed host installed a change

vars == <<cloud, local, intent, base, prereq, opBefore, pc, outcome, writer,
          cfgMu, sending, posts, net, replies, op, rival, open, generation,
          lateInstall>>

InSeq(s, x) == \E i \in 1..Len(s) : s[i] = x
Last(s) == s[Len(s)]

Init ==
    /\ cloud = <<"g">>
    /\ local = <<"g">>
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
    /\ rival = FALSE
    /\ open = TRUE
    /\ generation = 1
    /\ lateInstall = FALSE

\* Under writeMu the candidate reads the accepted head and signs against it.
Sign(c) ==
    /\ open /\ pc[c] = "idle" /\ writer = "none"
    /\ writer' = c /\ base' = [base EXCEPT ![c] = Last(local)]
    /\ pc' = [pc EXCEPT ![c] = "signed"]
    /\ UNCHANGED <<cloud, local, intent, prereq, opBefore, outcome, cfgMu,
                   sending, posts, net, replies, op, rival, open, generation,
                   lateInstall>>

\* It releases writeMu before preparing envelopes and publishing.
ReleaseWriter(c) ==
    /\ pc[c] = "signed" /\ writer = c
    /\ writer' = "none" /\ pc' = [pc EXCEPT ![c] = "prepared"]
    /\ UNCHANGED <<cloud, local, intent, base, prereq, opBefore, outcome,
                   cfgMu, sending, posts, net, replies, op, rival, open,
                   generation, lateInstall>>

TakeConfigWriter(c) ==
    /\ open /\ pc[c] = "prepared" /\ cfgMu = "none"
    /\ cfgMu' = c /\ pc' = [pc EXCEPT ![c] = "held"]
    /\ UNCHANGED <<cloud, local, intent, base, prereq, opBefore, outcome,
                   writer, sending, posts, net, replies, op, rival, open,
                   generation, lateInstall>>

\* Once no change is undecided, compare the base with the accepted head and
\* store the intent behind the lane work accepted before it.
Queue(c) ==
    /\ open /\ pc[c] = "held" /\ intent.phase \notin Undecided
    /\ IF base[c] = Last(local)
       THEN /\ intent' = [cand |-> c, phase |-> "Queued"]
            /\ prereq' = [prereq EXCEPT ![c] = (op = "lane")]
            /\ pc' = [pc EXCEPT ![c] = "waiting"]
            /\ UNCHANGED <<outcome, cfgMu>>
       ELSE /\ outcome' = [outcome EXCEPT ![c] = "stale"]
            /\ pc' = [pc EXCEPT ![c] = "done"] /\ cfgMu' = "none"
            /\ UNCHANGED <<intent, prereq>>
    /\ UNCHANGED <<cloud, local, base, opBefore, writer, sending, posts, net,
                   replies, op, rival, open, generation, lateInstall>>

\* The caller learns the decision, or an unknown outcome once its host ends.
Await(c) ==
    /\ pc[c] = "waiting"
    /\ \/ /\ open /\ intent.cand = c /\ intent.phase \notin Undecided
          /\ outcome' = [outcome EXCEPT ![c] =
                 IF intent.phase = "Accepted" THEN "ok" ELSE "conflict"]
       \/ /\ ~open
          /\ outcome' = [outcome EXCEPT ![c] = "unknown"]
    /\ pc' = [pc EXCEPT ![c] = "done"] /\ cfgMu' = "none"
    /\ UNCHANGED <<cloud, local, intent, base, prereq, opBefore, writer,
                   sending, posts, net, replies, op, rival, open, generation,
                   lateInstall>>

\* A caller of an ended host stops with an unknown outcome.
Abort(c) ==
    /\ ~open /\ pc[c] \in {"signed", "prepared", "held"}
    /\ outcome' = [outcome EXCEPT ![c] = "unknown"]
    /\ pc' = [pc EXCEPT ![c] = "done"]
    /\ writer' = IF writer = c THEN "none" ELSE writer
    /\ cfgMu' = IF cfgMu = c THEN "none" ELSE cfgMu
    /\ UNCHANGED <<cloud, local, intent, base, prereq, opBefore, sending,
                   posts, net, replies, op, rival, open, generation,
                   lateInstall>>

\* The publisher posts the retained request outside every lock, once the
\* operation accepted before it is in the cloud.
Post ==
    /\ open /\ sending = 0 /\ posts < MaxPosts
    /\ intent.phase = "Queued"
    /\ prereq[intent.cand] => op = "cloud"
    /\ posts' = posts + 1 /\ sending' = posts + 1
    /\ net' = net \cup {[cand |-> intent.cand, n |-> posts + 1]}
    /\ UNCHANGED <<cloud, local, intent, base, prereq, opBefore, pc, outcome,
                   writer, cfgMu, replies, op, rival, open, generation,
                   lateInstall>>

\* The server commits a post whose base is its head, else refuses it. It
\* may process a post after the host closed.
Serve(p) ==
    /\ p \in net
    /\ net' = net \ {p}
    /\ IF Last(cloud) = base[p.cand]
       THEN /\ cloud' = Append(cloud, p.cand)
            /\ opBefore' = [opBefore EXCEPT ![p.cand] = (op = "cloud")]
            /\ replies' = replies \cup {[n |-> p.n, ok |-> TRUE]}
       ELSE /\ replies' = replies \cup {[n |-> p.n, ok |-> FALSE]}
            /\ UNCHANGED <<cloud, opBefore>>
    /\ UNCHANGED <<local, intent, base, prereq, pc, outcome, writer, cfgMu,
                   sending, posts, op, rival, open, generation, lateInstall>>

\* A reply reaches only the request that sent it. Success installs the
\* change and settles the intent in one durable write; a refusal reconciles.
Reply(r) ==
    /\ r \in replies /\ open /\ r.n = sending
    /\ replies' = replies \ {r} /\ sending' = 0
    /\ IF r.ok
       THEN /\ local' = Append(local, intent.cand)
            /\ intent' = [intent EXCEPT !.phase = "Accepted"]
            /\ lateInstall' = (lateInstall \/ ~open)
       ELSE /\ intent' = [intent EXCEPT !.phase = "Reconciling"]
            /\ UNCHANGED <<local, lateInstall>>
    /\ UNCHANGED <<cloud, base, prereq, opBefore, pc, outcome, writer, cfgMu,
                   posts, net, op, rival, open, generation>>

\* A reply is lost, or the request fails without one: the outcome is unknown.
LoseReply ==
    /\ open /\ sending # 0
    /\ sending' = 0
    /\ intent' = [intent EXCEPT !.phase = "Reconciling"]
    /\ replies' = {r \in replies : r.n # sending}
    /\ UNCHANGED <<cloud, local, base, prereq, opBefore, pc, outcome, writer,
                   cfgMu, posts, net, op, rival, open, generation,
                   lateInstall>>

\* A reply for a request no one is waiting on is dropped.
DropReply(r) ==
    /\ r \in replies /\ r.n # sending
    /\ replies' = replies \ {r}
    /\ UNCHANGED <<cloud, local, intent, base, prereq, opBefore, pc, outcome,
                   writer, cfgMu, sending, posts, net, op, rival, open,
                   generation, lateInstall>>

\* Reconcile accepts the verified chain and decides the intent from it.
Reconcile ==
    /\ open /\ sending = 0 /\ intent.phase = "Reconciling"
    /\ local' = cloud
    /\ intent' = [intent EXCEPT !.phase =
           IF InSeq(cloud, intent.cand) THEN "Accepted"
           ELSE IF Last(cloud) = base[intent.cand] THEN "Queued"
           ELSE "Conflict"]
    /\ UNCHANGED <<cloud, base, prereq, opBefore, pc, outcome, writer, cfgMu,
                   sending, posts, net, replies, op, rival, open, generation,
                   lateInstall>>

\* Another writer commits a change of the cloud's head.
Rival ==
    /\ ~rival
    /\ rival' = TRUE /\ cloud' = Append(cloud, "o")
    /\ UNCHANGED <<local, intent, base, prereq, opBefore, pc, outcome, writer,
                   cfgMu, sending, posts, net, replies, op, open, generation,
                   lateInstall>>

\* A local operation is accepted onto its lane while configuration changes
\* are pending, and its lane publishes it on its own.
LocalOperation ==
    /\ open /\ op = "none"
    /\ op' = "lane"
    /\ UNCHANGED <<cloud, local, intent, base, prereq, opBefore, pc, outcome,
                   writer, cfgMu, sending, posts, net, replies, rival, open,
                   generation, lateInstall>>

LanePublish ==
    /\ open /\ op = "lane"
    /\ op' = "cloud"
    /\ UNCHANGED <<cloud, local, intent, base, prereq, opBefore, pc, outcome,
                   writer, cfgMu, sending, posts, net, replies, rival, open,
                   generation, lateInstall>>

\* The host ends with its post possibly in flight; the server may still
\* commit it and reply.
Close ==
    /\ open
    /\ open' = FALSE
    /\ UNCHANGED <<cloud, local, intent, base, prereq, opBefore, pc, outcome,
                   writer, cfgMu, sending, posts, net, replies, op, rival,
                   generation, lateInstall>>

\* The next mount loads the durable intent; a queued one may have been sent.
Restart ==
    /\ ~open /\ generation < MaxGeneration
    /\ \A c \in Candidates : pc[c] \in {"idle", "done"}
    /\ open' = TRUE /\ generation' = generation + 1
    /\ intent' = IF intent.phase = "Queued"
                 THEN [intent EXCEPT !.phase = "Reconciling"] ELSE intent
    /\ writer' = "none" /\ cfgMu' = "none" /\ sending' = 0
    /\ UNCHANGED <<cloud, local, base, prereq, opBefore, pc, outcome, posts,
                   net, replies, op, rival, lateInstall>>

Next ==
    \/ \E c \in Candidates :
          Sign(c) \/ ReleaseWriter(c) \/ TakeConfigWriter(c) \/ Queue(c)
          \/ Await(c) \/ Abort(c)
    \/ Post \/ LoseReply \/ Reconcile \/ Rival \/ LocalOperation
    \/ LanePublish \/ Close \/ Restart
    \/ \E p \in net : Serve(p)
    \/ \E r \in replies : Reply(r) \/ DropReply(r)

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ intent.cand \in Candidates \cup {"none"}
    /\ intent.phase \in {"None", "Queued", "Reconciling", "Accepted",
                         "Conflict"}
    /\ \A c \in Candidates :
          /\ pc[c] \in {"idle", "signed", "prepared", "held", "waiting",
                        "done"}
          /\ outcome[c] \in {"none", "ok", "conflict", "stale", "unknown"}
          /\ base[c] \in Heads \cup {"none"}
    /\ writer \in Candidates \cup {"none", "pub"}
    /\ cfgMu \in Candidates \cup {"none"}
    /\ op \in {"none", "lane", "cloud"}
    /\ sending \in 0..MaxPosts /\ posts \in 0..MaxPosts
    /\ generation \in 1..MaxGeneration

\* A change the cloud committed is accepted, or its intent is still held
\* undecided.
NothingForgotten ==
    \A c \in Candidates :
        InSeq(cloud, c) =>
            InSeq(local, c)
            \/ (intent.cand = c /\ intent.phase \in Undecided)

\* The accepted chain is a prefix of the committed one.
AuthorityAfterServer ==
    /\ Len(local) <= Len(cloud)
    /\ \A i \in 1..Len(local) : local[i] = cloud[i]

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
        /\ outcome[c] = "ok" => InSeq(local, c)
        /\ outcome[c] \in {"conflict", "stale"} => ~InSeq(cloud, c)
=============================================================================

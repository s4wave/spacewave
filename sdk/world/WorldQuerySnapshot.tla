---- MODULE WorldQuerySnapshot ----
\* A World query watch across the server and the client: the server's
\* WatchWorldState loop (core/resource/world/engine.go), the snapshot's
\* transaction lease (newResourceLease(wtx.Discard)), the resource route and
\* call on the snapshot (bldr/resource HandleResourceRpc, then performOp in
\* db/world/block/engine-tx-ops.go, which returns tx.ErrDiscarded once the
\* snapshot's transaction is discarded), and the client's runWorldQuery
\* (sdk/world/world-query.ts), which runs the query on each snapshot the
\* stream yields.
\*
\* The server publishes a snapshot of the head after each commit, sends it on
\* the watch stream, then releases the snapshot it supersedes: the release
\* removes the snapshot from the resource table, discards its transaction and
\* queues a release notice to the client. The notice travels on the resource
\* client's own stream (bldr/sdk/resource/client.ts), so it may arrive before
\* or after the reply of a call on the released snapshot, and the watch
\* stream's next snapshot may still be in transit too. Each call first opens a
\* route: a route to a released snapshot is refused with a typed failure that
\* retires the client's handle, while a route opened before the release runs
\* its call after it. The World writer commits on its own turn and never takes
\* a reader's snapshot.
\*
\* Fix chooses how a call that fails on a released snapshot is classified:
\*   "none"   the client reruns on a refused route, or once the release notice
\*            arrived (superseded reads releaseReason); the code before the fix.
\*   "lease"  as "none", and a running call holds the snapshot's lease, so the
\*            release discards the transaction once the call returns.
\*   "newer"  as "none", or when the client already holds a newer snapshot.
\*   "reason" the call's own error names the release, so the client retires
\*            the handle and reruns whatever order the notices arrive in.
\* Paced chooses when the server sends the next snapshot:
\*   FALSE    as soon as the head moves. A run that takes longer than the time
\*            between commits is then always superseded, so under a steady
\*            writer the query yields nothing until the commits pause.
\*   TRUE     once the client released the snapshot it holds, which the client
\*            does when its run ends (wait_for_release). No run is superseded,
\*            so every run yields and the next one reads the latest head.
\* The object always exists here, so every failure the client surfaces is
\* spurious. Outside the model: a call's own failures, more than one call per
\* query run, and a client that never finishes a run. The client's release also
\* discards the snapshot at once in the code. Here a paced snapshot is discarded
\* only when the server supersedes it, so NoLeak does not check that discard.
EXTENDS Naturals, Sequences
CONSTANTS MaxCommits, Fix, Paced
VARIABLES head, cur, published, relPending, net, buf, released, discarded,
          deferred, notices, known, phase, snap, reply, yielded,
          usedAfterDiscard, freed
vars == <<head, cur, published, relPending, net, buf, released, discarded,
          deferred, notices, known, phase, snap, reply, yielded,
          usedAfterDiscard, freed>>

None == MaxCommits + 1
Snaps == 0..MaxCommits
Range(s) == {s[i] : i \in DOMAIN s}

TypeOK ==
  /\ head \in Snaps /\ cur \in Snaps \cup {None} /\ published \subseteq Snaps
  /\ relPending \in Snaps \cup {None}
  /\ Range(net) \subseteq Snaps /\ Range(buf) \subseteq Snaps
  /\ released \subseteq Snaps /\ discarded \subseteq released
  /\ deferred \subseteq released /\ notices \subseteq released
  /\ known \subseteq released
  /\ phase \in {"wait", "route", "routed", "reading", "reply", "failed"}
  /\ snap \in Snaps \cup {None}
  /\ reply \in {"none", "ok", "err", "refused", "superseded"}
  /\ yielded \in Snaps \cup {None} /\ usedAfterDiscard \in BOOLEAN
  /\ freed \subseteq published

Init ==
  /\ head = 0 /\ cur = None /\ published = {} /\ relPending = None
  /\ net = <<>> /\ buf = <<>> /\ released = {} /\ discarded = {}
  /\ deferred = {} /\ notices = {} /\ known = {}
  /\ phase = "wait" /\ snap = None /\ reply = "none" /\ yielded = None
  /\ usedAfterDiscard = FALSE /\ freed = {}

\* The writer commits; its turn reads no snapshot state.
Commit == head < MaxCommits /\ head' = head + 1
  /\ UNCHANGED <<cur, published, relPending, net, buf, released, discarded,
                 deferred, notices, known, phase, snap, reply, yielded,
                 usedAfterDiscard, freed>>

\* WatchWorldState sends a snapshot of the head once it moved past the last
\* one sent and, when paced, the client released that one. It releases the
\* superseded one in a later step.
Publish == relPending = None
  /\ (cur = None \/ (head > cur /\ (Paced => cur \in freed)))
  /\ net' = Append(net, head) /\ published' = published \cup {head}
  /\ relPending' = cur /\ cur' = head
  /\ UNCHANGED <<head, buf, released, discarded, deferred, notices, known,
                 phase, snap, reply, yielded, usedAfterDiscard, freed>>

\* The release removes the snapshot's route, runs the lease, which discards
\* the transaction unless a running call holds it, and queues the notice.
Holding(s) == Fix = "lease" /\ phase = "reading" /\ snap = s
Release == relPending # None
  /\ released' = released \cup {relPending}
  /\ (IF Holding(relPending)
        THEN deferred' = deferred \cup {relPending} /\ UNCHANGED discarded
        ELSE discarded' = discarded \cup {relPending} /\ UNCHANGED deferred)
  /\ notices' = notices \cup {relPending} /\ relPending' = None
  /\ UNCHANGED <<head, cur, published, net, buf, known, phase, snap, reply,
                 yielded, usedAfterDiscard, freed>>

\* The watch stream delivers its next snapshot to the client's buffer.
Deliver == net # <<>> /\ buf' = Append(buf, Head(net)) /\ net' = Tail(net)
  /\ UNCHANGED <<head, cur, published, relPending, released, discarded,
                 deferred, notices, known, phase, snap, reply, yielded,
                 usedAfterDiscard, freed>>

\* A release notice arrives, in any order: the snapshot's releaseReason is set.
Notice == \E n \in notices : notices' = notices \ {n} /\ known' = known \cup {n}
  /\ UNCHANGED <<head, cur, published, relPending, net, buf, released,
                 discarded, deferred, phase, snap, reply, yielded,
                 usedAfterDiscard, freed>>

\* The reply of a call whose snapshot was discarded under it.
Ended == IF Fix = "reason" THEN "superseded" ELSE "err"

\* The client takes the next snapshot and opens a route for a call on it.
Take == phase = "wait" /\ buf # <<>> /\ snap' = Head(buf) /\ buf' = Tail(buf)
  /\ phase' = "route" /\ reply' = "none"
  /\ UNCHANGED <<head, cur, published, relPending, net, released, discarded,
                 deferred, notices, known, yielded, usedAfterDiscard, freed>>

\* The server acknowledges the route, or refuses it with a typed failure once
\* the snapshot left the resource table.
Route == phase = "route"
  /\ (IF snap \in released
        THEN phase' = "reply" /\ reply' = "refused"
        ELSE phase' = "routed" /\ UNCHANGED reply)
  /\ UNCHANGED <<head, cur, published, relPending, net, buf, released,
                 discarded, deferred, notices, known, snap, yielded,
                 usedAfterDiscard, freed>>

\* The routed call starts, failing at once on a discarded snapshot: performOp
\* checks the transaction before it touches the state.
Start == phase = "routed"
  /\ (IF snap \in discarded
        THEN phase' = "reply" /\ reply' = Ended /\ UNCHANGED usedAfterDiscard
        ELSE phase' = "reading" /\ UNCHANGED reply
             /\ usedAfterDiscard' = (usedAfterDiscard \/ snap \in discarded))
  /\ UNCHANGED <<head, cur, published, relPending, net, buf, released,
                 discarded, deferred, notices, known, snap, yielded, freed>>

\* The call returns: it fails if its snapshot was discarded meanwhile, and a
\* deferred discard runs once the call lets go of the lease.
Finish == phase = "reading" /\ phase' = "reply"
  /\ reply' = (IF snap \in discarded THEN Ended ELSE "ok")
  /\ (IF snap \in deferred
        THEN discarded' = discarded \cup {snap} /\ deferred' = deferred \ {snap}
        ELSE UNCHANGED <<discarded, deferred>>)
  /\ UNCHANGED <<head, cur, published, relPending, net, buf, released,
                 notices, known, snap, yielded, usedAfterDiscard, freed>>

\* runWorldQuery takes the reply and releases the snapshot. A value is yielded.
\* A failure reruns on the next snapshot when it counts as superseded, and ends
\* the watch otherwise.
Superseded == \/ reply \in {"refused", "superseded"}
              \/ snap \in known
              \/ Fix = "newer" /\ buf # <<>>
Receive == phase = "reply" /\ freed' = freed \cup {snap}
  /\ (IF reply = "ok"
        THEN phase' = "wait" /\ yielded' = snap
        ELSE phase' = (IF Superseded THEN "wait" ELSE "failed")
             /\ UNCHANGED yielded)
  /\ UNCHANGED <<head, cur, published, relPending, net, buf, released,
                 discarded, deferred, notices, known, snap, reply,
                 usedAfterDiscard>>

Next == Commit \/ Publish \/ Release \/ Deliver \/ Notice \/ Take \/ Route
  \/ Start \/ Finish \/ Receive
Spec == Init /\ [][Next]_vars
FairSpec == Spec /\ WF_vars(Commit) /\ WF_vars(Publish) /\ WF_vars(Release)
  /\ WF_vars(Deliver) /\ WF_vars(Notice) /\ WF_vars(Take) /\ WF_vars(Route)
  /\ WF_vars(Start) /\ WF_vars(Finish) /\ WF_vars(Receive)

\* 1. A superseded snapshot never ends the watch: the object exists, so the
\* client never surfaces a failure.
NoSpuriousFailure == phase # "failed"
\* 2. Once commits stop, the query settles on the latest snapshot's value.
SettlesOnLatest == <>[](phase = "wait" /\ yielded = head)
\* 3. The writer's commit never waits on a reader's snapshot.
WriterNeverWaits == head < MaxCommits => ENABLED Commit
\* 3b. No run is thrown away, so commits that never pause cannot starve the
\* query. It holds only when the server paces the watch.
EveryRunFinishes == reply \in {"none", "ok"}
\* 4a. No call uses a discarded transaction.
NoUseAfterDiscard == ~usedAfterDiscard
\* 4b. Every superseded snapshot is eventually discarded.
NoLeak == <>[](published \ {cur} \subseteq discarded)
====

---------------------------- MODULE SessionNegotiation ----------------------------
(***************************************************************************)
(* SessionNegotiation models the WebRTC session trackers of two peers      *)
(* (session.go): sessionTracker.execute, runSession,                       *)
(* transmitLocalNegotiation, retransmitOutstandingOffer,                   *)
(* ingestRemoteSignal and the link publication in executeLink.             *)
(*                                                                         *)
(* Peer 1 is the offerer: isOfferer compares the peer ids, so exactly one  *)
(* side offers and glare cannot arise. Each tracker starts a session while *)
(* the remote peer is present and either a remote signal opens one (an     *)
(* offer to the answerer, a RequestOffer to the offerer) or a local caller *)
(* dials an unspent presence epoch. A session ends with rearm (local close,*)
(* PeerConnection failure, construction failure) or spends its epoch       *)
(* (remote close, replacement, role error). A replacement carries the      *)
(* opening signal into the next session.                                   *)
(*                                                                         *)
(* Abstraction: one PeerConnection per session with one offer generation,  *)
(* so an offer id is the offerer's session id. Signals travel in order     *)
(* over one signaling session per direction and are never lost while the   *)
(* presence epoch lasts. A presence change replaces one peer's signaling   *)
(* session; each tracker observes it in its own time and then ends its     *)
(* unlinked session.                                                       *)
(* ICE candidates, DTLS, SCTP and the QUIC handshake collapse into Link,   *)
(* enabled once both PeerConnections hold each other's descriptions. A     *)
(* PeerConnection whose counterpart closed ends: a linked one sees the     *)
(* data channel close (a remote close, which spends the epoch), an         *)
(* unlinked one fails ICE (rearm). Local close models the link layer       *)
(* closing an unheld link, so it needs the local side not dialing.         *)
(* Construction retry pauses collapse into a flag that clears fairly.      *)
(*                                                                         *)
(* Signals are sealed to the remote peer's key. A peer in hashed has an id *)
(* that only hashes its key, so it announces the key in each presence      *)
(* epoch (exchangeKeys). A session queues its signals in an outbox, which  *)
(* waits for the remote key and is dropped with the session (sendSignal,   *)
(* executeOutbox). Announcements and outbox signals interleave freely: a   *)
(* peer reads a signal without the sender's key, and only its answer waits.*)
(* A peer without the remote key asks for it once in each epoch, and a     *)
(* peer that is asked owes one more announcement. The cooldown before that *)
(* answer collapses into fairness. A transport that restarts on a running  *)
(* signaling client loses the key within the epoch, and a presence change  *)
(* may come from a peer that starts over.                                  *)
(*                                                                         *)
(* Bounds: HashedSets the sets of peers with hashed ids, DialerSets the    *)
(* sets of peers dialing at the start, Toggles dial changes, Fails         *)
(* PeerConnection and send failures, ConstructFails construction failures, *)
(* Closes local closes, Rejoins presence changes, Restarts transport       *)
(* restarts. SessionNegotiation.cfg checks the failure and close faults    *)
(* from every initial dialer set; SessionNegotiation-toggle.cfg adds one   *)
(* dial change with local closes; SessionNegotiation-rejoin.cfg checks one *)
(* presence change with exactly one peer dialing, the case where a dropped *)
(* opening signal strands the dialer; SessionNegotiation-rejoin-fail.cfg   *)
(* adds one failure to that presence change;                               *)
(* SessionNegotiation-restart.cfg checks one restart, without DialerLinks: *)
(* a peer that restarts after it read an offer or a request strands a sole *)
(* dialer until the next presence change. The faults are split across      *)
(* configs to keep each search small. TypeOK bounds the session ids and    *)
(* queue lengths the protocol reaches (MaxPC, MaxQ) without guarding any   *)
(* action, so a negotiation livelock surfaces as a TypeOK failure.         *)
(***************************************************************************)
EXTENDS Naturals, Sequences

CONSTANTS HashedSets, DialerSets, Toggles, Fails, ConstructFails, Closes, Rejoins, Restarts, MaxPC, MaxQ

Peers == {1, 2}
Other(p) == 3 - p
IsOfferer(p) == p < Other(p)

NoMsg == [t |-> "none", oid |-> 0, from |-> 0]
Req(pc) == [t |-> "req", oid |-> 0, from |-> pc]
Offer(pc) == [t |-> "offer", oid |-> pc, from |-> pc]
Key == [t |-> "key", oid |-> 0, from |-> 0]
Ask == [t |-> "ask", oid |-> 0, from |-> 0]
Answer(oid, pc) == [t |-> "answer", oid |-> oid, from |-> pc]
Msgs == {NoMsg, Key, Ask} \cup [t : {"req", "offer", "answer"}, oid : 0..MaxPC, from : 0..MaxPC]

VARIABLES
    dialing,   \* a local caller holds a DialPeer
    presence,  \* current presence epoch of the pair on the signaling server
    epoch,     \* remote presence epoch seen by the tracker
    spent,     \* epoch a remote-ended session spent, 0 for none
    first,     \* remote signal that opens the next session
    pause,     \* construction retry pause pending
    st,        \* session state: idle, neg, linked
    pcid,      \* PeerConnection id of the session, 0 when idle
    sepoch,    \* presence epoch the session started in
    sent,      \* local negotiation transmitted for the session
    lo,        \* offerer: outstanding local offer (HaveLocalOffer)
    rem,       \* PeerConnection id of the applied remote description
    pend,      \* opening signal not yet processed by the session
    held,      \* offerer: last RequestOffer read before an answer landed;
               \* answerer: offer whose answer is still in the outbox
    out,       \* signals the session queued for the remote peer
    ch,        \* in-order signals addressed to each peer
    nextPc,    \* next fresh PeerConnection id
    hashed,    \* peers whose id only hashes their key
    known,     \* the peer holds the remote peer's key
    ann,       \* presence epoch the peer last announced its key in, 0 for none
    owed,      \* the remote peer asked for the key and got no answer yet
    asked,     \* presence epoch the peer last asked for the remote key in
    restarts,
    toggles, fails, cfails, closes, rejoins

keyVars == <<hashed, known, ann, owed, asked, restarts>>
sessVars == <<st, pcid, sepoch, sent, lo, rem, pend, held, out>>
envVars == <<dialing, presence, epoch, toggles, fails, cfails, closes, rejoins>>
vars == <<dialing, presence, epoch, spent, first, pause, st, pcid, sepoch, sent, lo,
          rem, pend, held, out, ch, nextPc, hashed, known, ann, owed, asked, restarts,
          toggles, fails, cfails, closes, rejoins>>

TypeOK ==
    /\ dialing \in [Peers -> BOOLEAN]
    /\ presence \in 1..(Rejoins + 1)
    /\ epoch \in [Peers -> 1..(Rejoins + 1)]
    /\ spent \in [Peers -> 0..(Rejoins + 1)]
    /\ first \in [Peers -> Msgs]
    /\ pause \in [Peers -> BOOLEAN]
    /\ st \in [Peers -> {"idle", "neg", "linked"}]
    /\ pcid \in [Peers -> 0..MaxPC]
    /\ sepoch \in [Peers -> 0..(Rejoins + 1)]
    /\ sent \in [Peers -> BOOLEAN]
    /\ lo \in [Peers -> BOOLEAN]
    /\ rem \in [Peers -> 0..MaxPC]
    /\ pend \in [Peers -> Msgs]
    /\ held \in [Peers -> Msgs]
    /\ \A p \in Peers : Len(ch[p]) <= MaxQ /\ \A i \in 1..Len(ch[p]) : ch[p][i] \in Msgs
    /\ \A p \in Peers : Len(out[p]) <= MaxQ /\ \A i \in 1..Len(out[p]) : out[p][i] \in Msgs
    /\ nextPc \in 1..(MaxPC + 1)
    /\ hashed \in SUBSET Peers
    /\ owed \in [Peers -> BOOLEAN]
    /\ known \in [Peers -> BOOLEAN]
    /\ ann \in [Peers -> 0..(Rejoins + 1)]
    /\ asked \in [Peers -> 0..(Rejoins + 1)]

Init ==
    /\ \E D \in DialerSets : dialing = [p \in Peers |-> p \in D]
    /\ presence = 1
    /\ epoch = [p \in Peers |-> 1]
    /\ spent = [p \in Peers |-> 0]
    /\ first = [p \in Peers |-> NoMsg]
    /\ pause = [p \in Peers |-> FALSE]
    /\ st = [p \in Peers |-> "idle"]
    /\ pcid = [p \in Peers |-> 0]
    /\ sepoch = [p \in Peers |-> 0]
    /\ sent = [p \in Peers |-> FALSE]
    /\ lo = [p \in Peers |-> FALSE]
    /\ rem = [p \in Peers |-> 0]
    /\ pend = [p \in Peers |-> NoMsg]
    /\ held = [p \in Peers |-> NoMsg]
    /\ out = [p \in Peers |-> <<>>]
    /\ ch = [p \in Peers |-> <<>>]
    /\ nextPc = 1
    /\ hashed \in HashedSets
    /\ known = [p \in Peers |-> Other(p) \notin hashed]
    /\ owed = [p \in Peers |-> FALSE]
    /\ ann = [p \in Peers |-> 0]
    /\ asked = [p \in Peers |-> 0]
    /\ restarts = 0
    /\ toggles = 0 /\ fails = 0 /\ cfails = 0 /\ closes = 0 /\ rejoins = 0

Send(c, q, m) == [c EXCEPT ![q] = Append(@, m)]

\* xmitSignal: queue a signal in the outbox of the session.
Push(p, m) == [out EXCEPT ![p] = Append(@, m)]

\* sendSignal: seal the oldest queued signal once the remote key is known.
SendOut(p) ==
    /\ out[p] # <<>> /\ known[p]
    /\ ch' = Send(ch, Other(p), Head(out[p]))
    /\ out' = [out EXCEPT ![p] = Tail(@)]
    /\ held' = [held EXCEPT ![p] = IF Head(out[p]).t = "answer" THEN NoMsg ELSE @]
    /\ UNCHANGED <<st, pcid, sepoch, sent, lo, rem, pend, first, spent, pause, nextPc>>
    /\ UNCHANGED envVars

\* exchangeKeys: announce the key in each presence epoch and when asked.
Announce(p) ==
    /\ p \in hashed /\ (ann[p] # epoch[p] \/ owed[p])
    /\ owed' = [owed EXCEPT ![p] = FALSE]
    /\ ann' = [ann EXCEPT ![p] = epoch[p]]
    /\ ch' = Send(ch, Other(p), Key)
    /\ UNCHANGED <<sessVars, first, spent, pause, nextPc, hashed, known, asked, restarts>> /\ UNCHANGED envVars

\* exchangeKeys: ask for an unknown remote key once in each epoch.
AskKey(p) ==
    /\ ~known[p] /\ asked[p] # epoch[p]
    /\ asked' = [asked EXCEPT ![p] = epoch[p]]
    /\ ch' = Send(ch, Other(p), Ask)
    /\ UNCHANGED <<sessVars, first, spent, pause, nextPc, hashed, known, ann, owed, restarts>>
    /\ UNCHANGED envVars

\* handleKeySignal: keep an announced key and owe an asked one. The handler
\* hands on every other signal.
KeyNext(p) == ch[p] # <<>> /\ Head(ch[p]) \in {Key, Ask}
RecvKey(p) ==
    /\ KeyNext(p)
    /\ known' = [known EXCEPT ![p] = @ \/ Head(ch[p]) = Key]
    /\ owed' = [owed EXCEPT ![p] = @ \/ Head(ch[p]) = Ask]
    /\ ch' = [ch EXCEPT ![p] = Tail(@)]
    /\ UNCHANGED <<sessVars, first, spent, pause, nextPc, hashed, ann, asked, restarts>> /\ UNCHANGED envVars

\* The PeerConnections of both sessions hold each other's descriptions.
Paired ==
    /\ pcid[1] # 0 /\ pcid[2] # 0
    /\ rem[1] = pcid[2] /\ rem[2] = pcid[1]

\* The remote PeerConnection this session negotiated with has closed.
Orphan(p) == st[p] # "idle" /\ rem[p] # 0 /\ rem[p] # pcid[Other(p)]

\* opensSession: an offer to the answerer, a RequestOffer to the offerer.
Opens(p, m) == IF IsOfferer(p) THEN m.t = "req" ELSE m.t = "offer"

\* runSession returns: the PeerConnection closes and the tracker records
\* the next opening signal and whether the presence epoch is spent.
EndSess(p, rearm, nxt) ==
    /\ st' = [st EXCEPT ![p] = "idle"]
    /\ pcid' = [pcid EXCEPT ![p] = 0]
    /\ sepoch' = [sepoch EXCEPT ![p] = 0]
    /\ sent' = [sent EXCEPT ![p] = FALSE]
    /\ lo' = [lo EXCEPT ![p] = FALSE]
    /\ rem' = [rem EXCEPT ![p] = 0]
    /\ pend' = [pend EXCEPT ![p] = NoMsg]
    /\ held' = [held EXCEPT ![p] = NoMsg]
    /\ out' = [out EXCEPT ![p] = <<>>]
    /\ first' = [first EXCEPT ![p] = nxt]
    /\ spent' = [spent EXCEPT ![p] = IF rearm THEN 0 ELSE sepoch[p]]

\* execute: start a session for a remote request or an unspent dial.
CanStart(p) ==
    /\ st[p] = "idle"
    /\ ~pause[p]
    /\ (first[p] # NoMsg \/ (dialing[p] /\ spent[p] # epoch[p]))

Start(p) ==
    /\ CanStart(p)
    /\ st' = [st EXCEPT ![p] = "neg"]
    /\ pcid' = [pcid EXCEPT ![p] = nextPc]
    /\ nextPc' = nextPc + 1
    /\ sepoch' = [sepoch EXCEPT ![p] = epoch[p]]
    /\ pend' = [pend EXCEPT ![p] = first[p]]
    /\ first' = [first EXCEPT ![p] = NoMsg]
    /\ UNCHANGED <<sent, lo, rem, held, out, spent, pause, ch>> /\ UNCHANGED envVars

\* newSession fails before a PeerConnection exists: rearm after a pause,
\* keeping the remote signal that opened the session for the retry.
ConstructFail(p) ==
    /\ CanStart(p)
    /\ cfails < ConstructFails
    /\ cfails' = cfails + 1
    /\ pause' = [pause EXCEPT ![p] = TRUE]
    /\ spent' = [spent EXCEPT ![p] = 0]
    /\ UNCHANGED <<sessVars, first, ch, nextPc, dialing, presence, epoch, toggles, fails, closes, rejoins>>

PauseEnd(p) ==
    /\ pause[p]
    /\ pause' = [pause EXCEPT ![p] = FALSE]
    /\ UNCHANGED <<sessVars, first, spent, ch, nextPc>> /\ UNCHANGED envVars

\* transmitLocalNegotiation on the first local sequence: the offerer mints
\* its offer, the answerer requests one while it holds none. The opening
\* signal is processed first.
Negotiate(p) ==
    /\ st[p] = "neg" /\ ~sent[p] /\ pend[p] = NoMsg
    /\ sent' = [sent EXCEPT ![p] = TRUE]
    /\ IF IsOfferer(p)
         THEN /\ lo' = [lo EXCEPT ![p] = TRUE]
              /\ out' = Push(p, Offer(pcid[p]))
         ELSE /\ out' = IF rem[p] = 0 THEN Push(p, Req(pcid[p])) ELSE out
              /\ UNCHANGED lo
    /\ UNCHANGED <<st, pcid, sepoch, rem, pend, held, first, spent, pause, ch, nextPc>>
    /\ UNCHANGED envVars

HasMsg(p) == pend[p] # NoMsg \/ (ch[p] # <<>> /\ ~KeyNext(p))
Msg(p) == IF pend[p] # NoMsg THEN pend[p] ELSE Head(ch[p])
Consume(p) == IF pend[p] # NoMsg THEN ch ELSE [ch EXCEPT ![p] = Tail(@)]
ClearPend(p) == pend' = [pend EXCEPT ![p] = NoMsg]

\* Offerer runSession and ingestRemoteSignal for one signal.
RecvOfferer(p, m, c) ==
    CASE m.t = "req" /\ rem[p] # 0 ->
           \* a request after the answer landed: a new remote PeerConnection
           /\ ch' = c
           /\ EndSess(p, FALSE, m)
      [] m.t = "req" ->
           \* retransmit the outstanding offer, if any, and hold the request
           \* until an answer lands
           /\ ch' = c
           /\ out' = IF lo[p] THEN Push(p, Offer(pcid[p])) ELSE out
           /\ held' = [held EXCEPT ![p] = m]
           /\ ClearPend(p)
           /\ UNCHANGED <<st, pcid, sepoch, sent, lo, rem, first, spent>>
      [] m.t = "answer" /\ lo[p] /\ m.oid = pcid[p] ->
           /\ ch' = c
           /\ rem' = [rem EXCEPT ![p] = m.from]
           /\ lo' = [lo EXCEPT ![p] = FALSE]
           /\ ClearPend(p)
           /\ UNCHANGED <<st, pcid, sepoch, sent, held, out, first, spent>>
      [] m.t = "offer" ->
           \* role error: expected an answer
           /\ ch' = c
           /\ EndSess(p, FALSE, NoMsg)
      [] OTHER ->
           /\ ch' = c
           /\ ClearPend(p)
           /\ UNCHANGED <<st, pcid, sepoch, sent, lo, rem, held, out, first, spent>>

\* Answerer runSession and ingestRemoteSignal for one signal.
RecvAnswerer(p, m, c) ==
    CASE m.t = "offer" /\ rem[p] # 0 /\ m.oid # rem[p] ->
           \* replacesRemotePeerConnection: start over from this offer
           /\ ch' = c
           /\ EndSess(p, FALSE, m)
      [] m.t = "offer" /\ m.oid = rem[p] ->
           \* duplicate offer: replay the retained answer
           /\ ch' = c
           /\ out' = Push(p, Answer(m.oid, pcid[p]))
           /\ held' = [held EXCEPT ![p] = m]
           /\ ClearPend(p)
           /\ UNCHANGED <<st, pcid, sepoch, sent, lo, rem, first, spent>>
      [] m.t = "offer" /\ rem[p] = 0 ->
           /\ ch' = c
           /\ out' = Push(p, Answer(m.oid, pcid[p]))
           /\ rem' = [rem EXCEPT ![p] = m.oid]
           /\ held' = [held EXCEPT ![p] = m]
           /\ ClearPend(p)
           /\ UNCHANGED <<st, pcid, sepoch, sent, lo, first, spent>>
      [] OTHER ->
           \* role error: a request or an answer reached the answerer
           /\ ch' = c
           /\ EndSess(p, FALSE, NoMsg)

Recv(p) ==
    /\ st[p] # "idle" /\ HasMsg(p)
    /\ IF IsOfferer(p)
         THEN RecvOfferer(p, Msg(p), Consume(p))
         ELSE RecvAnswerer(p, Msg(p), Consume(p))
    /\ UNCHANGED <<pause, nextPc>> /\ UNCHANGED envVars

\* execute between sessions: keep an opening signal, drop the rest.
RecvIdle(p) ==
    /\ st[p] = "idle" /\ ch[p] # <<>> /\ ~KeyNext(p)
    /\ ch' = [ch EXCEPT ![p] = Tail(@)]
    /\ first' = [first EXCEPT ![p] = IF Opens(p, Head(ch[p])) THEN Head(ch[p]) ELSE @]
    /\ UNCHANGED <<sessVars, spent, pause, nextPc>> /\ UNCHANGED envVars

\* The data channel opens and executeLink publishes the link.
Link(p) ==
    /\ st[p] = "neg" /\ Paired
    /\ st' = [st EXCEPT ![p] = "linked"]
    /\ UNCHANGED <<pcid, sepoch, sent, lo, rem, pend, held, out, first, spent, pause, ch, nextPc>>
    /\ UNCHANGED envVars

\* unansweredSignal: the opening signal the session never read, or else an offer
\* request it read before any answer landed, or an offer whose answer it never
\* sent. It opens the session after one that ends early.
Owes(p) ==
    IF pend[p] # NoMsg THEN pend[p]
    ELSE IF ~IsOfferer(p) \/ rem[p] = 0 THEN held[p] ELSE NoMsg

\* A presence change ends a session whose link is not up.
EpochEnd(p) ==
    /\ st[p] = "neg" /\ sepoch[p] # epoch[p]
    /\ EndSess(p, FALSE, Owes(p))
    /\ UNCHANGED <<pause, ch, nextPc>> /\ UNCHANGED envVars

\* The counterpart PeerConnection closed: a linked session sees the remote
\* close the data channel, an unlinked one fails ICE. ICE may fail before the
\* answer is sent. The next session then answers the same offer and may fail the
\* same way until the key arrives, so Fails bounds those failures. The offerer
\* has moved on, so that offer is stale, but the answerer cannot tell this from
\* another ICE failure.
OrphanEnd(p) ==
    LET early == st[p] # "linked" /\ Owes(p) # NoMsg IN
    /\ Orphan(p)
    /\ early => fails < Fails
    /\ fails' = IF early THEN fails + 1 ELSE fails
    /\ EndSess(p, st[p] # "linked", IF early THEN Owes(p) ELSE NoMsg)
    /\ UNCHANGED <<pause, ch, nextPc, dialing, presence, epoch, toggles, cfails, closes, rejoins>>

\* Environment: ICE failure or lost path, both rearm. ICE checks start only
\* once the remote description is applied, so a PeerConnection without one
\* never fails. It may fail before the session sent its answer.
PCFail(p) ==
    /\ st[p] # "idle" /\ rem[p] # 0 /\ fails < Fails
    /\ fails' = fails + 1
    /\ EndSess(p, TRUE, Owes(p))
    /\ UNCHANGED <<pause, ch, nextPc, dialing, presence, epoch, toggles, cfails, closes, rejoins>>

\* Environment: a signal could not be sent. The next session starts after a
\* pause and answers the same remote signal.
SendFail(p) ==
    /\ out[p] # <<>> /\ known[p] /\ fails < Fails
    /\ fails' = fails + 1
    /\ pause' = [pause EXCEPT ![p] = TRUE]
    /\ EndSess(p, TRUE, Owes(p))
    /\ UNCHANGED <<ch, nextPc, dialing, presence, epoch, toggles, cfails, closes, rejoins>>

\* Environment: the link layer closes a link no local caller holds.
LocalClose(p) ==
    /\ st[p] = "linked" /\ ~dialing[p] /\ closes < Closes
    /\ closes' = closes + 1
    /\ EndSess(p, TRUE, NoMsg)
    /\ UNCHANGED <<pause, ch, nextPc, dialing, presence, epoch, toggles, fails, cfails, rejoins>>

Toggle(p) ==
    /\ toggles < Toggles
    /\ toggles' = toggles + 1
    /\ dialing' = [dialing EXCEPT ![p] = ~@]
    /\ UNCHANGED <<sessVars, first, spent, pause, ch, nextPc, presence, epoch, fails, cfails, closes, rejoins>>

\* A tracker starts over: it loses its session, the remote key and the record of
\* what it announced and asked.
Reset(p) ==
    /\ EndSess(p, TRUE, NoMsg)
    /\ pause' = [pause EXCEPT ![p] = FALSE]
    /\ known' = [known EXCEPT ![p] = Other(p) \notin hashed]
    /\ owed' = [owed EXCEPT ![p] = FALSE]
    /\ ann' = [ann EXCEPT ![p] = 0]
    /\ asked' = [asked EXCEPT ![p] = 0]

\* Environment: one peer's signaling session is replaced. The rejoining
\* peer attaches a new signaling session and the other peer sees a new
\* presence epoch, so both trackers observe a new presence, each in its own
\* time: signals of the new epoch can reach a tracker before it observes it.
\* A peer whose whole process restarted starts over in the new epoch.
Rejoin ==
    /\ rejoins < Rejoins
    /\ rejoins' = rejoins + 1
    /\ presence' = presence + 1
    /\ \/ UNCHANGED <<sessVars, first, spent, pause, epoch, known, ann, owed, asked>>
       \/ \E p \in Peers : Reset(p) /\ epoch' = [epoch EXCEPT ![p] = presence + 1]
    /\ UNCHANGED <<ch, nextPc, hashed, restarts, dialing, toggles, fails, cfails, closes>>

\* addSignal publishes the presence a tracker's signaling session reports.
Observe(p) ==
    /\ epoch[p] # presence
    /\ epoch' = [epoch EXCEPT ![p] = presence]
    /\ UNCHANGED <<sessVars, first, spent, pause, ch, nextPc, dialing, presence, toggles, fails, cfails, closes, rejoins>>

\* Environment: a transport restarts on a running signaling client. It loses its
\* session and the remote key, and the presence epoch stays.
Restart(p) ==
    /\ restarts < Restarts
    /\ restarts' = restarts + 1
    /\ Reset(p)
    /\ UNCHANGED <<ch, nextPc, hashed>> /\ UNCHANGED envVars

System(p) ==
    \/ Start(p) \/ PauseEnd(p) \/ Negotiate(p) \/ SendOut(p) \/ Recv(p) \/ RecvIdle(p)
    \/ Link(p) \/ EpochEnd(p) \/ OrphanEnd(p) \/ Observe(p)

Env(p) ==
    \/ ConstructFail(p) \/ PCFail(p) \/ SendFail(p) \/ LocalClose(p) \/ Toggle(p)

Next ==
    \/ (\E p \in Peers : System(p) \/ Env(p)) /\ UNCHANGED keyVars
    \/ Rejoin
    \/ \E p \in Peers : Announce(p) \/ AskKey(p) \/ RecvKey(p) \/ Restart(p)

Fairness ==
    \A p \in Peers :
        /\ WF_vars(Start(p) /\ UNCHANGED keyVars)
        /\ WF_vars(PauseEnd(p) /\ UNCHANGED keyVars)
        /\ WF_vars(Negotiate(p) /\ UNCHANGED keyVars)
        /\ WF_vars(SendOut(p) /\ UNCHANGED keyVars)
        /\ WF_vars(Recv(p) /\ UNCHANGED keyVars)
        /\ WF_vars(RecvIdle(p) /\ UNCHANGED keyVars)
        /\ WF_vars(Link(p) /\ UNCHANGED keyVars)
        /\ WF_vars(EpochEnd(p) /\ UNCHANGED keyVars)
        /\ WF_vars(OrphanEnd(p) /\ UNCHANGED keyVars)
        /\ WF_vars(Observe(p) /\ UNCHANGED keyVars)
        /\ WF_vars(Announce(p))
        /\ WF_vars(AskKey(p))
        /\ WF_vars(RecvKey(p))

Spec == Init /\ [][Next]_vars /\ Fairness

---------------------------------------------------------------------------
\* Only the offerer offers; only the answerer requests and answers.
RolesFixed ==
    \A p \in Peers : \A i \in 1..Len(ch[p]) :
        ch[p][i] \notin {Key, Ask} => ch[p][i].t \in (IF IsOfferer(p) THEN {"req", "answer"} ELSE {"offer"})

\* The answerer requests an offer only before it holds a remote
\* description, so no request trails its PeerConnection's answer.
RequestBeforeAnswer ==
    \A p \in Peers : \A i \in 1..Len(ch[p]) :
        ch[p][i].t = "req" =>
            /\ rem[p] # ch[p][i].from
            /\ \A j \in 1..(i - 1) :
                   ~(ch[p][j].t = "answer" /\ ch[p][j].from = ch[p][i].from)

\* Every sealed signal went to a peer whose key the sender knew. A sender that
\* restarted or rejoined may have lost the key since.
SealedToKnownKey ==
    (restarts = 0 /\ rejoins = 0) =>
        \A p \in Peers : \A i \in 1..Len(ch[p]) :
            ch[p][i] \notin {Key, Ask} => known[Other(p)]

\* A published link rests on an applied remote description.
LinkedHasRemote == \A p \in Peers : st[p] = "linked" => rem[p] # 0

\* The offerer only applies the answer to its own outstanding offer: the
\* answering PeerConnection, while it lives, holds that offer.
AnswerMatchesOffer ==
    \A p \in Peers :
        (IsOfferer(p) /\ rem[p] # 0 /\ rem[p] = pcid[Other(p)])
            => rem[Other(p)] = pcid[p]

BothLinked == st[1] = "linked" /\ st[2] = "linked" /\ Paired

\* The remote peer closed this side's link in the current presence epoch.
Declined(p) == st[p] = "idle" /\ first[p] = NoMsg /\ spent[p] = epoch[p]

\* Two peers that both dial link.
BothDialingLink ==
    (dialing[1] /\ dialing[2]) ~> (BothLinked \/ ~dialing[1] \/ ~dialing[2])

\* A dialing peer links unless the remote peer closed its link this epoch.
DialerLinks ==
    \A p \in Peers :
        dialing[p] ~> (st[p] = "linked" \/ ~dialing[p] \/ Declined(p))

\* A peer always learns the remote key.
KeyLearned == \A p \in Peers : ~known[p] ~> known[p]

\* A session whose counterpart closed tears down.
OrphanEnds == \A p \in Peers : Orphan(p) ~> ~Orphan(p)
=============================================================================

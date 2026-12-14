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
(* Bounds: DialerSets the sets of peers dialing at the start, Toggles dial *)
(* changes, Fails PeerConnection failures, ConstructFails construction     *)
(* failures, Closes local closes, Rejoins presence changes.                *)
(* SessionNegotiation.cfg checks the failure and close faults from every   *)
(* initial dialer set; SessionNegotiation-toggle.cfg adds one dial change  *)
(* with local closes; SessionNegotiation-rejoin.cfg checks one presence    *)
(* change with exactly one peer dialing, the case where a dropped opening  *)
(* signal strands the dialer. The faults are split across configs to keep  *)
(* each search small. TypeOK bounds the session ids and queue              *)
(* lengths the protocol reaches (MaxPC, MaxQ) without guarding any action, *)
(* so a negotiation livelock surfaces as a TypeOK failure.                 *)
(***************************************************************************)
EXTENDS Naturals, Sequences

CONSTANTS DialerSets, Toggles, Fails, ConstructFails, Closes, Rejoins, MaxPC, MaxQ

Peers == {1, 2}
Other(p) == 3 - p
IsOfferer(p) == p < Other(p)

NoMsg == [t |-> "none", oid |-> 0, from |-> 0]
Req(pc) == [t |-> "req", oid |-> 0, from |-> pc]
Offer(pc) == [t |-> "offer", oid |-> pc, from |-> pc]
Answer(oid, pc) == [t |-> "answer", oid |-> oid, from |-> pc]
Msgs == {NoMsg} \cup [t : {"req", "offer", "answer"}, oid : 0..MaxPC, from : 0..MaxPC]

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
    held,      \* offerer: last RequestOffer read before an answer landed
    ch,        \* in-order signals addressed to each peer
    nextPc,    \* next fresh PeerConnection id
    toggles, fails, cfails, closes, rejoins

sessVars == <<st, pcid, sepoch, sent, lo, rem, pend, held>>
envVars == <<dialing, presence, epoch, toggles, fails, cfails, closes, rejoins>>
vars == <<dialing, presence, epoch, spent, first, pause, st, pcid, sepoch, sent, lo,
          rem, pend, held, ch, nextPc, toggles, fails, cfails, closes, rejoins>>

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
    /\ nextPc \in 1..(MaxPC + 1)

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
    /\ ch = [p \in Peers |-> <<>>]
    /\ nextPc = 1
    /\ toggles = 0 /\ fails = 0 /\ cfails = 0 /\ closes = 0 /\ rejoins = 0

Send(c, q, m) == [c EXCEPT ![q] = Append(@, m)]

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
    /\ UNCHANGED <<sent, lo, rem, held, spent, pause, ch>> /\ UNCHANGED envVars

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
              /\ ch' = Send(ch, Other(p), Offer(pcid[p]))
         ELSE /\ ch' = IF rem[p] = 0 THEN Send(ch, Other(p), Req(pcid[p])) ELSE ch
              /\ UNCHANGED lo
    /\ UNCHANGED <<st, pcid, sepoch, rem, pend, held, first, spent, pause, nextPc>>
    /\ UNCHANGED envVars

HasMsg(p) == pend[p] # NoMsg \/ ch[p] # <<>>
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
           /\ ch' = IF lo[p] THEN Send(c, Other(p), Offer(pcid[p])) ELSE c
           /\ held' = [held EXCEPT ![p] = m]
           /\ ClearPend(p)
           /\ UNCHANGED <<st, pcid, sepoch, sent, lo, rem, first, spent>>
      [] m.t = "answer" /\ lo[p] /\ m.oid = pcid[p] ->
           /\ ch' = c
           /\ rem' = [rem EXCEPT ![p] = m.from]
           /\ lo' = [lo EXCEPT ![p] = FALSE]
           /\ ClearPend(p)
           /\ UNCHANGED <<st, pcid, sepoch, sent, held, first, spent>>
      [] m.t = "offer" ->
           \* role error: expected an answer
           /\ ch' = c
           /\ EndSess(p, FALSE, NoMsg)
      [] OTHER ->
           /\ ch' = c
           /\ ClearPend(p)
           /\ UNCHANGED <<st, pcid, sepoch, sent, lo, rem, held, first, spent>>

\* Answerer runSession and ingestRemoteSignal for one signal.
RecvAnswerer(p, m, c) ==
    CASE m.t = "offer" /\ rem[p] # 0 /\ m.oid # rem[p] ->
           \* replacesRemotePeerConnection: start over from this offer
           /\ ch' = c
           /\ EndSess(p, FALSE, m)
      [] m.t = "offer" /\ m.oid = rem[p] ->
           \* duplicate offer: replay the retained answer
           /\ ch' = Send(c, Other(p), Answer(m.oid, pcid[p]))
           /\ ClearPend(p)
           /\ UNCHANGED <<st, pcid, sepoch, sent, lo, rem, held, first, spent>>
      [] m.t = "offer" /\ rem[p] = 0 ->
           /\ ch' = Send(c, Other(p), Answer(m.oid, pcid[p]))
           /\ rem' = [rem EXCEPT ![p] = m.oid]
           /\ ClearPend(p)
           /\ UNCHANGED <<st, pcid, sepoch, sent, lo, held, first, spent>>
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
    /\ st[p] = "idle" /\ ch[p] # <<>>
    /\ ch' = [ch EXCEPT ![p] = Tail(@)]
    /\ first' = [first EXCEPT ![p] = IF Opens(p, Head(ch[p])) THEN Head(ch[p]) ELSE @]
    /\ UNCHANGED <<sessVars, spent, pause, nextPc>> /\ UNCHANGED envVars

\* The data channel opens and executeLink publishes the link.
Link(p) ==
    /\ st[p] = "neg" /\ Paired
    /\ st' = [st EXCEPT ![p] = "linked"]
    /\ UNCHANGED <<pcid, sepoch, sent, lo, rem, pend, held, first, spent, pause, ch, nextPc>>
    /\ UNCHANGED envVars

\* A presence change ends a session whose link is not up. The opening
\* signal the session never read, or else an offer request it read before
\* any answer landed, opens the next session (unansweredSignal).
EpochEnd(p) ==
    /\ st[p] = "neg" /\ sepoch[p] # epoch[p]
    /\ EndSess(p, FALSE, IF pend[p] # NoMsg THEN pend[p]
                         ELSE IF rem[p] = 0 THEN held[p] ELSE NoMsg)
    /\ UNCHANGED <<pause, ch, nextPc>> /\ UNCHANGED envVars

\* The counterpart PeerConnection closed: a linked session sees the remote
\* close the data channel, an unlinked one fails ICE.
OrphanEnd(p) ==
    /\ Orphan(p)
    /\ EndSess(p, st[p] # "linked", NoMsg)
    /\ UNCHANGED <<pause, ch, nextPc>> /\ UNCHANGED envVars

\* Environment: ICE failure or lost path, both rearm. ICE checks start only
\* once the remote description is applied, so a PeerConnection without one
\* never fails.
PCFail(p) ==
    /\ st[p] # "idle" /\ rem[p] # 0 /\ fails < Fails
    /\ fails' = fails + 1
    /\ EndSess(p, TRUE, NoMsg)
    /\ UNCHANGED <<pause, ch, nextPc, dialing, presence, epoch, toggles, cfails, closes, rejoins>>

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

\* Environment: one peer's signaling session is replaced. The rejoining
\* peer attaches a new signaling session and the other peer sees a new
\* presence epoch, so both trackers observe a new presence, each in its own
\* time: signals of the new epoch can reach a tracker before it observes it.
Rejoin ==
    /\ rejoins < Rejoins
    /\ rejoins' = rejoins + 1
    /\ presence' = presence + 1
    /\ UNCHANGED <<sessVars, first, spent, pause, ch, nextPc, dialing, epoch, toggles, fails, cfails, closes>>

\* addSignal publishes the presence a tracker's signaling session reports.
Observe(p) ==
    /\ epoch[p] # presence
    /\ epoch' = [epoch EXCEPT ![p] = presence]
    /\ UNCHANGED <<sessVars, first, spent, pause, ch, nextPc, dialing, presence, toggles, fails, cfails, closes, rejoins>>

System(p) ==
    \/ Start(p) \/ PauseEnd(p) \/ Negotiate(p) \/ Recv(p) \/ RecvIdle(p)
    \/ Link(p) \/ EpochEnd(p) \/ OrphanEnd(p) \/ Observe(p)

Env(p) ==
    \/ ConstructFail(p) \/ PCFail(p) \/ LocalClose(p) \/ Toggle(p)

Next == Rejoin \/ \E p \in Peers : System(p) \/ Env(p)

Fairness ==
    \A p \in Peers :
        /\ WF_vars(Start(p))
        /\ WF_vars(PauseEnd(p))
        /\ WF_vars(Negotiate(p))
        /\ WF_vars(Recv(p))
        /\ WF_vars(RecvIdle(p))
        /\ WF_vars(Link(p))
        /\ WF_vars(EpochEnd(p))
        /\ WF_vars(OrphanEnd(p))
        /\ WF_vars(Observe(p))

Spec == Init /\ [][Next]_vars /\ Fairness

---------------------------------------------------------------------------
\* Only the offerer offers; only the answerer requests and answers.
RolesFixed ==
    \A p \in Peers : \A i \in 1..Len(ch[p]) :
        ch[p][i].t \in (IF IsOfferer(p) THEN {"req", "answer"} ELSE {"offer"})

\* The answerer requests an offer only before it holds a remote
\* description, so no request trails its PeerConnection's answer.
RequestBeforeAnswer ==
    \A p \in Peers : \A i \in 1..Len(ch[p]) :
        ch[p][i].t = "req" =>
            /\ rem[p] # ch[p][i].from
            /\ \A j \in 1..(i - 1) :
                   ~(ch[p][j].t = "answer" /\ ch[p][j].from = ch[p][i].from)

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

\* A session whose counterpart closed tears down.
OrphanEnds == \A p \in Peers : Orphan(p) ~> ~Orphan(p)
=============================================================================

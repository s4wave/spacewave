---- MODULE PairCodeScreen ----
\* What the pair page (PairCodePage) offers the person on the Device that
\* joins another Device's account, over the pairing engine's status.
\*
\* The page starts on the code entry step, or on the direct step for a
\* /pair/direct or offer link. Connect resolves the code at the relay
\* (CompletePairing); the direct step accepts the other Device's offer
\* (AcceptLocalPairingOffer) and shows the answer until the direct link comes
\* up or fails. The verify step draws PairingVerificationStep over the
\* Session's pairing status: progress before the emoji, the account choice
\* (SelectAccount), the emoji (ConfirmSAS), the wait for the other Device,
\* enrollment, and the failure screen. The done step draws
\* LinkDeviceDoneStep over ConfirmPairing.
\*
\* Abstraction: the code field holds a live code, one that expired while the
\* person typed it (the page cannot know), one this page already used, or
\* one the relay refused to this page. The other Device may leave at any
\* time. Engine deadlines (connectTimeout, prepareTimeout, approvalTimeout,
\* the direct link's 60 s wait) fire fairly; people act without fairness.
\* Back and Open account leave for another screen and are not followed.
EXTENDS Naturals

VARIABLES mode, step, field, ready, status, offer, link, result, peer, differ
vars == <<mode, step, field, ready, status, offer, link, result, peer, differ>>

People == {"person"}
Buttons == {"connect", "useQr", "back", "acceptOffer", "choose", "cancel",
            "approve", "abort", "tryAgain", "open", "linkMore"}

Init ==
  /\ mode \in {"code", "direct"}
  /\ step = IF mode = "code" THEN "enter" ELSE "direct"
  /\ field = "empty"
  /\ ready = FALSE
  /\ status = "progress"
  /\ offer = "empty"
  /\ link = "waiting"
  /\ result = "loading"
  /\ peer = "here"
  /\ differ \in BOOLEAN

\* The page tells the person the direct link failed.
ReportsLinkFailure == TRUE

Shown(p) ==
  CASE step = "enter" ->
         {"back", "useQr"}
           \cup (IF ready /\ field \notin {"empty", "refused"} THEN {"connect"} ELSE {})
    [] step = "direct" ->
         {"back"} \cup (IF ready /\ offer = "pasted" THEN {"acceptOffer"} ELSE {})
    [] step = "answer" -> {"back"}
    [] step = "verify" ->
         CASE status = "choosing" -> {"choose", "cancel"}
           [] status = "emoji" -> {"approve", "abort"}
           [] status = "failed" -> {"tryAgain"}
           [] OTHER -> {}
    [] step = "done" ->
         CASE result = "ok" -> {"open", "linkMore"}
           [] result = "failed" -> {"tryAgain"}
           [] OTHER -> {}
    [] OTHER -> {}

\* What the enforcing components accept: the relay resolves a code it still
\* holds (an expired one gets the not-found answer, which the page cannot
\* predict), the Session needs the root or a mounted Session, SelectAccount
\* needs SelectingAccount, ConfirmSAS decides only on the emoji, and a cancel
\* stops the pairing only before enrollment sends the grant.
Allowed(p, b) ==
  \/ b = "connect" /\ step = "enter" /\ ready /\ field \in {"live", "expired"}
  \/ b \in {"useQr", "back"}
  \/ b = "acceptOffer" /\ ready /\ offer = "pasted"
  \/ b = "choose" /\ step = "verify" /\ status = "choosing"
  \/ b = "cancel" /\ step = "verify" /\ status \in {"progress", "choosing", "emoji", "waitRemote"}
  \/ b \in {"approve", "abort"} /\ step = "verify" /\ status = "emoji"
  \/ b = "tryAgain" /\ step \in {"verify", "done"}
  \/ b \in {"open", "linkMore"} /\ step = "done" /\ result = "ok"

Hint(p) ==
  CASE step = "resolving" -> "Connecting"
    [] step = "accepting" -> "Accepting the offer"
    [] step = "answer" -> "Share this response"
    [] step = "verify" /\ status = "progress" -> "Connecting to the other device"
    [] step = "verify" /\ status = "waitRemote" -> "Waiting for the other device"
    [] step = "verify" /\ status = "enrolling" -> "Linking this device"
    [] step = "done" /\ result = "loading" -> "Finishing"
    [] OTHER -> ""

\* A new attempt: the relay consumed the code, so the field starts empty.
Restart ==
  /\ step' = IF mode = "direct" THEN "direct" ELSE "enter"
  /\ field' = "empty"
  /\ offer' = "empty"
  /\ status' = "progress"
  /\ link' = "waiting"
  /\ result' = "loading"
  /\ UNCHANGED <<mode, ready, peer, differ>>

\* The person presses a button the page shows.
Press(b) == b \in Shown("person")

Type ==
  /\ step = "enter" /\ field' = "live"
  /\ UNCHANGED <<mode, step, ready, status, offer, link, result, peer, differ>>
Paste ==
  /\ step = "direct" /\ offer' = "pasted"
  /\ UNCHANGED <<mode, step, field, ready, status, link, result, peer, differ>>
PressConnect ==
  /\ Press("connect") /\ step' = "resolving"
  /\ UNCHANGED <<mode, field, ready, status, offer, link, result, peer, differ>>
PressUseQr ==
  /\ Press("useQr") /\ step' = "direct"
  /\ UNCHANGED <<mode, field, ready, status, offer, link, result, peer, differ>>
PressAccept ==
  /\ Press("acceptOffer") /\ step' = "accepting"
  /\ UNCHANGED <<mode, field, ready, status, offer, link, result, peer, differ>>
PressChoose ==
  /\ Press("choose") /\ status' = "emoji"
  /\ UNCHANGED <<mode, step, field, ready, offer, link, result, peer, differ>>
PressApprove ==
  /\ Press("approve") /\ status' = "waitRemote"
  /\ UNCHANGED <<mode, step, field, ready, offer, link, result, peer, differ>>
\* Cancel and abort confirm the refusal, then start over.
PressStop == (Press("cancel") \/ Press("abort")) /\ Restart
PressRetry == (Press("tryAgain") \/ Press("linkMore")) /\ Restart
\* Back and Open account leave for another screen, which is not followed.
PressAway == (Press("back") \/ Press("open")) /\ UNCHANGED vars
PersonNext ==
  PressAway \/ Type \/ Paste \/ PressConnect \/ PressUseQr \/ PressAccept \/ PressChoose
    \/ PressApprove \/ PressStop \/ PressRetry

\* The other Device's code expires, or the other Device goes away.
Expire ==
  /\ field = "live" /\ field' = "expired"
  /\ UNCHANGED <<mode, step, ready, status, offer, link, result, peer, differ>>
Leave ==
  /\ peer = "here" /\ peer' = "gone"
  /\ UNCHANGED <<mode, step, field, ready, status, offer, link, result, differ>>
\* The root resource, and with it a Session, loads.
Load ==
  /\ ~ready /\ ready' = TRUE
  /\ UNCHANGED <<mode, step, field, status, offer, link, result, peer, differ>>

Resolved ==
  /\ step = "resolving"
  /\ IF field = "live"
       THEN step' = "verify" /\ status' = "progress" /\ field' = "used"
       ELSE step' = "enter" /\ field' = "refused" /\ UNCHANGED status
  /\ UNCHANGED <<mode, ready, offer, link, result, peer, differ>>
Accepted ==
  /\ step = "accepting" /\ step' = "answer" /\ link' = "waiting"
  /\ UNCHANGED <<mode, field, ready, status, offer, result, peer, differ>>
Linked ==
  /\ step = "answer" /\ link = "waiting" /\ peer = "here"
  /\ step' = "verify" /\ status' = "progress"
  /\ UNCHANGED <<mode, field, ready, offer, link, result, peer, differ>>
LinkFails ==
  /\ step = "answer" /\ link = "waiting" /\ link' = "failed"
  /\ UNCHANGED <<mode, step, field, ready, status, offer, result, peer, differ>>
NoticeLinkFailure ==
  /\ step = "answer" /\ link = "failed" /\ ReportsLinkFailure
  /\ step' = "direct" /\ offer' = "empty"
  /\ UNCHANGED <<mode, field, ready, status, link, result, peer, differ>>
\* The pairing stream opens and the accounts cross.
Exchange ==
  /\ step = "verify" /\ status = "progress" /\ peer = "here"
  /\ status' = IF differ THEN "choosing" ELSE "emoji"
  /\ UNCHANGED <<mode, step, field, ready, offer, link, result, peer, differ>>
\* runRelay's connect deadline.
ConnTimeout ==
  /\ step = "verify" /\ status = "progress"
  /\ status' = "failed"
  /\ UNCHANGED <<mode, step, field, ready, offer, link, result, peer, differ>>
\* Prepare and approval deadlines, rejection by the other person, or the
\* other Device leaving end the exchange.
ExchangeEnds ==
  /\ step = "verify" /\ status \in {"choosing", "emoji", "waitRemote", "enrolling"}
  /\ status = "enrolling" => peer = "gone"
  /\ status' = "failed"
  /\ UNCHANGED <<mode, step, field, ready, offer, link, result, peer, differ>>
OtherApproves ==
  /\ step = "verify" /\ status = "waitRemote" /\ peer = "here"
  /\ status' = "enrolling"
  /\ UNCHANGED <<mode, step, field, ready, offer, link, result, peer, differ>>
Enrolled ==
  /\ step = "verify" /\ status = "enrolling" /\ peer = "here"
  /\ step' = "done" /\ result' = "loading"
  /\ UNCHANGED <<mode, field, ready, status, offer, link, peer, differ>>
Confirmed ==
  /\ step = "done" /\ result = "loading"
  /\ result' \in {"ok", "failed"}
  /\ UNCHANGED <<mode, step, field, ready, status, offer, link, peer, differ>>
Engine ==
  Resolved \/ Accepted \/ Linked \/ LinkFails \/ NoticeLinkFailure \/ Exchange
    \/ ConnTimeout \/ ExchangeEnds \/ OtherApproves \/ Enrolled \/ Confirmed

Next == PersonNext \/ Expire \/ Leave \/ Load \/ Engine
Spec == Init /\ [][Next]_vars /\ WF_vars(Engine) /\ WF_vars(Load)

TypeOK ==
  /\ mode \in {"code", "direct"}
  /\ step \in {"enter", "resolving", "direct", "accepting", "answer", "verify", "done"}
  /\ field \in {"empty", "live", "expired", "used", "refused"}
  /\ ready \in BOOLEAN
  /\ status \in {"progress", "choosing", "emoji", "waitRemote", "enrolling", "failed"}
  /\ offer \in {"empty", "pasted"}
  /\ link \in {"waiting", "failed"}
  /\ result \in {"loading", "ok", "failed"}
  /\ peer \in {"here", "gone"}
  /\ differ \in BOOLEAN

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* A screen that only waits ends in one with something to do.
Waiting ==
  \/ step \in {"resolving", "accepting", "answer"}
  \/ step = "verify" /\ status \in {"progress", "waitRemote", "enrolling"}
  \/ step = "done" /\ result = "loading"
WaitsEnd == Waiting ~> ~Waiting
====

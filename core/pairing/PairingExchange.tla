---- MODULE PairingExchange ----
\* A pairing code's attempt between the Device that registers it, the
\* offerer O (GenerateCode), and the Device that types it, the receiver R
\* (ResolveCode, then CompletePeer). Each side runs runRelay on its Session
\* transport: R links to the peer its code resolved to; both solicit the
\* pairing-confirm stream (runSolicit); runStream then exchanges accounts,
\* lets R's person choose the account outcome when the accounts differ,
\* shows the emoji to both people, exchanges approvals, enrolls and ends
\* with a joint Complete.
\*
\* Abstraction: one code and its two Devices. The stranger S is any other
\* peer linked to a Session bus that solicits pairing-confirm, such as a
\* Device already linked for sync; S approves anything. Time is abstract:
\* each deadline (connectTimeout, prepareTimeout, approvalTimeout, the
\* relay's codeLifetime) may fire whenever its wait is open, and the engine
\* takes its steps fairly. The offerer's connect deadline is codeLifetime +
\* connectTimeout, so it fires only after the relay forgot the code and any
\* receiver that resolved it ran out its own connect window. People act
\* without fairness. Cancel is ConfirmSAS(false) from a screen that offers
\* it, which is never during enrollment. The emoji match exactly when both
\* streams join O and R. Account lists, keys, the SelectionContext hash and
\* the enrollment RPCs are folded into the choice and grant steps; the
\* source side, whose account is granted, is O.
EXTENDS Naturals

CONSTANT Faults \* subset of {"stranger", "leave"}

VARIABLES relay, resolves, bound, st, with, choice, seen, dec, granted, differ
vars == <<relay, resolves, bound, st, with, choice, seen, dec, granted, differ>>

Sides == {"O", "R"}
Terminal == {"confirmed", "failed", "connTimeout", "confTimeout", "rejected", "gone"}
Phase == {"enter", "code", "waiting", "connected", "exchanging", "choosing",
          "verifying", "waitRemote", "enrolling"} \cup Terminal

Init ==
  /\ relay = "registered"
  /\ resolves = 0
  /\ bound = "none"
  /\ st = [d \in Sides |-> IF d = "O" THEN "code" ELSE "enter"]
  /\ with = [d \in Sides |-> "none"]
  /\ choice = "none"
  /\ seen = "none"
  /\ dec = [d \in Sides |-> "none"]
  /\ granted = "none"
  /\ differ \in BOOLEAN

\* The peer each side's solicitation accepts: R only the peer its code
\* resolved to, O anyone, as it cannot know who resolves the code.
Admits(p) == p = bound
\* A peer offering a pairing-confirm stream to R.
Solicits(p) ==
  IF p = "O" THEN st.O = "code" /\ with.O = "none"
  ELSE "stranger" \in Faults
\* The emoji the two people compare match only on the honest pair.
Match == with.R = "O" /\ with.O = "R"
\* A partner's approval as the side sees it; the stranger approves anything.
Yes(p) == IF p = "S" THEN TRUE ELSE dec[p] = "yes"
\* The grant names the account the person chose, after both approved. O
\* judges by the stream it holds: R's approval and choice already crossed it,
\* even if R's person has since started over.
Chosen ==
  /\ with.O = "R" /\ choice # "none" /\ seen = choice
  /\ dec.O = "yes" /\ dec.R = "yes"
  /\ (differ => choice \in {"A", "B"})

\* R's person presses Connect: the relay hands out the code once.
Resolve ==
  /\ st.R = "enter" /\ relay = "registered"
  /\ relay' = "consumed"
  /\ resolves' = IF resolves < 2 THEN resolves + 1 ELSE 2
  /\ bound' = "O"
  /\ st' = [st EXCEPT !.R = "waiting"]
  /\ UNCHANGED <<with, choice, seen, dec, granted, differ>>
\* A consumed or expired code is refused, and no attempt starts.
ResolveRefused ==
  /\ st.R = "enter" /\ relay # "registered"
  /\ st' = [st EXCEPT !.R = "failed"]
  /\ UNCHANGED <<relay, resolves, bound, with, choice, seen, dec, granted, differ>>
\* R's person starts over after an attempt ended. What R already sent on the
\* old stream stays sent.
Retry ==
  /\ st.R \in Terminal \ {"confirmed"}
  /\ st' = [st EXCEPT !.R = "enter"]
  /\ with' = [with EXCEPT !.R = "none"]
  /\ UNCHANGED <<relay, resolves, bound, choice, seen, dec, granted, differ>>
Expire ==
  /\ relay = "registered" /\ relay' = "expired"
  /\ UNCHANGED <<resolves, bound, st, with, choice, seen, dec, granted, differ>>

Link ==
  /\ st.R = "waiting" /\ st.O # "gone"
  /\ st' = [st EXCEPT !.R = "connected"]
  /\ UNCHANGED <<relay, resolves, bound, with, choice, seen, dec, granted, differ>>
\* R accepts a soliciting peer's stream; with O both sides join at once.
AcceptR(p) ==
  /\ st.R = "connected" /\ with.R = "none" /\ Admits(p) /\ Solicits(p)
  /\ IF p = "O"
       THEN /\ with' = [with EXCEPT !.R = "O", !.O = "R"]
            /\ st' = [st EXCEPT !.R = "exchanging", !.O = "exchanging"]
       ELSE /\ with' = [with EXCEPT !.R = p]
            /\ st' = [st EXCEPT !.R = "exchanging"]
  /\ UNCHANGED <<relay, resolves, bound, choice, seen, dec, granted, differ>>
AcceptO ==
  /\ "stranger" \in Faults /\ st.O = "code" /\ with.O = "none"
  /\ with' = [with EXCEPT !.O = "S"]
  /\ st' = [st EXCEPT !.O = "exchanging"]
  /\ UNCHANGED <<relay, resolves, bound, choice, seen, dec, granted, differ>>

\* chooseAccount: differing accounts wait for R's person.
AccountsR ==
  /\ st.R = "exchanging"
  /\ IF differ
       THEN st' = [st EXCEPT !.R = "choosing"] /\ UNCHANGED choice
       ELSE st' = [st EXCEPT !.R = "verifying"] /\ choice' = "default"
  /\ UNCHANGED <<relay, resolves, bound, with, seen, dec, granted, differ>>
Select(c) ==
  /\ st.R = "choosing"
  /\ choice' = c
  /\ st' = [st EXCEPT !.R = "verifying"]
  /\ UNCHANGED <<relay, resolves, bound, with, seen, dec, granted, differ>>
\* O checks the choice frame its partner sent.
ChoiceArrives ==
  /\ st.O = "exchanging"
  /\ with.O = "S" \/ (with.O = "R" /\ with.R = "O" /\ choice # "none")
  /\ seen' = IF with.O = "S" THEN "A" ELSE choice
  /\ st' = [st EXCEPT !.O = "verifying"]
  /\ UNCHANGED <<relay, resolves, bound, with, choice, dec, granted, differ>>

Approve(d) ==
  /\ st[d] = "verifying" /\ Match
  /\ dec' = [dec EXCEPT ![d] = "yes"]
  /\ st' = [st EXCEPT ![d] = "waitRemote"]
  /\ UNCHANGED <<relay, resolves, bound, with, choice, seen, granted, differ>>
Reject(d) ==
  /\ st[d] = "verifying"
  /\ dec' = [dec EXCEPT ![d] = "no"]
  /\ st' = [st EXCEPT ![d] = "rejected"]
  /\ UNCHANGED <<relay, resolves, bound, with, choice, seen, granted, differ>>
Cancel(d) ==
  /\ st[d] \in {"code", "waiting", "connected", "exchanging", "choosing", "waitRemote"}
  /\ st' = [st EXCEPT ![d] = "rejected"]
  /\ UNCHANGED <<relay, resolves, bound, with, choice, seen, dec, granted, differ>>
\* The offerer closes the app.
Leave ==
  /\ "leave" \in Faults /\ st.O \notin Terminal
  /\ st' = [st EXCEPT !.O = "gone"]
  /\ UNCHANGED <<relay, resolves, bound, with, choice, seen, dec, granted, differ>>

\* Enrollment starts once both approvals crossed.
Enroll(d) ==
  /\ st[d] = "waitRemote" /\ with[d] # "none" /\ Yes(with[d])
  /\ st' = [st EXCEPT ![d] = "enrolling"]
  /\ UNCHANGED <<relay, resolves, bound, with, choice, seen, dec, granted, differ>>
Grant ==
  /\ st.O = "enrolling" /\ granted = "none"
  /\ granted' = IF Chosen THEN "ok" ELSE "bad"
  /\ UNCHANGED <<relay, resolves, bound, st, with, choice, seen, dec, differ>>
Complete ==
  /\ st.O = "enrolling" /\ st.R = "enrolling" /\ Match /\ granted # "none"
  /\ st' = [d \in Sides |-> "confirmed"]
  /\ UNCHANGED <<relay, resolves, bound, with, choice, seen, dec, granted, differ>>

\* The stream ends when the partner ended or started over.
PartnerGone(d) ==
  LET p == with[d] IN
    /\ p \in Sides
    /\ \/ st[p] \in (Terminal \ {"confirmed"}) \cup {"enter", "waiting", "connected"}
       \/ with[p] # d
Drop(d) ==
  /\ st[d] \in {"exchanging", "choosing", "verifying", "waitRemote", "enrolling"}
  /\ PartnerGone(d)
  /\ st' = [st EXCEPT ![d] = "failed"]
  /\ UNCHANGED <<relay, resolves, bound, with, choice, seen, dec, granted, differ>>
PrepareTimeout(d) ==
  /\ st[d] \in {"exchanging", "choosing"}
  /\ st' = [st EXCEPT ![d] = "failed"]
  /\ UNCHANGED <<relay, resolves, bound, with, choice, seen, dec, granted, differ>>
ConfTimeout(d) ==
  /\ st[d] \in {"verifying", "waitRemote"}
  /\ st' = [st EXCEPT ![d] = "confTimeout"]
  /\ UNCHANGED <<relay, resolves, bound, with, choice, seen, dec, granted, differ>>
\* runRelay's connect deadline on each side.
ConnTimeout(d) ==
  /\ IF d = "R"
       THEN st.R \in {"waiting", "connected"}
       ELSE /\ st.O = "code" /\ with.O = "none" /\ relay # "registered"
            /\ st.R \notin {"waiting", "connected"}
  /\ st' = [st EXCEPT ![d] = "connTimeout"]
  /\ UNCHANGED <<relay, resolves, bound, with, choice, seen, dec, granted, differ>>

Person ==
  \/ Resolve \/ ResolveRefused \/ Retry
  \/ \E c \in {"A", "B"} : Select(c)
  \/ \E d \in Sides : Approve(d) \/ Reject(d) \/ Cancel(d)
Engine ==
  \/ Expire \/ Link \/ AcceptR("O") \/ AccountsR \/ ChoiceArrives \/ Grant \/ Complete
  \/ \E d \in Sides :
       Enroll(d) \/ Drop(d) \/ PrepareTimeout(d) \/ ConfTimeout(d) \/ ConnTimeout(d)
\* Both attempts ended; the screens rest.
Done == st.O \in Terminal /\ st.R \in Terminal \cup {"enter"} /\ UNCHANGED vars
\* Faults happen at most when they happen; nothing waits for them.
Fault == Leave \/ AcceptO \/ AcceptR("S")
Next == Person \/ Engine \/ Fault \/ Done

Spec == Init /\ [][Next]_vars /\ WF_vars(Engine)

TypeOK ==
  /\ relay \in {"registered", "consumed", "expired"}
  /\ resolves \in 0..2
  /\ bound \in {"none", "O"}
  /\ st \in [Sides -> Phase]
  /\ with \in [Sides -> {"none", "O", "R", "S"}]
  /\ choice \in {"none", "default", "A", "B"}
  /\ seen \in {"none", "default", "A", "B"}
  /\ dec \in [Sides -> {"none", "yes", "no"}]
  /\ granted \in {"none", "ok", "bad"}
  /\ differ \in BOOLEAN

\* R's stream comes only from the Device its code resolved to.
BoundToResolvedPeer == with.R \in {"none", bound}
\* O reviews the very choice R's person made; it never changes afterward.
ChoiceFixed == seen # "none" /\ Match => seen = choice
\* A Device is granted only to the confirmed pair and the chosen account.
GrantOnlyAsChosen == granted # "bad"
\* A replayed code never starts a second attempt.
CodeResolvesOnce == resolves <= 1
\* Every attempt ends, whatever the people do.
AttemptsEnd == <>(st.O \in Terminal /\ st.R \in Terminal \cup {"enter"})
\* Non-vacuity: config mutants expect these to break.
NeverGranted == granted = "none"
====

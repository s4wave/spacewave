---- MODULE ApprovalCard ----
EXTENDS Naturals
\* The approval card: asks answered one at a time, with a step counter to
\* move between them. An ask offers options, picked one at a time (radio)
\* or several (check), and a line for an answer in the person's own words.
\* A radio pick sends at once; checks and words send with Send.
\*
\* The caller owns each ask's phase, as the World reports it: open, its
\* answer sending, failed with the answer kept for a retry, confirmed,
\* closed by an answer elsewhere or a dismissal, or expired. The card owns
\* which ask it shows and the draft of each. ApprovalCard.mutants.json lists
\* the refuted designs and the rule each breaks.

People == {"person"}
Buttons == {"pick", "type", "send", "retry", "prev", "next"}

\* Two asks, the first radio and the second check, so the counter and both
\* kinds are in reach.
Asks == {1, 2}
Kind == [a \in Asks |-> IF a = 1 THEN "radio" ELSE "check"]

Phases == {"open", "sending", "failed", "confirmed", "closed", "expired"}

\* phase: each ask's phase. draft: whether each ask holds a checked option
\* or words to send. at: the ask on screen. online: whether answers can
\* reach the Space.
VARIABLES phase, draft, at, online
vars == <<phase, draft, at, online>>

\* Answerable is an ask the person may still answer from this card.
Answerable == phase[at] \in {"open", "failed"} /\ online

\* The presses on screen, derived from the state alone.
Shown(p) ==
  (IF Answerable THEN {"pick", "type"} ELSE {})
  \cup (IF Answerable /\ draft[at] = "some" THEN {"send"} ELSE {})
  \cup (IF phase[at] = "failed" /\ online THEN {"retry"} ELSE {})
  \cup (IF at > 1 THEN {"prev"} ELSE {})
  \cup (IF at < 2 THEN {"next"} ELSE {})

\* What the card and its caller accept: an answer needs an answerable ask,
\* Send a draft, a retry the failed answer and a connection.
Allowed(p, b) ==
  CASE b \in {"pick", "type"} -> Answerable
    [] b = "send" -> Answerable /\ draft[at] = "some"
    [] b = "retry" -> phase[at] = "failed" /\ online
    [] b = "prev" -> at > 1
    [] b = "next" -> at < 2
    [] OTHER -> FALSE

\* What the card says about the ask on screen while it takes no answer.
Hint(p) ==
  CASE phase[at] = "sending" -> "Sending"
    [] phase[at] = "confirmed" -> "Answered"
    [] phase[at] = "closed" -> "Closed"
    [] phase[at] = "expired" -> "Expired"
    [] ~online -> "Offline"
    [] OTHER -> ""

Press(b) == b \in Shown("person")

Init ==
  /\ phase = [a \in Asks |-> "open"]
  /\ draft = [a \in Asks |-> "none"]
  /\ at = 1 /\ online = TRUE

\* A radio pick is the answer and sends it; a check pick toggles one
\* option, which may leave the draft empty or not.
Pick ==
  /\ Press("pick")
  /\ IF Kind[at] = "radio"
       THEN phase' = [phase EXCEPT ![at] = "sending"] /\ UNCHANGED draft
       ELSE \E d \in {"none", "some"} :
              draft' = [draft EXCEPT ![at] = d] /\ UNCHANGED phase
  /\ UNCHANGED <<at, online>>

\* Typing writes or clears the ask's own words.
Type ==
  /\ Press("type")
  /\ \E d \in {"none", "some"} : draft' = [draft EXCEPT ![at] = d]
  /\ UNCHANGED <<phase, at, online>>

\* Send hands the checked options or the words to the caller; the draft
\* stays, so a refused answer can be edited.
Send ==
  /\ Press("send")
  /\ phase' = [phase EXCEPT ![at] = "sending"]
  /\ UNCHANGED <<draft, at, online>>

\* Retry sends the refused answer again.
Retry ==
  /\ Press("retry")
  /\ phase' = [phase EXCEPT ![at] = "sending"]
  /\ UNCHANGED <<draft, at, online>>

Prev == Press("prev") /\ at' = at - 1 /\ UNCHANGED <<phase, draft, online>>
Next_ == Press("next") /\ at' = at + 1 /\ UNCHANGED <<phase, draft, online>>

\* Other is the ask off screen.
Other == 3 - at

\* The Space settles a sent answer: it records it, refuses it, or another
\* answer closed the ask first. A refused answer keeps its draft for an
\* edit; an ask that closes drops its draft with its controls. Each action
\* names its ask without a bound name (at, or Other), because the chart
\* draws an action from its innermost text and loses binders and
\* parameters.
SettleShown ==
  /\ phase[at] = "sending"
  /\ \E p \in {"confirmed", "failed", "closed"} :
       /\ phase' = [phase EXCEPT ![at] = p]
       /\ draft' = IF p = "failed" THEN draft ELSE [draft EXCEPT ![at] = "none"]
  /\ UNCHANGED <<at, online>>
SettleOther ==
  /\ phase[Other] = "sending"
  /\ \E p \in {"confirmed", "failed", "closed"} :
       /\ phase' = [phase EXCEPT ![Other] = p]
       /\ draft' = IF p = "failed" THEN draft ELSE [draft EXCEPT ![Other] = "none"]
  /\ UNCHANGED <<at, online>>

\* The World closes an ask the person has not answered: another device
\* answers it, the agent dismisses it, or it expires.
LapseShown ==
  /\ phase[at] \in {"open", "failed"}
  /\ \E p \in {"closed", "expired"} : phase' = [phase EXCEPT ![at] = p]
  /\ draft' = [draft EXCEPT ![at] = "none"]
  /\ UNCHANGED <<at, online>>
LapseOther ==
  /\ phase[Other] \in {"open", "failed"}
  /\ \E p \in {"closed", "expired"} : phase' = [phase EXCEPT ![Other] = p]
  /\ draft' = [draft EXCEPT ![Other] = "none"]
  /\ UNCHANGED <<at, online>>

Link == online' = ~online /\ UNCHANGED <<phase, draft, at>>

Next ==
  \/ Pick \/ Type \/ Send \/ Retry \/ Prev \/ Next_
  \/ SettleShown \/ SettleOther \/ LapseShown \/ LapseOther \/ Link

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

TypeOK ==
  /\ phase \in [Asks -> Phases] /\ draft \in [Asks -> {"none", "some"}]
  /\ at \in Asks /\ online \in BOOLEAN

\* Nothing answers an ask that is sending, answered or closed.
AnswerOnlyWhileOpen ==
  Shown("person") \cap {"pick", "type", "send", "retry"} # {}
    => phase[at] \in {"open", "failed"}
\* A refused answer always offers to send again while online.
FailureOffersRetry ==
  phase[at] = "failed" /\ online => "retry" \in Shown("person")
\* With asks on either side, the counter always moves.
CounterMoves == Shown("person") \cap {"prev", "next"} # {}
\* An ask that takes no answer always says why.
EveryLapseSaid ==
  phase[at] \in {"sending", "confirmed", "closed", "expired"} => Hint("person") # ""
====

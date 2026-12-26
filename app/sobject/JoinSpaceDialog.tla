---- MODULE JoinSpaceDialog ----
EXTENDS Naturals
\* The dialog that joins a Space with an invite. One submit looks the invite up
\* and hands it to the owner, who can be away, can decide later, or can refuse.
\* Every ending keeps a way on besides closing the dialog.

\* One person joins; the owner acts elsewhere.
People == {"joiner"}

Buttons == {"join", "checkAgain", "useAnother", "openSpace", "close"}

VARIABLES
  phase, \* form, sending, failed, waiting, offline, refused, or joined
  code,  \* the invite field holds text
  dialog \* open, closed, or the Space it opened
vars == <<phase, code, dialog>>

TypeOK ==
  /\ phase \in
       {"form", "sending", "failed", "waiting", "offline", "refused", "joined"}
  /\ code \in BOOLEAN
  /\ dialog \in {"open", "closed", "space"}

\* Join is disabled, so not offered, until the field holds text.
Shown(p) ==
  IF dialog # "open" THEN {}
  ELSE {"close"}
    \cup (IF phase \in {"form", "failed"} /\ code THEN {"join"} ELSE {})
    \cup (IF phase \in {"waiting", "offline"} THEN {"checkAgain"} ELSE {})
    \cup (IF phase = "refused" THEN {"useAnother"} ELSE {})
    \cup (IF phase = "joined" THEN {"openSpace"} ELSE {})

\* A submit needs an invite and no other submit running. Only a joined Space
\* opens.
Allowed(p, b) ==
  CASE b \in {"join", "checkAgain"} -> code /\ phase # "sending"
    [] b = "openSpace" -> phase = "joined"
    [] OTHER -> dialog = "open"

Hint(p) ==
  CASE dialog # "open" -> "the page under the dialog"
    [] phase = "sending" -> "wait, or close the dialog"
    [] phase = "form" /\ ~code -> "paste an invite"
    [] OTHER -> "press the button"

Init == phase = "form" /\ code \in BOOLEAN /\ dialog = "open"

\* Editing the invite clears the last failure.
Edit ==
  /\ dialog = "open" /\ phase \in {"form", "failed"}
  /\ phase' = "form" /\ code' \in BOOLEAN
  /\ UNCHANGED dialog

Submit ==
  /\ Shown("joiner") \cap {"join", "checkAgain"} # {}
  /\ phase' = "sending"
  /\ UNCHANGED <<code, dialog>>

Answer ==
  /\ dialog = "open" /\ phase = "sending"
  /\ phase' \in {"failed", "waiting", "offline", "refused", "joined"}
  /\ UNCHANGED <<code, dialog>>

UseAnother ==
  /\ "useAnother" \in Shown("joiner")
  /\ phase' = "form" /\ code' = FALSE
  /\ UNCHANGED dialog

OpenSpace ==
  /\ "openSpace" \in Shown("joiner")
  /\ dialog' = "space"
  /\ UNCHANGED <<phase, code>>

\* Closing drops an answer still on its way.
Close ==
  /\ "close" \in Shown("joiner")
  /\ dialog' = "closed"
  /\ UNCHANGED <<phase, code>>

\* Once the dialog is gone it stays gone.
Rest == dialog # "open" /\ UNCHANGED vars

Next ==
  Edit \/ Submit \/ Answer \/ UseAnother \/ OpenSpace \/ Close \/ Rest

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* Only an accepted invite opens a Space.
OnlyAJoinOpensASpace == dialog = "space" => phase = "joined"

\* An ending that is not final offers another try with the invite still there.
EveryRetryHasAnInvite == phase \in {"waiting", "offline"} => code
====

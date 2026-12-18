---- MODULE CredentialSetup ----
\* The credential card: one field per key and Connect. The owner holds the
\* values and the phase and checks the keys with the service; the card
\* checks each value's form before handing the keys on, and moves a key
\* pasted into the other field to its own. Connected, the form folds away
\* to the masked keys and Replace keys reopens it. CredentialSetup.mutants
\* .json lists the refuted designs and the rule each breaks.

People == {"person"}
Buttons == {"edit", "paste", "connect", "cancel", "replace"}

\* Two keys, so a key pasted into the wrong field has somewhere to go.
Fields == {"id", "secret"}
Other(f) == IF f = "id" THEN "secret" ELSE "id"

\* phase: as the owner reports it. val: each field empty, well formed or
\* not. err: the fields the card found wrong at Connect. refused: the field
\* the service refused, if any. moved: the field a misplaced key went to.
\* stored: whether keys were connected before, so Cancel keeps them.
VARIABLES phase, val, err, refused, moved, stored
vars == <<phase, val, err, refused, moved, stored>>

Values == {"empty", "good", "bad"}
Editing == phase = "editing"

Shown(p) ==
  (IF Editing THEN {"edit", "paste", "connect"} ELSE {})
  \cup (IF Editing /\ stored THEN {"cancel"} ELSE {})
  \cup (IF phase = "connected" THEN {"replace"} ELSE {})

\* The fields are read only while checking, and Connect ignores a press.
Allowed(p, b) ==
  CASE b \in {"edit", "paste", "connect"} -> Editing
    [] b = "cancel" -> Editing /\ stored
    [] b = "replace" -> phase = "connected"
    [] OTHER -> FALSE

\* What the card says while it offers nothing to press.
Hint(p) == IF phase = "checking" THEN "Checking the keys" ELSE ""

Press(b) == b \in Shown("person")

Init ==
  /\ phase = "editing" /\ val = [f \in Fields |-> "empty"]
  /\ err = {} /\ refused = "none" /\ moved = "none" /\ stored = FALSE

\* Typing in a field clears what the card said about it and the note of
\* a move; the owner drops the service's refusal with the old value.
Edit ==
  /\ Press("edit")
  /\ \E f \in Fields, v \in Values :
       /\ val' = [val EXCEPT ![f] = v]
       /\ err' = err \ {f}
  /\ refused' = "none" /\ moved' = "none"
  /\ UNCHANGED <<phase, stored>>

\* A key in the shape of the other field's key, pasted into this one,
\* goes to its own field, which notes the move.
Paste ==
  /\ Press("paste")
  /\ \E f \in Fields :
       /\ val' = [val EXCEPT ![Other(f)] = "good"]
       /\ err' = err \ {Other(f)}
       /\ moved' = Other(f)
  /\ refused' = "none"
  /\ UNCHANGED <<phase, stored>>

\* Connect checks every value's form. A wrong one stays with its field;
\* otherwise the owner takes the keys to the service and drops its last
\* refusal, which spoke of the keys it checked before.
Bad == {f \in Fields : val[f] # "good"}
Connect ==
  /\ Press("connect")
  /\ IF Bad # {}
       THEN err' = Bad /\ UNCHANGED <<phase, refused>>
       ELSE err' = {} /\ phase' = "checking" /\ refused' = "none"
  /\ moved' = "none"
  /\ UNCHANGED <<val, stored>>

\* The service accepts the keys, or refuses them and names a field.
Accept ==
  /\ phase = "checking"
  /\ phase' = "connected" /\ stored' = TRUE
  /\ UNCHANGED <<val, err, refused, moved>>
Refuse ==
  /\ phase = "checking"
  /\ phase' = "editing" /\ refused' \in Fields
  /\ UNCHANGED <<val, err, moved, stored>>

\* Replace keys opens the form over the stored keys; Cancel keeps them.
Replace ==
  /\ Press("replace")
  /\ phase' = "editing"
  /\ UNCHANGED <<val, err, refused, moved, stored>>
Cancel ==
  /\ Press("cancel")
  /\ phase' = "connected" /\ err' = {} /\ refused' = "none" /\ moved' = "none"
  /\ UNCHANGED <<val, stored>>

Next == Edit \/ Paste \/ Connect \/ Accept \/ Refuse \/ Replace \/ Cancel

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

TypeOK ==
  /\ phase \in {"editing", "checking", "connected"}
  /\ val \in [Fields -> Values] /\ err \subseteq Fields
  /\ refused \in Fields \cup {"none"} /\ moved \in Fields \cup {"none"}
  /\ stored \in BOOLEAN

\* Only well formed keys reach the service.
OnlyWellFormedChecked == phase = "checking" => Bad = {}
\* The card's error on a field always names a value that is still wrong.
ErrorsAreCurrent == err \subseteq Bad
\* A moved key landed whole in its own field.
MovedIsWhole == moved # "none" => val[moved] = "good"
\* A refusal speaks only of the keys on the form, so it shows only there.
RefusalOnTheForm == refused # "none" => Editing
\* Connected keys can always be replaced.
ConnectedReplaces == phase = "connected" => "replace" \in Shown("person")
====

-------------------------- MODULE RecoveryShares --------------------------
EXTENDS Naturals

\* CreateSORecoveryShares builds an envelope and shows its codes, storing
\* nothing. ConfirmSORecoveryShares takes codes typed back from the owner's
\* copy, then signs one record holding the envelope and shares_handed_out.
\* Two owners may do so on concurrent branches, which one MERGE record joins.
\* Envelope 0 is none, 3 is one an older build made at genesis and showed to
\* nobody. Owner o creates envelope o. Shamir sharing, signatures and group
\* control are outside this model.

VARIABLES base, dialog, saved, held, merged
vars == <<base, dialog, saved, held, merged>>
Owners == {1, 2}
None == [env |-> 0, handed |-> FALSE]
Legacy == [env |-> 3, handed |-> FALSE]

Init == /\ base \in {None, Legacy}
        /\ dialog = [o \in Owners |-> "idle"]
        /\ saved = {}
        /\ held = [o \in Owners |-> base]
        /\ merged = FALSE

Create(o) == /\ ~merged /\ dialog[o] = "idle"
             /\ dialog' = [dialog EXCEPT ![o] = "shown"]
             /\ UNCHANGED <<base, saved, held, merged>>

Save(o) == /\ dialog[o] = "shown"
           /\ saved' = saved \cup {o}
           /\ UNCHANGED <<base, dialog, held, merged>>

\* The owner closes the dialog, or the app stops.
Close(o) == /\ dialog[o] = "shown"
            /\ dialog' = [dialog EXCEPT ![o] = "closed"]
            /\ UNCHANGED <<base, saved, held, merged>>

Confirm(o) == /\ ~merged /\ dialog[o] = "shown"
              /\ o \in saved
              /\ held' = [held EXCEPT ![o] = [env |-> o, handed |-> TRUE]]
              /\ dialog' = [dialog EXCEPT ![o] = "confirmed"]
              /\ UNCHANGED <<base, saved, merged>>

\* applyConfigDelta takes the whole envelope when the absorbed branch changed it.
Delta(target, next) == IF next # base THEN next ELSE target

Merge(w, l) == /\ ~merged /\ w # l
               /\ merged' = TRUE
               /\ held' = [o \in Owners |-> Delta(held[w], held[l])]
               /\ UNCHANGED <<base, dialog, saved>>

Next == \/ \E o \in Owners: Create(o) \/ Save(o) \/ Close(o) \/ Confirm(o)
        \/ \E w, l \in Owners: Merge(w, l)
Spec == Init /\ [][Next]_vars

\* A Space that says its shares were handed out has shares an owner saved.
HandedOutIsSaved == \A o \in Owners: held[o].handed => held[o].env \in saved

\* A merge keeps a confirmed replacement, so its codes still work.
Confirmed == {o \in Owners: dialog[o] = "confirmed"}
MergeKeepsShares == merged /\ Confirmed # {} =>
    \A o \in Owners: held[o].env \in Confirmed /\ held[o].handed

\* Creating shares changes no Space until its owner confirms them.
UnconfirmedChangesNothing == \A o \in Owners:
    ~merged /\ dialog[o] # "confirmed" => held[o] = base
=============================================================================

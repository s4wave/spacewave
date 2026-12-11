---- MODULE SpaceMembersPanel ----
\* The members list of a Space, as one person sees it, and the removal of
\* one other member from it. The viewer is always listed, first, and never
\* offered their own removal (leaving the Space is a separate action).
\*
\* A manager is an owner, or a voter when the Space is under group control;
\* a viewer is any other member, who sees the list and its roles and can
\* press nothing in it. The Invite action sits above the panel.
\*
\* Removing asks first: Remove opens a confirm line in the member's row,
\* and Confirm sends the write. The write removes the member, asks the
\* group (the member stays until enough members agree), or fails with an
\* error under the list; Remove is offered again after each.
\*
\* A disputed row is an account that more than one storage peer claims and
\* no provider proves, so the account names no single member: its removal
\* names the peers the row shows, never the account, which would resolve to
\* the peers of whoever owns that account.
\*
\* Another writer can add or remove the member while the panel is open; the
\* row comes and goes with the sharing state, and a confirm opened on it
\* shows again only if the same member returns. Reopening the panel drops a
\* confirm; a write in flight is decided by the Space either way.

People == {"manager", "viewer"}

Buttons == {"Remove", "Confirm", "Cancel"}

Removals == {"idle", "confirming", "pending", "asked", "failed"}

Targets == {"none", "shownPeers", "account"}

VARIABLES
  loaded, \* whether the sharing state has arrived
  present, \* whether the other member's row is listed
  disputed, \* whether that row's account is disputed
  removal, \* where the manager's removal of that member stands
  target \* what the last removal write named
vars == <<loaded, present, disputed, removal, target>>

Shown(p) ==
  IF loaded /\ present /\ p = "manager"
    THEN CASE removal = "confirming" -> {"Confirm", "Cancel"}
           [] removal = "pending" -> {}
           [] OTHER -> {"Remove"}
    ELSE {}

\* The Space accepts a removal from a manager for a member it lists; Cancel
\* is local.
Allowed(p, b) == p = "manager" /\ (b = "Cancel" \/ present)

\* What the panel tells the person.
Hint(p) ==
  CASE ~loaded -> "Says the members are loading"
    [] p = "viewer" -> "Lists each member with their role and devices"
    [] ~present -> "Lists you as the only member"
    [] removal = "pending" -> "Shows a spinner in the member's row"
    [] removal = "asked" -> "Says the member leaves once enough members agree"
    [] removal = "failed" -> "Says why the removal failed under the list"
    [] OTHER -> ""

Init ==
  /\ loaded = FALSE
  /\ present \in BOOLEAN
  /\ disputed \in BOOLEAN
  /\ removal = "idle"
  /\ target = "none"

Load ==
  /\ ~loaded
  /\ loaded' = TRUE
  /\ UNCHANGED <<present, disputed, removal, target>>

PressRemove ==
  /\ "Remove" \in Shown("manager")
  /\ removal' = "confirming"
  /\ UNCHANGED <<loaded, present, disputed, target>>

Cancel ==
  /\ "Cancel" \in Shown("manager")
  /\ removal' = "idle"
  /\ UNCHANGED <<loaded, present, disputed, target>>

Confirm ==
  /\ "Confirm" \in Shown("manager")
  /\ removal' = "pending"
  /\ target' = IF disputed THEN "shownPeers" ELSE "account"
  /\ UNCHANGED <<loaded, present, disputed>>

\* The Space removes the member; the row leaves with the next sharing state.
Removed ==
  /\ removal = "pending"
  /\ removal' = "idle"
  /\ present' = FALSE
  /\ UNCHANGED <<loaded, disputed, target>>

AskedGroup ==
  /\ removal = "pending"
  /\ removal' = "asked"
  /\ UNCHANGED <<loaded, present, disputed, target>>

Fail ==
  /\ removal = "pending"
  /\ removal' = "failed"
  /\ UNCHANGED <<loaded, present, disputed, target>>

\* Another writer removes the member, or the member leaves.
Leaves ==
  /\ present
  /\ removal # "pending"
  /\ present' = FALSE
  /\ UNCHANGED <<loaded, disputed, removal, target>>

\* Another writer adds a member, whose account may be disputed.
Joins ==
  /\ ~present
  /\ present' = TRUE
  /\ disputed' \in BOOLEAN
  /\ UNCHANGED <<loaded, removal, target>>

\* The person closes and reopens the panel.
Reopen ==
  /\ loaded
  /\ removal # "pending"
  /\ loaded' = FALSE
  /\ removal' = "idle"
  /\ UNCHANGED <<present, disputed, target>>

Next ==
  \/ Load
  \/ PressRemove
  \/ Cancel
  \/ Confirm
  \/ Removed
  \/ AskedGroup
  \/ Fail
  \/ Leaves
  \/ Joins
  \/ Reopen

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* A disputed row is removed by the peers it shows, never by its account.
DisputedRemovedByPeers ==
  (removal = "pending" /\ disputed) => target = "shownPeers"

TypeOK ==
  /\ loaded \in BOOLEAN
  /\ present \in BOOLEAN
  /\ disputed \in BOOLEAN
  /\ removal \in Removals
  /\ target \in Targets
====

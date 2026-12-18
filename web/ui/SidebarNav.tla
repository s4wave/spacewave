---- MODULE SidebarNav ----
EXTENDS Naturals
\* The sidebar: a rail of rows with icons, a group of rows without, and a
\* search in that group's heading. The owner holds the active row and
\* whether the sidebar is collapsed; the sidebar holds the open search,
\* which collapsing closes. SidebarNav.mutants.json lists the refuted
\* designs and the rule each breaks.

People == {"person"}
Buttons == {"collapse", "expand", "search", "type", "close", "pick"}

\* collapsed: the owner's choice. search: the group's field, closed, open
\* and empty, or open on a query that found some rows or none.
VARIABLES collapsed, search
vars == <<collapsed, search>>

Searches == {"closed", "empty", "found", "none"}

Open == search # "closed"

Shown(p) ==
  (IF collapsed THEN {"expand"} ELSE {"collapse"})
  \cup (IF ~collapsed /\ ~Open THEN {"search"} ELSE {})
  \cup (IF Open THEN {"type", "close"} ELSE {})
  \* The rail keeps its rows collapsed, so a row can always be picked.
  \cup {"pick"}

Allowed(p, b) ==
  CASE b = "collapse" -> ~collapsed
    [] b = "expand" -> collapsed
    [] b = "search" -> ~collapsed /\ ~Open
    [] b \in {"type", "close"} -> Open
    [] OTHER -> TRUE

\* What the group says while its search finds nothing.
Hint(p) == IF search = "none" THEN "Nothing found" ELSE ""

Press(b) == b \in Shown("person")

Init == collapsed \in BOOLEAN /\ search = "closed"

\* Collapsing folds the group with its field away, so the search closes.
Collapse == Press("collapse") /\ collapsed' = TRUE /\ search' = "closed"

Expand == Press("expand") /\ collapsed' = FALSE /\ UNCHANGED search

\* The search control grows into an empty field that takes the cursor.
Search == Press("search") /\ search' = "empty" /\ UNCHANGED collapsed

\* Typing filters the group's rows by label.
Type ==
  /\ Press("type")
  /\ search' \in {"empty", "found", "none"}
  /\ UNCHANGED collapsed

\* Escape or the close button clears the field and closes it.
Close == Press("close") /\ search' = "closed" /\ UNCHANGED collapsed

\* A pick tells the owner, which marks the row active; the sidebar stays.
Pick == Press("pick") /\ UNCHANGED vars

Next == Collapse \/ Expand \/ Search \/ Type \/ Close \/ Pick

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

TypeOK == collapsed \in BOOLEAN /\ search \in Searches

\* A collapsed sidebar has no field open behind its folded labels.
SearchOnlyExpanded == collapsed => search = "closed"
\* A query that finds nothing says so, rather than showing a blank group.
NoneSaid == search = "none" => Hint("person") # ""
\* A collapsed sidebar can always be expanded again.
ExpandReachable == collapsed => "expand" \in Shown("person")
====

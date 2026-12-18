---- MODULE TableFilters ----
EXTENDS Naturals
\* Filter chips over a table: All and one chip per status, exactly one on.
\* The owner holds the records and passes the table the rows the chip on
\* keeps; each chip counts the rows it would keep. Another writer adds or
\* removes records while the chips show, so the counts and rows follow.
\* An empty table says whether there are no records or the filter hid them,
\* and All stays a press away. The model holds two statuses, open and done,
\* with at most one record of each.

People == {"person"}
Statuses == {"open", "done"}
Chips == {"all"} \cup Statuses
Buttons == Chips

VARIABLES
  on,     \* the chip that is on
  recs,   \* how many records of each status the owner holds
  rows    \* how many rows the owner passes the table
vars == <<on, recs, rows>>

\* Count is how many rows a chip keeps.
Count(c) == IF c = "all" THEN recs["open"] + recs["done"] ELSE recs[c]

\* Every chip shows, with its count; pressing the chip on does nothing.
Shown(p) == Chips

Allowed(p, b) == b \in Chips

\* The placeholder says why the table is empty.
Hint(p) ==
  IF rows # 0 THEN ""
  ELSE IF on = "all" THEN "No rows" ELSE "No rows match the filter"

Init ==
  /\ on = "all"
  /\ recs \in [Statuses -> 0..1]
  /\ rows = Count("all")

\* The person presses a chip.
Press(p) ==
  /\ \E c \in Shown(p) : c # on /\ on' = c /\ rows' = Count(c)
  /\ UNCHANGED recs

\* Another writer adds or removes a record.
Changed ==
  /\ \E r \in [Statuses -> 0..1] :
       /\ r # recs /\ recs' = r
       /\ rows' = IF on = "all" THEN r["open"] + r["done"] ELSE r[on]
  /\ UNCHANGED on

Next == Changed \/ \E p \in People : Press(p)

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* The table shows exactly the rows the chip on counts.
RowsMatchCount == rows = Count(on)
\* An empty filtered table says the filter hid the rows and offers All.
FilteredEmptySaysWhy ==
  rows = 0 /\ on # "all" =>
    Hint("person") = "No rows match the filter" /\ "all" \in Shown("person")
====

---- MODULE SearchList ----
EXTENDS Naturals
\* The search list: a field over its results. The owner holds the query
\* and the results for it; the list holds only the result the arrow keys
\* point at, which a new query resets to the first. Enter picks the pointed
\* result and Escape clears the query. SearchList.mutants.json lists the
\* refuted designs and the rule each breaks.

People == {"person"}
Buttons == {"type", "point", "pick", "clear"}

\* query: the field, empty or typed. found: how many results the owner
\* passes for it, none, one or several. at: the result pointed at.
VARIABLES query, found, at
vars == <<query, found, at>>

Counts == {0, 1, 2}

\* None is a typed query that found nothing, which the list says.
None == query = "typed" /\ found = 0

Shown(p) ==
  {"type"}
  \cup (IF found > 1 THEN {"point"} ELSE {})
  \cup (IF found > 0 THEN {"pick"} ELSE {})
  \cup (IF query = "typed" THEN {"clear"} ELSE {})

Allowed(p, b) ==
  CASE b = "point" -> found > 1
    [] b = "pick" -> at < found
    [] b = "clear" -> query = "typed"
    [] OTHER -> TRUE

\* What the list says while it offers no result.
Hint(p) == IF None THEN "No results found" ELSE ""

Press(b) == b \in Shown("person")

\* The suggestions an empty query shows may be none or some.
Init == query = "empty" /\ found \in Counts /\ at = 0

\* Typing sets a new query; the owner answers it with its results, and the
\* pointer goes back to the first.
Type ==
  /\ Press("type")
  /\ query' \in {"empty", "typed"} /\ found' \in Counts /\ at' = 0

\* The arrow keys move the pointer among the results, wrapping at the ends.
Point == Press("point") /\ at' = (at + 1) % found /\ UNCHANGED <<query, found>>

\* A pick hands the pointed result to the owner, which may navigate away or
\* keep the list as it is.
Pick == Press("pick") /\ UNCHANGED vars

\* Escape or the clear button empties the query; the owner answers with
\* its suggestions.
Clear ==
  /\ Press("clear")
  /\ query' = "empty" /\ found' \in Counts /\ at' = 0

Next == Type \/ Point \/ Pick \/ Clear

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

TypeOK == query \in {"empty", "typed"} /\ found \in Counts /\ at \in 0..1

\* The pointer always rests on a result while there are any.
PointerOnAResult == found > 0 => at < found
\* A typed query that finds nothing says so, rather than showing a blank.
EmptySaid == None => Hint("person") # ""
\* A typed query can always be cleared.
TypedClears == query = "typed" => "clear" \in Shown("person")
====

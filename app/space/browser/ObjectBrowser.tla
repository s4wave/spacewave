---- MODULE ObjectBrowser ----
EXTENDS Naturals
\* The Space object browser. A person opens on a tree of the Space's objects,
\* grouped by type or by key: a type opens in place to its objects, a key
\* group to the keys below it. Opening an object, by a double click or Enter
\* on its row in the tree or the search results, opens it in its own viewer
\* and leaves the browser as it was: the browser is a launcher, and an
\* object's relations live in the viewer's object details. Search runs next to
\* the data, and its field never locks while results load, so typing is never
\* cut off. Add opens the Space's object wizard, which writes elsewhere. An
\* object row's actions, in the tree or the search results, open the object's
\* viewer, copy its key, rename it, make it the Space's index or delete it.
\* Setting the index and deleting ask first in a dialog; each write reports
\* its own failure and changes only the World, which the screen then follows. Another writer can
\* add or delete objects while the screen is open, and the connection to the
\* Space can drop.
\*
\* Each open level of the tree carries its own read as a row: Loading, Retry
\* after a failure, Show more after a page. Those rows are the levels primitive
\* in web/space/tree-levels.tsx; this spec charts the read behind the whole
\* view. Switching between type and key grouping starts the other tree's read,
\* so it is one more read, and the grouping itself changes no press.
\*
\* People has one member: the Space's delete permission removes Delete from
\* the row actions, which the menu derives from that permission alone. A person
\* without access to the Space never reaches this screen.

People == {"member"}
Buttons == {"openObject", "back", "search", "group", "add", "retry",
            "rowActions"}

\* view: the tree or the search results. load: the read behind it. conn: the
\* connection to the Space. count: typed objects in the World: none, one or
\* many.
VARIABLES view, load, conn, count
vars == <<view, load, conn, count>>

Views == {"tree", "search"}
Reads == {"search", "group", "retry"}

\* The World resource serves a read only over a live connection, and a list
\* offers an object to open only when it holds one.
Allowed(p, a) ==
  CASE a = "back" -> view # "tree"
    [] a = "retry" -> conn = "up" /\ load = "failed"
    [] a = "openObject" -> conn = "up" /\ count > 0
    [] a = "rowActions" -> conn = "up" /\ count > 0
    [] OTHER -> conn = "up"

\* The actions on screen, derived from the state alone. The bar's search,
\* grouping and Add need only the connection, so they stay while a read loads
\* or fails.
Shown(p) ==
  LET nav == IF view = "tree" THEN {} ELSE {"back"}
      online == conn = "up"
      bar == CASE ~online -> {}
               [] view = "tree" -> {"search", "group", "add"}
               [] OTHER -> {"search"}
      body == CASE load = "loading" -> {}
                [] load = "failed" -> IF online THEN {"retry"} ELSE {}
                [] ~online -> {}
                [] count > 0 -> {"openObject", "rowActions"}
                [] OTHER -> {}
  IN nav \cup bar \cup body

\* What the screen says when a person has nothing to press, or why an
\* action is missing.
Hint(p) ==
  CASE load = "loading" -> "Loading"
    [] conn = "down" -> "Offline: reconnecting"
    [] load = "failed" -> "Could not load"
    [] count = 0 -> "This Space has no objects yet"
    [] OTHER -> ""

Init == view = "tree" /\ load = "loading" /\ conn = "up" /\ count \in {0, 1, 2}

Go(v) == view' = v /\ load' = "loading" /\ UNCHANGED <<conn, count>>

\* Opening an object hands it to the Space's viewer, and a row's actions write
\* only the World, so neither moves the browser.
Press(p, a) ==
  /\ a \in Shown(p)
  /\ CASE a = "search" -> Go("search")
       [] a = "group" -> Go("tree")
       [] a = "back" -> Go("tree")
       [] a = "retry" -> load' = "loading" /\ UNCHANGED <<view, conn, count>>
       [] a \in {"openObject", "add", "rowActions"} -> UNCHANGED vars

Loaded == load = "loading" /\ conn = "up" /\ load' = "ready" /\ UNCHANGED <<view, conn, count>>
LoadFails == load = "loading" /\ load' = "failed" /\ UNCHANGED <<view, conn, count>>
Disconnect == conn = "up" /\ conn' = "down" /\ UNCHANGED <<view, load, count>>
\* A reconnect reruns a read that failed while offline.
Reconnect == conn = "down" /\ conn' = "up" /\ load' = (IF load = "failed" THEN "loading" ELSE load)
             /\ UNCHANGED <<view, count>>
OtherAdds == count < 2 /\ count' = count + 1 /\ UNCHANGED <<view, load, conn>>
\* Another writer, or the person through a row's Delete, removes an object.
OtherDeletes == count > 0 /\ count' = count - 1 /\ UNCHANGED <<view, load, conn>>

Next ==
  \/ \E p \in People, a \in Buttons : Press(p, a)
  \/ Loaded \/ LoadFails \/ Disconnect \/ Reconnect \/ OtherAdds \/ OtherDeletes

TypeOK == view \in Views /\ load \in {"loading", "ready", "failed"} /\ conn \in {"up", "down"}
          /\ count \in {0, 1, 2}

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* Offline, the screen starts no read, opens no object and offers no write.
NoReadOffline == conn = "down" => Shown("member") \cap (Reads \cup {"openObject", "rowActions"}) = {}
\* Online, the search field stays usable on the tree and while results load.
SearchNeverLocks == conn = "up" => "search" \in Shown("member")
\* A person can always get back to the tree.
CanGoHome == view # "tree" => "back" \in Shown("member")
====

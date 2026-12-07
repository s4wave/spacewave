---- MODULE ObjectBrowser ----
EXTENDS Naturals
\* The Space object browser. A person opens on a tree of the Space's objects,
\* grouped by type or by key: a type opens in place to its objects, a key
\* group to the keys below it. Opening an object shows its relations, and a
\* person follows a relation to the next object. Relations show as a graph or
\* as a list, both drawn from one relation read, so switching between them
\* reads nothing. Search runs next to the data, and its field never locks while
\* results load, so typing is never cut off. Add opens the Space's object
\* wizard, which writes elsewhere. A tree row's actions open the object's
\* viewer, copy its key, rename it, make it the Space's index or delete it;
\* each write reports its own failure and changes only the World, which the
\* screen then follows. Another writer can add or delete objects while the
\* screen is open, and the connection to the Space can drop.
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
Buttons == {"openObject", "follow", "back", "search", "group", "add", "retry",
            "copyKey", "open", "toggleRelations", "rowActions"}

\* view: the tree, the search results or the open object. load: the read
\* behind it. conn: the connection to the Space. target: the open object,
\* which another writer may delete. count: typed objects in the World: none,
\* one or many. rel: how an object's relations show, which a person keeps
\* across objects.
VARIABLES view, load, conn, target, count, rel
vars == <<view, load, conn, target, count, rel>>

Views == {"tree", "object", "search"}
\* Back from an object returns to the list it came from. The tree and search
\* results offer the same presses on their rows, so the spec returns to the
\* tree.
Parent(v) == "tree"
Reads == {"openObject", "follow", "search", "group", "retry"}

\* The World resource serves a read only over a live connection; a list
\* offers an object only when it holds one, and only a present object has
\* relations to follow, a key to copy and a viewer to open. The relations
\* switch between graph and list once read.
Allowed(p, a) ==
  CASE a = "back" -> view # "tree"
    [] a \in {"copyKey", "open"} -> view = "object" /\ target = "present"
    [] a = "toggleRelations" -> view = "object" /\ target = "present" /\ load = "ready"
    [] a = "retry" -> conn = "up" /\ load = "failed"
    [] a = "follow" -> conn = "up" /\ view = "object" /\ target = "present" /\ load = "ready"
    [] a = "openObject" -> conn = "up" /\ count > 0
    [] a = "rowActions" -> conn = "up" /\ view = "tree" /\ count > 0
    [] OTHER -> conn = "up"

\* The actions on screen, derived from the state alone. The bar's search,
\* grouping and Add need only the connection, so they stay while a read loads
\* or fails.
Shown(p) ==
  LET nav == IF view = "tree" THEN {} ELSE {"back"}
      online == conn = "up"
      bar == CASE ~online -> {}
               [] view = "tree" -> {"search", "group", "add"}
               [] view = "search" -> {"search"}
               [] OTHER -> {}
      body == CASE load = "loading" -> {}
                [] load = "failed" -> IF online THEN {"retry"} ELSE {}
                [] ~online -> IF view = "object" /\ target = "present"
                              THEN {"copyKey", "open", "toggleRelations"} ELSE {}
                [] view = "tree" -> IF count > 0 THEN {"openObject", "rowActions"} ELSE {}
                [] view = "search" -> IF count > 0 THEN {"openObject"} ELSE {}
                [] target = "deleted" -> {}
                [] OTHER -> {"follow", "copyKey", "open", "toggleRelations"}
  IN nav \cup bar \cup body

\* What the screen says when a person has nothing to press, or why an
\* action is missing.
Hint(p) ==
  CASE load = "loading" -> "Loading"
    [] conn = "down" -> "Offline: reconnecting"
    [] load = "failed" -> "Could not load"
    [] view = "object" /\ target = "deleted" -> "Deleted by another writer"
    [] count = 0 -> "This Space has no objects yet"
    [] OTHER -> ""

Init == view = "tree" /\ load = "loading" /\ conn = "up" /\ target = "present" /\ count \in {0, 1, 2}
        /\ rel = "graph"

Next0 == UNCHANGED <<conn, count, rel>>
Go(v) == view' = v /\ load' = "loading" /\ target' = "present" /\ Next0

Press(p, a) ==
  /\ a \in Shown(p)
  /\ CASE a = "openObject" -> Go("object")
       [] a = "follow" -> Go("object")
       [] a = "search" -> Go("search")
       [] a = "group" -> Go("tree")
       [] a = "retry" -> load' = "loading" /\ UNCHANGED <<view, target, conn, count, rel>>
       [] a = "toggleRelations" -> rel' = (IF rel = "graph" THEN "list" ELSE "graph")
                                   /\ UNCHANGED <<view, load, target, conn, count>>
       [] a = "back" -> Go(Parent(view))
       [] a \in {"copyKey", "open", "add", "rowActions"} -> UNCHANGED vars

Loaded == load = "loading" /\ conn = "up" /\ load' = "ready" /\ UNCHANGED <<view, target, conn, count, rel>>
LoadFails == load = "loading" /\ load' = "failed" /\ UNCHANGED <<view, target, conn, count, rel>>
Disconnect == conn = "up" /\ conn' = "down" /\ UNCHANGED <<view, load, target, count, rel>>
\* A reconnect reruns a read that failed while offline.
Reconnect == conn = "down" /\ conn' = "up" /\ load' = (IF load = "failed" THEN "loading" ELSE load)
             /\ UNCHANGED <<view, target, count, rel>>
OtherAdds == count < 2 /\ count' = count + 1 /\ UNCHANGED <<view, load, conn, target, rel>>
\* Another writer, or the person through a row's Delete, removes an object.
OtherDeletes ==
  /\ count > 0 /\ count' = count - 1
  /\ target' = IF view = "object" THEN "deleted" ELSE target
  /\ UNCHANGED <<view, load, conn, rel>>

Next ==
  \/ \E p \in People, a \in Buttons : Press(p, a)
  \/ Loaded \/ LoadFails \/ Disconnect \/ Reconnect \/ OtherAdds \/ OtherDeletes

TypeOK == view \in Views /\ load \in {"loading", "ready", "failed"} /\ conn \in {"up", "down"}
          /\ target \in {"present", "deleted"} /\ count \in {0, 1, 2} /\ rel \in {"graph", "list"}

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* A deleted object offers no relation to follow, no key to copy, no viewer to
\* open and no relations to switch.
NothingOnDeleted == view = "object" /\ target = "deleted" =>
  Shown("member") \cap {"follow", "copyKey", "open", "toggleRelations"} = {}
\* Offline, the screen starts no read and offers no write.
NoReadOffline == conn = "down" => Shown("member") \cap (Reads \cup {"rowActions"}) = {}
\* Online, the search field stays usable on the tree and while results load.
SearchNeverLocks == conn = "up" /\ view \in {"tree", "search"} => "search" \in Shown("member")
\* A person can always get back to the tree.
CanGoHome == view # "tree" => "back" \in Shown("member")
====

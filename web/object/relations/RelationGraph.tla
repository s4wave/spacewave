---- MODULE RelationGraph ----
EXTENDS Naturals
\* The Relations lens of the Object Inspector draws the object's neighbors as
\* a graph or a list. Expand on a neighbor reads that object's own relations
\* and draws them one hop further out, up to a cap on drawn nodes; at the cap
\* Expand hides until the person collapses a node, and Collapse drops the
\* node and every node drawn beyond it. A failed expansion read offers Retry
\* and keeps the graph drawn. Predicate chips hide relations by predicate,
\* and Show all brings them back.
\*
\* A person with write permission can add a link from a form and remove a
\* link from a list row after confirming. A write runs, then lands, and the
\* World's next revision draws the change; or it fails and says why inline,
\* keeping the form or the row so the person can try again. The form and a
\* row write independently.
\*
\* Offline the drawn relations come from the last read and no World handle
\* can read or write further, so Expand, Collapse, Add link and Remove link
\* hide; so do they without write permission, for the editing presses.
\*
\* The connection and the person's permission are fixed for one model:
\* offline with write permission, online read-only, or online with write
\* permission. Each expansion adds one abstract node to the graph; Cap bounds
\* them as the component caps the drawn graph at 100 nodes. One list row
\* stands for every row: rows hold their own confirm and remove state.

CONSTANTS
  Online,   \* the connection is up
  Writable  \* the person may write the Space

ASSUME Online \in BOOLEAN /\ Writable \in BOOLEAN

People == {"person"}

Cap == 2

\* retry reads the relations again; expand and collapse grow and shrink the
\* graph; retryExpand reads the expansions again; filter and showAll hide and
\* show predicates; addLink opens the form, cancel closes it and submit
\* writes it; unlink asks to remove a row's link, confirm removes it and keep
\* leaves it.
Buttons == {"retry", "expand", "collapse", "retryExpand", "filter",
            "showAll", "addLink", "cancel", "submit", "unlink", "confirm",
            "keep"}

VARIABLES
  read,     \* the object's relation read
  nodes,    \* the nodes Expand added to the graph
  expRead,  \* the expanded nodes' relation read
  filtered, \* a predicate chip hides some relations
  form,     \* the Add link form
  addFail,  \* the form says why the last link failed
  row,      \* the list row's Remove link state
  rmFail    \* the row says why the last removal failed
vars == <<read, nodes, expRead, filtered, form, addFail, row, rmFail>>

\* Edits is whether the editing presses can show.
Edits == read = "ready" /\ Writable /\ Online

Shown(p) ==
  (IF read = "failed" THEN {"retry"} ELSE {})
  \cup (IF read = "ready" THEN {"filter"} ELSE {})
  \cup (IF read = "ready" /\ filtered THEN {"showAll"} ELSE {})
  \cup (IF read = "ready" /\ Online /\ nodes < Cap THEN {"expand"} ELSE {})
  \cup (IF read = "ready" /\ Online /\ nodes > 0 THEN {"collapse"} ELSE {})
  \cup (IF read = "ready" /\ Online /\ expRead = "failed"
          THEN {"retryExpand"} ELSE {})
  \cup (IF Edits /\ form = "closed" THEN {"addLink"} ELSE {})
  \cup (IF Edits /\ form = "open" THEN {"cancel", "submit"} ELSE {})
  \cup (IF Edits /\ row = "idle" THEN {"unlink"} ELSE {})
  \cup (IF Edits /\ row = "confirming" THEN {"confirm", "keep"} ELSE {})

\* What the enforcing components accept.
Allowed(p, b) ==
  \/ b = "retry" /\ read = "failed"
  \/ b = "filter" /\ read = "ready"
  \/ b = "showAll" /\ read = "ready" /\ filtered
  \/ b = "expand" /\ read = "ready" /\ Online /\ nodes < Cap
  \/ b = "collapse" /\ read = "ready" /\ nodes > 0
  \/ b = "retryExpand" /\ expRead = "failed"
  \/ b = "addLink" /\ Edits /\ form = "closed"
  \/ b \in {"cancel", "submit"} /\ Edits /\ form = "open"
  \/ b = "unlink" /\ Edits /\ row = "idle"
  \/ b \in {"confirm", "keep"} /\ Edits /\ row = "confirming"

\* What a state tells the person beside its presses.
Hint(p) ==
  CASE read = "loading" -> "Loading relations"
    [] form = "adding" -> "Adding the link"
    [] row = "removing" -> "Removing the link"
    [] OTHER -> ""

Init ==
  /\ read = "loading"
  /\ nodes = 0
  /\ expRead = "none"
  /\ filtered = FALSE
  /\ form = "closed"
  /\ addFail = FALSE
  /\ row = "idle"
  /\ rmFail = FALSE

\* The relation read arrives.
Arrive ==
  /\ read = "loading"
  /\ read' = "ready"
  /\ UNCHANGED <<nodes, expRead, filtered, form, addFail, row, rmFail>>

\* The relation read fails.
Fail ==
  /\ read = "loading"
  /\ read' = "failed"
  /\ UNCHANGED <<nodes, expRead, filtered, form, addFail, row, rmFail>>

\* Retry reads the relations again.
Retry(p) ==
  /\ "retry" \in Shown(p)
  /\ read' = "loading"
  /\ UNCHANGED <<nodes, expRead, filtered, form, addFail, row, rmFail>>

\* Expand draws one more node and reads the expanded nodes' relations.
Expand(p) ==
  /\ "expand" \in Shown(p)
  /\ nodes' = nodes + 1
  /\ expRead' = "loading"
  /\ UNCHANGED <<read, filtered, form, addFail, row, rmFail>>

\* Collapse drops a node and every node beyond it; the rest read again.
Collapse(p) ==
  /\ "collapse" \in Shown(p)
  /\ nodes' \in 0..(nodes - 1)
  /\ expRead' = IF nodes' = 0 THEN "none" ELSE "loading"
  /\ UNCHANGED <<read, filtered, form, addFail, row, rmFail>>

\* The expansion read arrives or fails; the graph stays drawn either way.
ExpandDone ==
  /\ expRead = "loading"
  /\ expRead' \in {"ready", "failed"}
  /\ UNCHANGED <<read, nodes, filtered, form, addFail, row, rmFail>>

\* Retry reads the expansions again.
RetryExpand(p) ==
  /\ "retryExpand" \in Shown(p)
  /\ expRead' = "loading"
  /\ UNCHANGED <<read, nodes, filtered, form, addFail, row, rmFail>>

\* A chip hides or shows its predicate.
Filter(p) ==
  /\ "filter" \in Shown(p)
  /\ filtered' \in BOOLEAN
  /\ UNCHANGED <<read, nodes, expRead, form, addFail, row, rmFail>>

\* Show all shows every predicate again.
ShowAll(p) ==
  /\ "showAll" \in Shown(p)
  /\ filtered' = FALSE
  /\ UNCHANGED <<read, nodes, expRead, form, addFail, row, rmFail>>

\* Add link opens the form.
OpenForm(p) ==
  /\ "addLink" \in Shown(p)
  /\ form' = "open"
  /\ addFail' = FALSE
  /\ UNCHANGED <<read, nodes, expRead, filtered, row, rmFail>>

\* Cancel closes the form.
Cancel(p) ==
  /\ "cancel" \in Shown(p)
  /\ form' = "closed"
  /\ addFail' = FALSE
  /\ UNCHANGED <<read, nodes, expRead, filtered, row, rmFail>>

\* Add writes the link; the form waits with its fields disabled.
Submit(p) ==
  /\ "submit" \in Shown(p)
  /\ form' = "adding"
  /\ addFail' = FALSE
  /\ UNCHANGED <<read, nodes, expRead, filtered, row, rmFail>>

\* The link lands and the form closes; the next revision draws it.
AddLand ==
  /\ form = "adding"
  /\ form' = "closed"
  /\ UNCHANGED <<read, nodes, expRead, filtered, addFail, row, rmFail>>

\* The link fails; the form stays open and says why.
AddFail ==
  /\ form = "adding"
  /\ form' = "open"
  /\ addFail' = TRUE
  /\ UNCHANGED <<read, nodes, expRead, filtered, row, rmFail>>

\* Remove link asks once more on its row.
Unlink(p) ==
  /\ "unlink" \in Shown(p)
  /\ row' = "confirming"
  /\ rmFail' = FALSE
  /\ UNCHANGED <<read, nodes, expRead, filtered, form, addFail>>

\* Keep leaves the link.
Keep(p) ==
  /\ "keep" \in Shown(p)
  /\ row' = "idle"
  /\ UNCHANGED <<read, nodes, expRead, filtered, form, addFail, rmFail>>

\* Remove deletes the link; the row waits with its presses disabled.
Confirm(p) ==
  /\ "confirm" \in Shown(p)
  /\ row' = "removing"
  /\ rmFail' = FALSE
  /\ UNCHANGED <<read, nodes, expRead, filtered, form, addFail>>

\* The removal lands; the next revision drops the row.
RemoveLand ==
  /\ row = "removing"
  /\ row' = "idle"
  /\ UNCHANGED <<read, nodes, expRead, filtered, form, addFail, rmFail>>

\* The removal fails; the row asks again and says why.
RemoveFail ==
  /\ row = "removing"
  /\ row' = "confirming"
  /\ rmFail' = TRUE
  /\ UNCHANGED <<read, nodes, expRead, filtered, form, addFail>>

Next ==
  \/ Arrive \/ Fail \/ ExpandDone \/ AddLand \/ AddFail \/ RemoveLand
  \/ RemoveFail
  \/ \E p \in People :
       \/ Retry(p) \/ Expand(p) \/ Collapse(p) \/ RetryExpand(p) \/ Filter(p)
       \/ ShowAll(p) \/ OpenForm(p) \/ Cancel(p) \/ Submit(p) \/ Unlink(p)
       \/ Keep(p) \/ Confirm(p)

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

TypeOK ==
  /\ read \in {"loading", "ready", "failed"}
  /\ nodes \in 0..Cap
  /\ expRead \in {"none", "loading", "ready", "failed"}
  /\ filtered \in BOOLEAN
  /\ form \in {"closed", "open", "adding"}
  /\ addFail \in BOOLEAN
  /\ row \in {"idle", "confirming", "removing"}
  /\ rmFail \in BOOLEAN

\* Editing presses show only with write permission and a connection.
EditNeedsWriteOnline ==
  Shown("person") \cap {"addLink", "submit", "unlink", "confirm"} # {}
    => Writable /\ Online
\* Offline, nothing that reads further or writes the Space shows.
OfflineIsReadOnly ==
  ~Online =>
    Shown("person") \cap {"expand", "collapse", "addLink", "submit",
                          "unlink", "confirm"} = {}
\* The graph never holds more expanded nodes than the cap.
NodesWithinCap == nodes <= Cap
\* Expand shows only below the cap.
ExpandOnlyBelowCap == "expand" \in Shown("person") => nodes < Cap
\* Only an expanded graph reads expansions.
ExpansionsNeedNodes == expRead = "none" <=> nodes = 0
\* No write starts again while it runs.
OneWritePerPress ==
  /\ form = "adding" => "submit" \notin Shown("person")
  /\ row = "removing" => "confirm" \notin Shown("person")
\* A failure says why inline beside a press that tries again: the form stays
\* open, and the row offers Remove or Remove link.
FailureOffersAgain ==
  /\ addFail => form = "open"
  /\ rmFail /\ Edits => Shown("person") \cap {"unlink", "confirm"} # {}
\* A failed expansion read offers Retry while the graph is drawn online.
ExpansionFailureOffersRetry ==
  read = "ready" /\ Online /\ expRead = "failed"
    => "retryExpand" \in Shown("person")
\* Hidden predicates can always be shown again.
FilterReversible == read = "ready" /\ filtered => "showAll" \in Shown("person")
====

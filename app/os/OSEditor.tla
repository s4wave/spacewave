---- MODULE OSEditor ----
\* The OS Editor: one OS Config draft edited across Setup, Linux kernel and
\* Buildroot views, solved by a Worker and saved.
\*
\* The World owns the saved revision (head); another writer may save at any
\* time. The editor owns the draft, the revision its content was built from
\* (basis) and the revision Save is fenced on (base). The Worker owns the
\* answer to a solve and a save, and refuses a save whose fence is not the
\* head. The Space owns the person's access, which is pending until the
\* Space says. Each domain view reads its own catalog for the draft's
\* source once it opens; Setup needs none. BuildRun.tla models the Build
\* view. OSEditor.mutants.json lists the refuted designs and the rule each
\* breaks.

EXTENDS Naturals

People == {"me"}
Buttons == {"edit", "changeSource", "reset", "keepMine", "save",
            "retrySolve", "retryCatalog"}
Writes == Buttons \ {"retryCatalog"}

Accesses == {"pending", "reader", "writer"}
Tabs == {"setup", "domain"}
Catalogs == {"none", "loading", "failed", "loaded"}
Solves == {"idle", "running", "resolved", "conflict", "stale", "failed"}
Saves == {"none", "saving", "failed"}
Max == 2

\* access: what the Space lets the person do. tab: the view shown.
\* catalog: the domain view's catalog read; fresh: it is for the draft's
\* current source. dirty: the draft differs from the saved revision.
\* solve: the Worker's answer for the current draft. late: an answer for an
\* older draft is in flight. save: the save press. online: a Worker can be
\* reached. head: the World's saved revision. basis: the revision the
\* draft's content was built from. base: the revision Save sends as its
\* fence. fence: the fence of the save in flight.
VARIABLES access, tab, catalog, fresh, dirty, solve, late, save, online,
          head, basis, base, fence
vars == <<access, tab, catalog, fresh, dirty, solve, late, save, online,
          head, basis, base, fence>>
world == <<head, basis, base, fence>>

Writer(p) == access = "writer"
Idle == save # "saving"
Behind == dirty /\ base # head
Editable(p) == Writer(p) /\ Idle /\ (tab = "setup" \/ catalog = "loaded")
CanSave(p) ==
  Writer(p) /\ Idle /\ dirty /\ solve = "resolved" /\ online /\ ~Behind

\* The presses on screen, derived from the state alone.
Shown(p) ==
  (IF Editable(p) THEN {"edit"} ELSE {})
  \cup (IF Writer(p) /\ Idle /\ tab = "setup" THEN {"changeSource"} ELSE {})
  \cup (IF Writer(p) /\ Idle /\ dirty THEN {"reset"} ELSE {})
  \cup (IF Writer(p) /\ Idle /\ Behind THEN {"keepMine"} ELSE {})
  \cup (IF CanSave(p) THEN {"save"} ELSE {})
  \cup (IF Writer(p) /\ solve = "failed" /\ online THEN {"retrySolve"} ELSE {})
  \cup (IF tab = "domain" /\ catalog = "failed" /\ online
        THEN {"retryCatalog"} ELSE {})

\* What the editor and the Worker accept.
Allowed(p, b) ==
  CASE b = "edit" -> Editable(p)
    [] b = "changeSource" -> Writer(p) /\ Idle
    [] b = "reset" -> Writer(p) /\ Idle /\ dirty
    [] b = "keepMine" -> Writer(p) /\ Idle /\ Behind
    [] b = "save" -> CanSave(p)
    [] b = "retrySolve" -> Writer(p) /\ solve = "failed" /\ online
    [] b = "retryCatalog" -> catalog = "failed" /\ online
    [] OTHER -> FALSE

\* What the editor says while a press is missing.
Hint(p) ==
  CASE access = "pending" -> "Checking access"
    [] tab = "domain" /\ catalog = "loading" -> "Loading catalog"
    [] save = "saving" -> "Saving"
    [] Behind -> "Saved elsewhere"
    [] solve = "running" -> "Resolving"
    [] solve = "conflict" -> "Conflict"
    [] solve = "stale" -> "No Worker online"
    [] ~online -> "Offline"
    [] ~Writer(p) -> "Read only"
    [] OTHER -> ""

Press(b) == b \in Shown("me")

Init ==
  /\ access = "pending" /\ tab = "setup" /\ catalog = "none" /\ fresh = TRUE
  /\ dirty = FALSE /\ solve = "idle" /\ late = FALSE /\ save = "none"
  /\ online = TRUE /\ head = 0 /\ basis = 0 /\ base = 0 /\ fence = 0

\* The Space states the person's role, and may change it later.
Access ==
  /\ \E a \in {"reader", "writer"} : access' = a
  /\ UNCHANGED <<tab, catalog, fresh, dirty, solve, late, save, online, world>>

\* Opening a domain view reads its catalog for the draft's source once.
OpenTab ==
  /\ \E t \in Tabs : tab' = t
  /\ catalog' = IF tab' = "domain" /\ catalog = "none" THEN "loading"
                ELSE catalog
  /\ UNCHANGED <<access, fresh, dirty, solve, late, save, online, world>>

CatalogLoad ==
  /\ catalog = "loading" /\ online
  /\ \E c \in {"failed", "loaded"} : catalog' = c
  /\ fresh' = TRUE
  /\ UNCHANGED <<access, tab, dirty, solve, late, save, online, world>>

RetryCatalog ==
  /\ Press("retryCatalog") /\ catalog' = "loading"
  /\ UNCHANGED <<access, tab, fresh, dirty, solve, late, save, online, world>>

\* NewDraft makes a new draft revision and asks the Worker to solve it; an
\* answer still out for the older revision becomes late. Without a Worker
\* the draft is kept and marked stale.
NewDraft ==
  /\ late' = (late \/ solve = "running")
  /\ solve' = IF online THEN "running" ELSE "stale"
  /\ save' = "none"

\* An edit keeps the draft's basis.
Edit ==
  /\ Press("edit") /\ NewDraft
  /\ \E d \in BOOLEAN : dirty' = d
  /\ UNCHANGED <<access, tab, catalog, fresh, online, world>>

\* A new source makes every catalog read for the old one stale: a read
\* domain catalog is read again for the draft's source.
ChangeSource ==
  /\ Press("changeSource") /\ NewDraft /\ dirty' = TRUE
  /\ catalog' = IF catalog = "none" THEN "none" ELSE "loading"
  /\ fresh' = FALSE
  /\ UNCHANGED <<access, tab, online, world>>

\* Discard takes the saved revision as the draft.
Reset ==
  /\ Press("reset") /\ NewDraft /\ dirty' = FALSE
  /\ basis' = head /\ base' = head
  /\ UNCHANGED <<access, tab, catalog, fresh, online, head, fence>>

\* Keep my changes moves a draft built on an older save onto the newer one
\* on purpose: the next save replaces it, after a new solve.
KeepMine ==
  /\ Press("keepMine") /\ NewDraft /\ dirty' = TRUE
  /\ basis' = head /\ base' = head
  /\ UNCHANGED <<access, tab, catalog, fresh, online, head, fence>>

RetrySolve ==
  /\ Press("retrySolve") /\ solve' = "running"
  /\ UNCHANGED <<access, tab, catalog, fresh, dirty, late, save, online, world>>

\* The Worker answers the current draft.
Answer ==
  /\ solve = "running" /\ online
  /\ \E s \in {"resolved", "conflict", "failed"} : solve' = s
  /\ UNCHANGED <<access, tab, catalog, fresh, dirty, late, save, online, world>>

\* An answer for an older draft arrives and is dropped.
LateAnswer ==
  /\ late /\ late' = FALSE
  /\ UNCHANGED <<access, tab, catalog, fresh, dirty, solve, save, online, world>>

\* Another writer saves. A clean draft follows the new save; a changed
\* draft keeps the revision it was built from.
RemoteSave ==
  /\ head < Max /\ head' = head + 1
  /\ IF ~dirty /\ Idle
       THEN basis' = head' /\ base' = head'
       ELSE UNCHANGED <<basis, base>>
  /\ UNCHANGED <<access, tab, catalog, fresh, dirty, solve, late, save,
                 online, fence>>

\* Save sends the draft's base as its fence and keeps the draft while it
\* waits: no edit lands until it settles.
Save ==
  /\ Press("save") /\ save' = "saving" /\ fence' = base
  /\ UNCHANGED <<access, tab, catalog, fresh, dirty, solve, late, online,
                 head, basis, base>>

\* The Worker settles a save: written only over its fence, refused with the
\* draft kept, or a conflict to review once the head moved past the fence.
SaveSettle ==
  /\ save = "saving"
  /\ \/ /\ fence = head /\ head < Max
        /\ head' = head + 1 /\ basis' = head' /\ base' = head'
        /\ save' = "none" /\ dirty' = FALSE /\ solve' = solve
     \/ /\ save' = "failed" /\ dirty' = dirty /\ solve' = solve
        /\ UNCHANGED <<head, basis, base>>
     \/ /\ fence # head
        /\ save' = "none" /\ dirty' = dirty /\ solve' = "conflict"
        /\ UNCHANGED <<head, basis, base>>
  /\ UNCHANGED <<access, tab, catalog, fresh, late, online, fence>>

\* Losing the Worker leaves a running solve stale; reconnecting solves the
\* kept draft again.
Link ==
  /\ online' = ~online
  /\ solve' = CASE online /\ solve = "running" -> "stale"
                [] ~online /\ solve = "stale" -> "running"
                [] OTHER -> solve
  /\ UNCHANGED <<access, tab, catalog, fresh, dirty, late, save, world>>

Next ==
  \/ Access \/ OpenTab \/ CatalogLoad \/ RetryCatalog \/ Edit
  \/ ChangeSource \/ Reset \/ KeepMine \/ RetrySolve \/ Answer
  \/ LateAnswer \/ RemoteSave \/ Save \/ SaveSettle \/ Link

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

TypeOK ==
  /\ access \in Accesses /\ tab \in Tabs /\ catalog \in Catalogs
  /\ fresh \in BOOLEAN /\ dirty \in BOOLEAN /\ solve \in Solves
  /\ late \in BOOLEAN /\ save \in Saves /\ online \in BOOLEAN
  /\ head \in 0..Max /\ basis \in 0..Max /\ base \in 0..Max
  /\ fence \in 0..Max

\* Save is offered only for a resolved answer to the current draft.
SaveOnlyResolved == "save" \in Shown("me") => solve = "resolved"
\* Save is offered only while a Worker can take it.
SaveNeedsWorker == "save" \in Shown("me") => online
\* Save is offered only over the newest save the editor knows.
SaveOnlyCurrent == "save" \in Shown("me") => base = head
\* A changed draft is fenced on the revision its content came from, so the
\* Worker refuses its save once another writer saved.
FencedOnBasis == dirty => base = basis
\* Nobody but a writer sees a press that changes the OS Config, including
\* while the Space has not said.
ReaderOnlyReads == access # "writer" => Shown("me") \cap Writes = {}
\* A loaded catalog is the one for the draft's current source.
CatalogMatchesSource == catalog = "loaded" => fresh
\* A failed solve always offers to solve again while a Worker is online.
FailureOffersRetry ==
  access = "writer" /\ solve = "failed" /\ online => "retrySolve" \in Shown("me")
====

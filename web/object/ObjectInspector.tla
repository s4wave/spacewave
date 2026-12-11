---- MODULE ObjectInspector ----
\* The Object Inspector opens from the active object's pill in the bottom bar
\* and shows that object through four lenses: Overview, Relations, History and
\* Storage. Overview shows what the viewer already holds, so opening the
\* Inspector reads nothing. Each other lens reads only once the person first
\* selects it, and keeps what it read until the Inspector closes. Closing the
\* Inspector drops every read, so the next open reads nothing again.
\*
\* A lens read runs, then arrives or fails. A failed lens offers Retry, which
\* reads again; the other lenses keep working. History reads one page at a
\* time and offers Load more while older entries remain and no page is being
\* read. A failed page keeps the rows already shown and offers Load more again.
\* Storage reports whether the object has missing blocks; while it does and
\* the connection is up, it offers Fetch missing, which reads the object again
\* and asks peers for the missing blocks.
\*
\* Offline, reads still come from local storage, but every action that needs
\* the network or writes the Space hides: Fetch missing, and Delete on the
\* Overview, which also needs write permission on the Space.
\*
\* The connection and the person's permission are fixed for one model: offline
\* with write permission, online read-only, or online with write permission.
\* Every rule is a state predicate, and every state a connection change
\* reaches is reachable under the matching constants, so one config per access
\* checks what a changing connection would.

CONSTANTS
  Online,   \* the connection is up
  Writable  \* the person may write the Space

ASSUME Online \in BOOLEAN /\ Writable \in BOOLEAN

\* online is whether the connection is up.
online == Online

People == {"person"}

Lenses == {"overview", "relations", "history", "storage"}

\* Lazy are the lenses that read when selected.
Lazy == {"relations", "history", "storage"}

ReadStates == {"idle", "loading", "ready", "failed"}

\* open opens the Inspector; select picks a lens; retry reads a failed lens
\* again; more reads the next History page; fetch asks for missing blocks;
\* delete deletes the object.
Buttons == {"open", "close", "select", "retry", "more", "fetch", "delete"}

VARIABLES
  open,     \* whether the Inspector is open
  lens,     \* the selected lens
  read,     \* each lazy lens's read state
  visited,  \* history: the lazy lenses selected since the Inspector opened
  more,     \* History has older entries past the rows shown
  paging,   \* History is reading its next page
  holes     \* Storage found missing blocks
vars == <<open, lens, read, visited, more, paging, holes>>

Idle == [l \in Lazy |-> "idle"]

Shown(p) ==
  IF ~open THEN {"open"}
  ELSE {"close", "select"}
    \cup (IF lens \in Lazy /\ read[lens] = "failed" THEN {"retry"} ELSE {})
    \cup (IF lens = "history" /\ read["history"] = "ready" /\ more /\ ~paging
            THEN {"more"} ELSE {})
    \cup (IF lens = "storage" /\ read["storage"] = "ready" /\ holes /\ online
            THEN {"fetch"} ELSE {})
    \cup (IF lens = "overview" /\ Writable /\ online THEN {"delete"} ELSE {})

\* What the enforcing components accept.
Allowed(p, b) ==
  \/ b = "open" /\ ~open
  \/ b \in {"close", "select"} /\ open
  \/ b = "retry" /\ open /\ lens \in Lazy /\ read[lens] = "failed"
  \/ b = "more" /\ open /\ read["history"] = "ready" /\ more /\ ~paging
  \/ b = "fetch" /\ open /\ read["storage"] = "ready" /\ holes /\ online
  \/ b = "delete" /\ open /\ Writable /\ online

\* What a state tells the person beside its presses.
Hint(p) ==
  CASE open /\ lens \in Lazy /\ read[lens] = "loading" -> "Names what it reads"
    [] OTHER -> ""

Init ==
  /\ open = FALSE
  /\ lens = "overview"
  /\ read = Idle
  /\ visited = {}
  /\ more = FALSE
  /\ paging = FALSE
  /\ holes = FALSE

\* The person clicks the object pill. Overview shows what the viewer holds.
Open(p) ==
  /\ "open" \in Shown(p)
  /\ open' = TRUE
  /\ lens' = "overview"
  /\ UNCHANGED <<read, visited, more, paging, holes>>

\* Closing drops every lens read, and the next open starts on Overview.
Close(p) ==
  /\ "close" \in Shown(p)
  /\ open' = FALSE
  /\ lens' = "overview"
  /\ read' = Idle
  /\ visited' = {}
  /\ more' = FALSE
  /\ paging' = FALSE
  /\ holes' = FALSE

\* Selecting a lens starts its first read; a lens already read keeps it.
Select(p, l) ==
  /\ "select" \in Shown(p)
  /\ lens' = l
  /\ read' = IF l \in Lazy /\ read[l] = "idle"
               THEN [read EXCEPT ![l] = "loading"] ELSE read
  /\ visited' = IF l \in Lazy THEN visited \cup {l} ELSE visited
  /\ UNCHANGED <<open, more, paging, holes>>

\* A lens read arrives. History learns whether older entries remain, and
\* Storage whether blocks are missing.
Arrive(l) ==
  /\ open
  /\ read[l] = "loading"
  /\ read' = [read EXCEPT ![l] = "ready"]
  /\ more' \in IF l = "history" THEN BOOLEAN ELSE {more}
  /\ holes' \in IF l = "storage" THEN BOOLEAN ELSE {holes}
  /\ UNCHANGED <<open, lens, visited, paging>>

\* A lens read fails; the other lenses keep their state.
Fail(l) ==
  /\ open
  /\ read[l] = "loading"
  /\ read' = [read EXCEPT ![l] = "failed"]
  /\ UNCHANGED <<open, lens, visited, more, paging, holes>>

\* Retry reads the failed lens again.
Retry(p) ==
  /\ "retry" \in Shown(p)
  /\ read' = [read EXCEPT ![lens] = "loading"]
  /\ UNCHANGED <<open, lens, visited, more, paging, holes>>

\* Load more reads the next History page below the rows shown.
LoadMore(p) ==
  /\ "more" \in Shown(p)
  /\ paging' = TRUE
  /\ UNCHANGED <<open, lens, read, visited, more, holes>>

\* The next page arrives, and says whether older entries remain.
PageArrive ==
  /\ paging
  /\ paging' = FALSE
  /\ more' \in BOOLEAN
  /\ UNCHANGED <<open, lens, read, visited, holes>>

\* The next page fails; the rows shown stay and Load more returns.
PageFail ==
  /\ paging
  /\ paging' = FALSE
  /\ UNCHANGED <<open, lens, read, visited, more, holes>>

\* Fetch missing reads Storage again and asks peers for the missing blocks.
FetchMissing(p) ==
  /\ "fetch" \in Shown(p)
  /\ read' = [read EXCEPT !["storage"] = "loading"]
  /\ holes' = FALSE
  /\ UNCHANGED <<open, lens, visited, more, paging>>

\* Delete removes the object; its viewer and the Inspector close.
Delete(p) ==
  /\ "delete" \in Shown(p)
  /\ open' = FALSE
  /\ lens' = "overview"
  /\ read' = Idle
  /\ visited' = {}
  /\ more' = FALSE
  /\ paging' = FALSE
  /\ holes' = FALSE

Next ==
  \/ \E p \in People : Open(p) \/ Close(p) \/ Retry(p) \/ LoadMore(p)
                         \/ FetchMissing(p) \/ Delete(p)
  \/ \E p \in People, l \in Lenses : Select(p, l)
  \/ \E l \in Lazy : Arrive(l) \/ Fail(l)
  \/ PageArrive
  \/ PageFail

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

TypeOK ==
  /\ open \in BOOLEAN
  /\ lens \in Lenses
  /\ read \in [Lazy -> ReadStates]
  /\ visited \subseteq Lazy
  /\ more \in BOOLEAN
  /\ paging \in BOOLEAN
  /\ holes \in BOOLEAN

\* A lens reads only after the person selected it since the Inspector opened.
LazyReads == \A l \in Lazy : read[l] # "idle" => l \in visited
\* A closed Inspector holds no reads.
ClosedReadsNothing == ~open => read = Idle /\ ~paging
\* A failed lens always offers Retry while selected.
FailureOffersRetry ==
  open /\ lens \in Lazy /\ read[lens] = "failed" => "retry" \in Shown("person")
\* Offline, nothing that needs the network or writes the Space shows.
OfflineIsReadOnly == ~online => Shown("person") \cap {"fetch", "delete"} = {}
\* Delete shows only with write permission.
DeleteNeedsPermission == "delete" \in Shown("person") => Writable
\* Only a read History page carries older entries and a page read.
PagingOnlyReady == (more \/ paging) => read["history"] = "ready"
\* Only a read Storage result carries missing blocks.
HolesOnlyReady == holes => read["storage"] = "ready"
====

---- MODULE SpaceAppFrame ----
\* The frame that defineView puts around a Space app's view, for one person
\* with one pane open on one app object. The frame owns everything the author
\* does not write: loading, attaching, failure with Retry, the two "wrong
\* build" messages, the catching up mark while a live read follows new
\* arguments, and the notice for a change the Space refused.
CONSTANT Notice  \* Who reports a refused change. "frame": the frame shows a
                 \* notice with Try again and Dismiss. "view": the view passed
                 \* { notice: false } and shows the failure and its own Try
                 \* again. "silent": only the hook's error field carries it;
                 \* refuted, see RefusedChangeIsReported.

People == {"member"}
Buttons == {"retry", "search", "change", "again", "dismiss"}

VARIABLES
  pane,    \* what the frame shows in the pane
  rows,    \* which rows the view draws from
  change   \* the one change this view may have in flight
vars == <<pane, rows, change>>

Panes == {"loading", "content", "failed", "newer", "missing"}
Rows == {"none", "current", "previous"}
Changes == {"idle", "pending", "refused"}

\* The frame's own controls and the view's controls it lets through.
Shown(p) ==
  CASE pane = "failed" -> {"retry"}
    [] pane = "content" ->
         {"search"}
           \cup (IF change # "pending" THEN {"change"} ELSE {})
           \cup (IF change = "refused" /\ Notice \in {"frame", "view"}
                 THEN {"again"} ELSE {})
           \cup (IF change = "refused" /\ Notice = "frame"
                 THEN {"dismiss"} ELSE {})
    [] OTHER -> {}

\* What the hooks and the Space accept. The mutation hook refuses a second
\* change while one is pending, so the control is off until it settles.
Allowed(p, b) ==
  CASE b = "retry" -> pane = "failed"
    [] b = "search" -> pane = "content"
    [] b = "change" -> pane = "content" /\ change # "pending"
    [] b \in {"again", "dismiss"} -> pane = "content" /\ change = "refused"

\* What the frame says when there is nothing to press.
Hint(p) ==
  CASE pane = "loading" -> "Loading"
    [] pane = "newer" -> "This object needs a newer build"
    [] pane = "missing" -> "The build for this object is missing"
    [] OTHER -> ""

Init == pane = "loading" /\ rows = "none" /\ change = "idle"

\* The frame attaches and the first rows arrive.
Attach == pane = "loading" /\ pane' = "content" /\ rows' = "current" /\ UNCHANGED change

\* Attaching fails. The frame shows the reason with Retry.
AttachFails == pane = "loading" /\ pane' = "failed" /\ UNCHANGED <<rows, change>>

\* The object was written by a newer version of the app than the one installed.
ObjectIsNewer == pane = "loading" /\ pane' = "newer" /\ UNCHANGED <<rows, change>>

\* No installed build provides this object's app.
BuildIsMissing == pane = "loading" /\ pane' = "missing" /\ UNCHANGED <<rows, change>>

\* A build that fits is installed, or the open view is replaced by a rebuild or
\* a rollback. The frame attaches again without closing the pane.
BuildChanges ==
  /\ pane \in {"newer", "missing", "content"}
  /\ pane' = "loading" /\ rows' = "none" /\ change' = "idle"

\* The connection or a live read fails. The frame replaces the view, and the
\* view's pending change ends with it: after Retry the rows show whether the
\* Space accepted it.
LoseConnection ==
  /\ pane = "content"
  /\ pane' = "failed" /\ rows' = "none" /\ change' = "idle"

Retry == "retry" \in Shown("member") /\ pane' = "loading" /\ UNCHANGED <<rows, change>>

\* The person changes what a live read asks for. The previous rows stay on
\* screen and the frame marks that it is catching up.
Search == "search" \in Shown("member") /\ rows' = "previous" /\ UNCHANGED <<pane, change>>

\* The rows for the new arguments arrive.
RowsArrive == pane = "content" /\ rows = "previous" /\ rows' = "current" /\ UNCHANGED <<pane, change>>

\* The person presses a control that changes shared rows.
Change == "change" \in Shown("member") /\ change' = "pending" /\ UNCHANGED <<pane, rows>>

\* The Space accepts the change. The rows update through the live read.
Accepted == pane = "content" /\ change = "pending" /\ change' = "idle" /\ UNCHANGED <<pane, rows>>

\* The Space or the handler refuses the change.
Refused == pane = "content" /\ change = "pending" /\ change' = "refused" /\ UNCHANGED <<pane, rows>>

\* The person tries the refused change again. It is the same request, so it
\* applies at most once.
Again == "again" \in Shown("member") /\ change' = "pending" /\ UNCHANGED <<pane, rows>>

Dismiss == "dismiss" \in Shown("member") /\ change' = "idle" /\ UNCHANGED <<pane, rows>>

Next ==
  \/ Attach \/ AttachFails \/ ObjectIsNewer \/ BuildIsMissing \/ BuildChanges
  \/ LoseConnection \/ Retry \/ Search \/ RowsArrive
  \/ Change \/ Accepted \/ Refused \/ Again \/ Dismiss

TypeOK == pane \in Panes /\ rows \in Rows /\ change \in Changes

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* The view is drawn only with rows to draw from, and only then.
ContentHasRows == (pane = "content") <=> (rows # "none")

\* Changing what a read asks for never sends the pane back to loading.
CatchingUpKeepsRows == (rows = "previous") => (pane = "content")

\* A refused change always leaves the person a way to try it again.
RefusedChangeIsReported ==
  (pane = "content" /\ change = "refused") => ("again" \in Shown("member"))

\* A pending change ends when the frame replaces the view.
NoChangeOutlivesItsView == (pane # "content") => (change = "idle")
====

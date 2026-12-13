---- MODULE ForgeViewer ----
\* The shell every Forge viewer (Job, Task, Pass, Execution, Worker,
\* Cluster, Dashboard) draws in, as the person sees it. The bar and the
\* facts column are specified in web/object/ViewerBar.tla and
\* web/object/ViewerSide.tla; this spec adds what the Forge shell owns:
\*
\* - the record's read state: waiting, failed, empty, or read;
\* - the record's outcome once read: running, failed or succeeded, which
\*   the badge words and a failed record states in a notice naming why;
\* - the view choice in the bar: the list first, then the other views;
\* - a row's disclosure in the list, which opens its detail in place, such
\*   as a Job's task opening to its latest run and log.
\*
\* While the record is not read the status takes the body: the view
\* choice, the presses and the facts are gone, and a failed read offers
\* Retry. The record can change at any time while the viewer is open, as
\* the run it shows moves on; the disclosure and the view survive it.
\*
\* People: one person who can read the Space. A person who cannot reach
\* the Space never opens the viewer, and the bar's actions (Add Task, Start
\* Worker, Create Job) are offered only where the wizard or binding allows
\* them, which their own components enforce.

People == {"person"}

Buttons == {"retry", "view", "toggle", "open", "action"}

VARIABLES
  read,    \* "waiting", "failed", "empty" or "read"
  outcome, \* "running", "failed" or "succeeded"; meaningful once read
  view,    \* "list" or "other": the view the bar's choice shows
  row      \* "closed" or "open": the first row's disclosure
vars == <<read, outcome, view, row>>

\* Notice is what the line under the bar says.
Notice ==
  IF read = "read" /\ outcome = "failed" THEN "why it failed" ELSE "none"

Shown(p) ==
  CASE read = "failed" -> {"retry"}
    [] read = "read" ->
         {"view", "action"} \cup
           (IF view = "list" THEN {"toggle", "open"} ELSE {})
    [] OTHER -> {}

Allowed(p, b) == b \in Buttons

\* What the status says with nothing to press.
Hint(p) ==
  CASE read = "waiting" -> "Loading the record"
    [] read = "empty" -> "No data is stored for the record yet"
    [] OTHER -> ""

Init ==
  /\ read = "waiting"
  /\ outcome \in {"running", "failed", "succeeded"}
  /\ view = "list"
  /\ row = "closed"

\* The block read finishes, or a watch reopens after a failure.
Read ==
  /\ read = "waiting"
  /\ read' \in {"failed", "empty", "read"}
  /\ UNCHANGED <<outcome, view, row>>

\* The record changes while the viewer is open: a run finishes or restarts.
Change ==
  /\ read \in {"read", "empty"}
  /\ read' = "read"
  /\ outcome' \in {"running", "failed", "succeeded"}
  /\ UNCHANGED <<view, row>>

Retry(p) ==
  /\ "retry" \in Shown(p)
  /\ read' = "waiting"
  /\ UNCHANGED <<outcome, view, row>>

SwitchView(p) ==
  /\ "view" \in Shown(p)
  /\ view' = IF view = "list" THEN "other" ELSE "list"
  /\ UNCHANGED <<read, outcome, row>>

Toggle(p) ==
  /\ "toggle" \in Shown(p)
  /\ row' = IF row = "open" THEN "closed" ELSE "open"
  /\ UNCHANGED <<read, outcome, view>>

\* Open and the bar's action leave this viewer or open a wizard; the shell
\* is unchanged.
Leave(p) ==
  /\ \E b \in {"open", "action"} : b \in Shown(p)
  /\ UNCHANGED vars

Next ==
  \/ Read \/ Change
  \/ \E p \in People :
       Retry(p) \/ SwitchView(p) \/ Toggle(p) \/ Leave(p)

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* While the record is not read, the status alone fills the body.
StatusHidesControls ==
  read # "read" => Shown("person") \cap {"view", "action", "toggle", "open"} = {}
\* A failed read always offers Retry.
FailedReadRecovers == read = "failed" => "retry" \in Shown("person")
\* A failed record says why on the first screen, whichever view shows.
FailureSaysWhy ==
  (read = "read" /\ outcome = "failed") => Notice = "why it failed"
\* The disclosure is a press only where the list shows.
ToggleOnlyInList == "toggle" \in Shown("person") => view = "list"
====

---- MODULE FlowgraphWorkbench ----
\* What the Flowgraph viewer draws for the graph's runs: the run list in the
\* side column, the run the canvas shows, and the presses on that run.
\*
\* The list is a watch: it loads, follows each run the backend starts or
\* settles, and fails with Retry. The canvas follows the newest run until
\* the person presses another row or hides the run; pressing the shown row
\* hides it, and pressing the newest row follows the newest again. The shown
\* run is its own watch with Retry. Cancel and Resume are offered from the
\* watched run state, by the rules CancelRun and ResumeRun enforce, and one
\* write runs at a time. Another writer can settle, resume or cancel the
\* run while the press is in flight; the backend then refuses and the
\* viewer shows the refusal as a toast.
\*
\* People is the person holding the mount's write authority: the viewer
\* has no read-only mode, so a reader meets the same refusal on any write.
\* A standing run keeps no Cancel; it is left out because its presses are
\* the paused case's minus Cancel, which CancelOnlyLive already covers.

EXTENDS Naturals, Sequences

CONSTANT TwoRuns, \* a second run can start while the first is shown
         Faults   \* the watches fail and other writers race this viewer

\* RunOrder lists the runs the backend can start, oldest first; a second
\* run reaches a newer run arriving while an older one is shown.
RunOrder == IF TwoRuns THEN <<"r1", "r2">> ELSE <<"r1">>
Runs == {RunOrder[i] : i \in 1..Len(RunOrder)}
Index(r) == CHOOSE i \in 1..Len(RunOrder) : RunOrder[i] = r
Newer(a, b) == Index(a) > Index(b)

People == {"writer"}

Buttons == {"retryList", "pickRun", "hide", "retryRun", "cancel", "resume"}

VARIABLES
  started,  \* the runs the backend has started
  state,    \* each started run's stored state
  list,     \* the run list watch: loading, ready or failed
  pick,     \* "latest", "none", or the run the person pressed
  read,     \* the run watch's result: loading, ready or failed
  readFor,  \* the run that result is for; the watch restarts on a new run
  pending,  \* the write in flight: none, cancel or resume
  target,   \* the run the write in flight names, or "none"
  refused   \* the last write was refused; the toast says why
vars == <<started, state, list, pick, read, readFor, pending, target, refused>>

Newest == IF started = {} THEN "none"
          ELSE CHOOSE r \in started : \A o \in started \ {r} : Newer(r, o)

\* ShownRun is the run the canvas shows, or "none". Following the newest
\* needs the list, since the newest run's key comes from it.
ShownRun ==
  CASE pick = "latest" /\ list = "ready" -> Newest
    [] pick = "latest" -> "none"
    [] OTHER -> pick

\* Read is the shown run's watch, keyed by the run like the hook.
Read == IF readFor = ShownRun THEN read ELSE "loading"

Live == ShownRun # "none" /\ Read = "ready"

Shown(p) ==
  (IF list = "failed" THEN {"retryList"} ELSE {})
    \cup (IF list = "ready" /\ started # {} THEN {"pickRun"} ELSE {})
    \cup (IF ShownRun # "none" THEN {"hide"} ELSE {})
    \cup (IF ShownRun # "none" /\ Read = "failed" THEN {"retryRun"} ELSE {})
    \cup (IF Live /\ pending = "none" /\ state[ShownRun] \in {"running", "paused"}
          THEN {"cancel"} ELSE {})
    \cup (IF Live /\ pending = "none" /\ state[ShownRun] = "paused"
          THEN {"resume"} ELSE {})

\* CancelRun takes a running or paused run; ResumeRun a paused one. The
\* list and run watches always take a retry and a pick.
Allowed(p, b) ==
  \/ b = "retryList" /\ list = "failed"
  \/ b = "pickRun" /\ started # {}
  \/ b = "hide" /\ ShownRun # "none"
  \/ b = "retryRun" /\ ShownRun # "none" /\ Read = "failed"
  \/ b = "cancel" /\ ShownRun # "none" /\ state[ShownRun] \in {"running", "paused"}
  \/ b = "resume" /\ ShownRun # "none" /\ state[ShownRun] = "paused"

Hint(p) ==
  CASE list = "loading" -> "Loading runs"
    [] list = "ready" /\ started = {} ->
         "No runs yet. Start one from a terminal"
    [] OTHER -> ""

Init ==
  /\ started = {}
  /\ state = [r \in Runs |-> "none"]
  /\ list = "loading"
  /\ pick = "latest"
  /\ read = "loading"
  /\ readFor = "none"
  /\ pending = "none"
  /\ target = "none"
  /\ refused = FALSE

\* The backend starts the next run, newer than every run before it.
Start(r) ==
  /\ r \notin started
  /\ \A o \in Runs \ started : o # r => Newer(o, r)
  /\ started' = started \cup {r}
  /\ state' = [state EXCEPT ![r] = "running"]
  /\ UNCHANGED <<list, pick, read, readFor, pending, target, refused>>
\* Moves are the states a run can reach next without this viewer: the
\* engine pauses or completes it, and with Faults another writer resumes or
\* cancels it.
Moves == [s \in {"none", "running", "paused", "complete", "cancelled"} |->
  CASE s = "running" ->
         IF Faults THEN {"paused", "complete", "cancelled"} ELSE {"paused", "complete"}
    [] s = "paused" /\ Faults -> {"running", "cancelled"}
    [] OTHER -> {}]
\* The engine, or another writer, moves a run on.
Move(r) ==
  /\ r \in started
  /\ \E to \in Moves[state[r]] : state' = [state EXCEPT ![r] = to]
  /\ UNCHANGED <<started, list, pick, read, readFor, pending, target, refused>>
\* WatchEnds are the outcomes a loading watch can reach.
WatchEnds == IF Faults THEN {"ready", "failed"} ELSE {"ready"}
\* A list change that moves the followed run restarts the run watch.
ListStep ==
  /\ \/ list = "loading" /\ list' \in WatchEnds
     \/ Faults /\ list = "ready" /\ list' = "failed"
  /\ readFor' = IF pick = "latest" THEN "none" ELSE readFor
  /\ UNCHANGED <<started, state, pick, read, pending, target, refused>>
RetryList(p) ==
  /\ "retryList" \in Shown(p)
  /\ list' = "loading"
  /\ UNCHANGED <<started, state, pick, read, readFor, pending, target, refused>>
ReadStep ==
  /\ ShownRun # "none"
  /\ \/ Read = "loading" /\ read' \in WatchEnds
     \/ Faults /\ Read = "ready" /\ read' = "failed"
  /\ readFor' = ShownRun
  /\ UNCHANGED <<started, state, list, pick, pending, target, refused>>
RetryRun(p) ==
  /\ "retryRun" \in Shown(p)
  /\ read' = "loading"
  /\ UNCHANGED <<started, state, list, pick, readFor, pending, target, refused>>
\* Pressing a row: the shown row hides, the newest row follows the newest.
PickRun(p, r) ==
  /\ "pickRun" \in Shown(p)
  /\ r \in started
  /\ pick' = CASE r = ShownRun -> "none"
               [] r = Newest -> "latest"
               [] OTHER -> r
  /\ readFor' = "none"
  /\ UNCHANGED <<started, state, list, read, pending, target, refused>>
Hide(p) ==
  /\ "hide" \in Shown(p)
  /\ pick' = "none"
  /\ readFor' = "none"
  /\ UNCHANGED <<started, state, list, read, pending, target, refused>>
Press(p, b) ==
  /\ b \in {"cancel", "resume"}
  /\ b \in Shown(p)
  /\ pending' = b
  /\ target' = ShownRun
  /\ refused' = FALSE
  /\ UNCHANGED <<started, state, list, pick, read, readFor>>
\* The write lands on the run the press named, by the backend's rule at
\* that moment; a run another writer moved on refuses it.
Land ==
  /\ pending # "none"
  /\ LET r == target
         ok == IF pending = "cancel" THEN state[r] \in {"running", "paused"}
               ELSE state[r] = "paused"
     IN /\ state' = IF ~ok THEN state
                    ELSE [state EXCEPT ![r] = IF pending = "cancel" THEN "cancelled" ELSE "running"]
        /\ refused' = ~ok
  /\ pending' = "none"
  /\ target' = "none"
  /\ UNCHANGED <<started, list, pick, read, readFor>>

Next ==
  \/ \E r \in Runs : Start(r) \/ Move(r)
  \/ ListStep \/ ReadStep \/ Land
  \/ \E p \in People :
       \/ RetryList(p) \/ RetryRun(p) \/ Hide(p)
       \/ \E r \in Runs : PickRun(p, r)
       \/ \E b \in {"cancel", "resume"} : Press(p, b)

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* The canvas shows only a run the backend started.
ShowsStartedRun == ShownRun = "none" \/ ShownRun \in started
\* Cancel and Resume follow the run's watched state.
CancelOnlyLive == \A p \in People :
  "cancel" \in Shown(p) => state[ShownRun] \in {"running", "paused"}
ResumeOnlyPaused == \A p \in People :
  "resume" \in Shown(p) => state[ShownRun] = "paused"
\* A write names a started run, and only while it is in flight.
WriteNamesRun == (pending = "none") = (target = "none") /\ (target = "none" \/ target \in started)
\* One write at a time.
OneWrite == pending # "none" => \A p \in People :
  Shown(p) \cap {"cancel", "resume"} = {}
TypeOK ==
  /\ started \subseteq Runs
  /\ state \in [Runs -> {"none", "running", "paused", "complete", "cancelled"}]
  /\ list \in {"loading", "ready", "failed"}
  /\ pick \in {"latest", "none"} \cup Runs
  /\ read \in {"loading", "ready", "failed"}
  /\ readFor \in {"none"} \cup Runs
  /\ pending \in {"none", "cancel", "resume"}
  /\ target \in {"none"} \cup Runs
  /\ refused \in BOOLEAN
====

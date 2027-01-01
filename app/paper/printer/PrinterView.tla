---- MODULE PrinterView ----
EXTENDS Naturals

\* What the Printer viewer offers while Devices come and go and a document
\* prints.
\*
\* The printer is reached over several paths, one for each Device with a
\* Connection to it. The bar offers Print while one of them works. A document
\* goes to a Device only once that Device is ready for it, and stays with it,
\* so a path lost before that moves the document to another path and a path
\* lost later ends the job.

CONSTANT Devices \* the Devices with a Connection to the printer

People == {"person"}

Buttons == {"retry", "print"}

VARIABLES
  watch,  \* the Printer's watch: waiting, open or failed
  up,     \* the Devices that reach the printer now
  job,    \* the document: none, offered, taken, stopped, done or failed
  taker,  \* the Devices that took the document
  paper   \* how often the document was printed
vars == <<watch, up, job, taker, paper>>

Over == {"none", "done", "failed"}

Shown(p) ==
  (IF watch = "failed" THEN {"retry"} ELSE {})
    \cup (IF watch = "open" /\ up # {} THEN {"print"} ELSE {})

Allowed(p, b) ==
  \/ b = "retry" /\ watch = "failed"
  \/ b = "print" /\ up # {}

Hint(p) ==
  CASE watch = "waiting" -> "Loading the printer"
    [] watch = "open" /\ up = {} -> "Each Device says why it does not reach the printer"
    [] OTHER -> ""

Init ==
  /\ watch = "waiting"
  /\ up = {}
  /\ job = "none"
  /\ taker = {}
  /\ paper = 0

WatchOpen ==
  /\ watch = "waiting"
  /\ watch' = "open"
  /\ up' \in SUBSET Devices
  /\ UNCHANGED <<job, taker, paper>>
WatchFail ==
  /\ watch # "failed"
  /\ watch' = "failed"
  /\ up' = {}
  /\ UNCHANGED <<job, taker, paper>>
Retry(p) ==
  /\ "retry" \in Shown(p)
  /\ watch' = "waiting"
  /\ UNCHANGED <<up, job, taker, paper>>
Return(d) ==
  /\ watch = "open"
  /\ d \notin up
  /\ up' = up \cup {d}
  /\ UNCHANGED <<watch, job, taker, paper>>
\* A Device leaves. The document it took fails with it.
Leave(d) ==
  /\ watch = "open"
  /\ d \in up
  /\ up' = up \ {d}
  /\ job' = IF d \in taker /\ job \in {"taken", "stopped"} THEN "failed" ELSE job
  /\ UNCHANGED <<watch, taker, paper>>
\* One document is enough, since documents do not share state.
Print(p) ==
  /\ "print" \in Shown(p)
  /\ job \in Over
  /\ job' = "offered"
  /\ taker' = {}
  /\ paper' = 0
  /\ UNCHANGED <<watch, up>>
Take(d) ==
  /\ job = "offered"
  /\ d \in up
  /\ job' = "taken"
  /\ taker' = taker \cup {d}
  /\ UNCHANGED <<watch, up, paper>>
\* No path takes the document.
Refuse ==
  /\ job = "offered"
  /\ job' = "failed"
  /\ UNCHANGED <<watch, up, taker, paper>>
\* The printer waits for a person, prints, or gives up.
JobStep ==
  /\ job \in {"taken", "stopped"}
  /\ job' \in {"stopped", "done", "failed"}
  /\ job' # job
  /\ paper' = IF job' = "done" THEN paper + 1 ELSE paper
  /\ UNCHANGED <<watch, up, taker>>

Next ==
  \/ WatchOpen
  \/ WatchFail
  \/ Refuse
  \/ JobStep
  \/ \E d \in Devices : Return(d) \/ Leave(d) \/ Take(d)
  \/ \E p \in People : Retry(p) \/ Print(p)

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* One Device gets the document, and it prints at most once.
OneTaker == \A a, b \in taker : a = b
PrintsOnce == paper <= 1 /\ (job = "done" <=> paper = 1)
TypeOK ==
  /\ watch \in {"waiting", "open", "failed"}
  /\ up \subseteq Devices
  /\ job \in {"none", "offered", "taken", "stopped", "done", "failed"}
  /\ taker \subseteq Devices
====

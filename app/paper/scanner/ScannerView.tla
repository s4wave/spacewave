---- MODULE ScannerView ----
EXTENDS Naturals

\* What the Scanner viewer offers while a document grows page by page.
\*
\* A person places a page, scans it, and may scan a page again or remove it.
\* Pages live in the viewer until the PDF is saved, so no failure and no
\* Device that leaves may take a page with it. A page scanned again stays
\* until its replacement arrives.

CONSTANT MaxPages

People == {"person"}

Buttons == {"retry", "scan", "again", "stop", "remove", "save"}

VARIABLES
  watch,  \* the Scanner's watch: waiting, open or failed
  up,     \* a Device reaches the scanner
  pages,  \* how many pages the document has
  scan,   \* the running scan: none, next or again
  saving  \* the PDF is being written
vars == <<watch, up, pages, scan, saving>>

Shown(p) ==
  (IF watch = "failed" THEN {"retry"} ELSE {})
    \cup (IF watch = "open" /\ up /\ scan = "none" THEN {"scan"} ELSE {})
    \cup (IF watch = "open" /\ up /\ scan = "none" /\ pages > 0 THEN {"again"} ELSE {})
    \cup (IF scan # "none" THEN {"stop"} ELSE {})
    \cup (IF scan = "none" /\ pages > 0 THEN {"remove"} ELSE {})
    \cup (IF scan = "none" /\ pages > 0 /\ ~saving THEN {"save"} ELSE {})

Allowed(p, b) ==
  \/ b = "retry" /\ watch = "failed"
  \/ b = "scan" /\ up /\ scan = "none"
  \/ b = "again" /\ up /\ scan = "none" /\ pages > 0
  \/ b = "stop" /\ scan # "none"
  \/ b = "remove" /\ pages > 0 /\ scan = "none"
  \/ b = "save" /\ pages > 0 /\ ~saving

Hint(p) ==
  CASE watch = "waiting" -> "Loading the scanner"
    [] watch = "open" /\ ~up -> "Each Device says why it does not reach the scanner"
    [] OTHER -> ""

Init ==
  /\ watch = "waiting"
  /\ up = FALSE
  /\ pages = 0
  /\ scan = "none"
  /\ saving = FALSE

WatchOpen ==
  /\ watch = "waiting"
  /\ watch' = "open"
  /\ up' \in BOOLEAN
  /\ UNCHANGED <<pages, scan, saving>>
WatchFail ==
  /\ watch # "failed"
  /\ watch' = "failed"
  /\ up' = FALSE
  /\ scan' = "none"
  /\ UNCHANGED <<pages, saving>>
Retry(p) ==
  /\ "retry" \in Shown(p)
  /\ watch' = "waiting"
  /\ UNCHANGED <<up, pages, scan, saving>>
Return ==
  /\ watch = "open"
  /\ ~up
  /\ up' = TRUE
  /\ UNCHANGED <<watch, pages, scan, saving>>
\* The last path is lost, and the running scan with it.
Leave ==
  /\ up
  /\ up' = FALSE
  /\ scan' = "none"
  /\ UNCHANGED <<watch, pages, saving>>
Scan(p) ==
  /\ "scan" \in Shown(p)
  /\ pages < MaxPages
  /\ scan' = "next"
  /\ UNCHANGED <<watch, up, pages, saving>>
Again(p) ==
  /\ "again" \in Shown(p)
  /\ scan' = "again"
  /\ UNCHANGED <<watch, up, pages, saving>>
PageArrives ==
  /\ scan # "none"
  /\ pages' = IF scan = "next" THEN pages + 1 ELSE pages
  /\ scan' = "none"
  /\ UNCHANGED <<watch, up, saving>>
\* The scan fails, or the person stops it.
ScanEnds ==
  /\ scan # "none"
  /\ scan' = "none"
  /\ UNCHANGED <<watch, up, pages, saving>>
Remove(p) ==
  /\ "remove" \in Shown(p)
  /\ pages' = pages - 1
  /\ UNCHANGED <<watch, up, scan, saving>>
Save(p) ==
  /\ "save" \in Shown(p)
  /\ saving' = TRUE
  /\ UNCHANGED <<watch, up, pages, scan>>
SaveEnds ==
  /\ saving
  /\ saving' = FALSE
  /\ UNCHANGED <<watch, up, pages, scan>>

Next ==
  \/ WatchOpen
  \/ WatchFail
  \/ Return
  \/ Leave
  \/ PageArrives
  \/ ScanEnds
  \/ SaveEnds
  \/ \E p \in People : Retry(p) \/ Scan(p) \/ Again(p) \/ Remove(p) \/ Save(p)

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* Only the person's Remove takes a page.
PagesStay == [][pages' < pages => \E p \in People : Remove(p)]_vars
\* A document can be saved without the scanner.
SaveNeedsNoScanner == \A p \in People :
  pages > 0 /\ scan = "none" /\ ~saving => "save" \in Shown(p)
TypeOK ==
  /\ watch \in {"waiting", "open", "failed"}
  /\ up \in BOOLEAN
  /\ pages \in 0..MaxPages
  /\ scan \in {"none", "next", "again"}
  /\ saving \in BOOLEAN
Spec == Init /\ [][Next]_vars
====

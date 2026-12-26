---- MODULE QRScannerModal ----
EXTENDS Naturals
\* The QR scanner a linking step opens over itself. It asks for the camera as it
\* opens. The browser can refuse, or the device can have no camera, and the
\* step under the dialog also takes the code as text, so closing the dialog is
\* always a way on.

\* One person scans; the other device only shows its code.
People == {"scanner"}

Buttons == {"close"}

VARIABLES
  camera, \* starting, running, or failed: refused or missing
  dialog  \* open, closed by the person, or read: a code was accepted
vars == <<camera, dialog>>

TypeOK ==
  /\ camera \in {"starting", "running", "failed"}
  /\ dialog \in {"open", "closed", "read"}

Shown(p) == IF dialog = "open" THEN {"close"} ELSE {}

\* Closing works in every state of the camera.
Allowed(p, b) == dialog = "open"

\* A failed camera says so and names both ways on. Once the dialog is gone the
\* step under it takes over.
Hint(p) ==
  CASE dialog # "open" -> "the step under the dialog"
    [] camera = "failed" -> "allow the camera, or close and paste the code"
    [] OTHER -> "point the camera at the code"

Init == camera = "starting" /\ dialog = "open"

Start ==
  /\ dialog = "open" /\ camera = "starting"
  /\ camera' = "running"
  /\ UNCHANGED dialog

Fail ==
  /\ dialog = "open" /\ camera = "starting"
  /\ camera' = "failed"
  /\ UNCHANGED dialog

\* The camera reads a code the step accepts. Any other code changes nothing.
Read ==
  /\ dialog = "open" /\ camera = "running"
  /\ dialog' = "read"
  /\ UNCHANGED camera

Close ==
  /\ "close" \in Shown("scanner")
  /\ dialog' = "closed"
  /\ UNCHANGED camera

\* Once the dialog is gone it stays gone.
Rest == dialog # "open" /\ UNCHANGED vars

Next == Start \/ Fail \/ Read \/ Close \/ Rest

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* Only a running camera reads a code.
OnlyARunningCameraReads == dialog = "read" => camera = "running"
====

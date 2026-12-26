---- MODULE QRScannerModal ----
EXTENDS Naturals
\* The QR scanner a linking step opens over itself. It asks for the camera as it
\* opens. The browser can refuse, or the device can have no camera, and the
\* step under the dialog also takes the code as text, so closing the dialog is
\* always a way on.
\*
\* The camera outlives the dialog: it can still start, and still decode a frame,
\* until its stop lands. Such a late code must not reach the step, which would
\* link a device the person had turned away from.

\* One person scans; the other device only shows its code.
People == {"scanner"}

Buttons == {"close"}

VARIABLES
  camera, \* starting, running, stopped, or failed: refused or missing
  dialog, \* open, closed by the person, or read: a code was accepted
  taken   \* how many codes the step took
vars == <<camera, dialog, taken>>

TypeOK ==
  /\ camera \in {"starting", "running", "stopped", "failed"}
  /\ dialog \in {"open", "closed", "read"}
  /\ taken \in 0..2

Shown(p) == IF dialog = "open" THEN {"close"} ELSE {}

\* Closing works in every state of the camera.
Allowed(p, b) == dialog = "open"

\* A failed camera says so and names both ways on. Once the dialog is gone the
\* step under it takes over.
Hint(p) ==
  CASE dialog # "open" -> "the step under the dialog"
    [] camera = "failed" -> "allow the camera, or close and paste the code"
    [] OTHER -> "point the camera at the code"

Init == camera = "starting" /\ dialog = "open" /\ taken = 0

Start ==
  /\ dialog = "open" /\ camera = "starting"
  /\ camera' = "running"
  /\ UNCHANGED <<dialog, taken>>

Fail ==
  /\ dialog = "open" /\ camera = "starting"
  /\ camera' = "failed"
  /\ UNCHANGED <<dialog, taken>>

\* The camera reads a code the step accepts. Any other code changes nothing.
Read ==
  /\ dialog = "open" /\ camera = "running"
  /\ dialog' = "read" /\ taken' = taken + 1
  /\ UNCHANGED camera

Close ==
  /\ "close" \in Shown("scanner")
  /\ dialog' = "closed"
  /\ UNCHANGED <<camera, taken>>

\* The browser allows the camera, or refuses it, after the dialog is gone.
LateStart ==
  /\ dialog # "open" /\ camera = "starting"
  /\ camera' \in {"running", "failed"}
  /\ UNCHANGED <<dialog, taken>>

\* A camera still running decodes a code the step would accept. The dialog is
\* gone, so the step does not hear of it.
LateDecode ==
  /\ dialog # "open" /\ camera = "running" /\ taken < 2
  /\ taken' = taken
  /\ UNCHANGED <<camera, dialog>>

\* The stop that closing or accepting asked for lands.
Stop ==
  /\ dialog # "open" /\ camera = "running"
  /\ camera' = "stopped"
  /\ UNCHANGED <<dialog, taken>>

\* Once the dialog is gone it stays gone.
Rest == dialog # "open" /\ UNCHANGED vars

Next ==
  \/ Start \/ Fail \/ Read \/ Close
  \/ LateStart \/ LateDecode \/ Stop \/ Rest

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* Only a camera that ran reads a code.
OnlyARunningCameraReads == dialog = "read" => camera \in {"running", "stopped"}

\* The step takes one code when the dialog ends by reading it, and none when the
\* person closed it, however late the camera decodes.
OneCodeOrNone == taken = IF dialog = "read" THEN 1 ELSE 0
====

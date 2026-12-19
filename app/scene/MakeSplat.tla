---- MODULE MakeSplat ----
\* The Make a splat dialog a Drive or a Scene's splat picker opens on a
\* video or splat file. It lists the Space's Devices that can run the file:
\* a Forge Worker with a graphics card trains a video, and any Forge Worker
\* tiles a splat file. The file's kind is fixed while the dialog is open, so
\* the spec abstracts it into capable. It takes a name prefilled from the
\* file name, and Start applies one world op that stores the file, creates
\* the capture Flowgraph and starts its run. The op
\* refuses a taken name or a Device whose Worker is in no Cluster; the
\* dialog then shows the refusal and the person may change the choice and
\* press Start again. Once the op applies, the dialog approves the run's
\* process binding so this Session runs it; a failed approval retries the
\* approval alone, because the run exists. An approved run opens.

People == {"person"}

Buttons == {"retryDevices", "choose", "start", "retryApprove"}

VARIABLES
  devices, \* the Device list: loading, failed or ready
  capable, \* some listed Device can run the file
  picked,  \* the person chose a Device, kept while it cannot run the file
  chosen,  \* the picked Device is listed and can run the file
  named,   \* the name is one object key segment
  start    \* idle, applying, refused, approving, unapproved or started
vars == <<devices, capable, picked, chosen, named, start>>

Editable == start \in {"idle", "refused"}
Choosing == devices = "ready" /\ capable /\ Editable

Shown(p) ==
  (IF devices = "failed" THEN {"retryDevices"} ELSE {})
    \cup (IF Choosing THEN {"choose"} ELSE {})
    \cup (IF Choosing /\ chosen /\ named THEN {"start"} ELSE {})
    \cup (IF start = "unapproved" THEN {"retryApprove"} ELSE {})

\* The op runs only with a chosen capable Device and a valid name; the approval
\* retries only on a run that exists.
Allowed(p, b) ==
  \/ b = "retryDevices" /\ devices = "failed"
  \/ b = "choose" /\ devices = "ready" /\ capable /\ Editable
  \/ b = "start" /\ devices = "ready" /\ chosen /\ named /\ Editable
  \/ b = "retryApprove" /\ start = "unapproved"

Hint(p) ==
  CASE devices = "loading" -> "Looking for Devices that can run the file"
    [] devices = "ready" /\ ~capable -> "No Device here can run the file; add one with a Forge Worker"
    [] start = "applying" -> "Starting the run"
    [] start = "approving" -> "Approving the run"
    [] start = "started" -> "Opening the run"
    [] Editable /\ ~chosen -> "Choose a Device"
    [] Editable /\ ~named -> "Name the splat"
    [] OTHER -> ""

Init ==
  /\ devices = "loading"
  /\ capable = FALSE
  /\ picked = FALSE
  /\ chosen = FALSE
  /\ named \in BOOLEAN
  /\ start = "idle"

\* The list reads or fails, and a Device can gain or lose its Worker or card,
\* until Start; from then on the dialog shows the start alone. A picked Device
\* that can run the file again is chosen again, as the dialog derives it.
DevicesStep ==
  /\ Editable
  /\ devices \in {"loading", "ready"}
  /\ devices' \in {"ready", "failed"}
  /\ capable' \in BOOLEAN
  /\ chosen' = (picked /\ capable' /\ devices' = "ready")
  /\ UNCHANGED <<picked, named, start>>
RetryDevices(p) ==
  /\ "retryDevices" \in Shown(p)
  /\ devices' = "loading"
  /\ UNCHANGED <<capable, picked, chosen, named, start>>
Choose(p) ==
  /\ "choose" \in Shown(p)
  /\ picked' = TRUE
  /\ chosen' = TRUE
  /\ UNCHANGED <<devices, capable, named, start>>
Rename ==
  /\ Editable
  /\ named' \in BOOLEAN
  /\ UNCHANGED <<devices, capable, picked, chosen, start>>
Start(p) ==
  /\ "start" \in Shown(p)
  /\ start' = "applying"
  /\ UNCHANGED <<devices, capable, picked, chosen, named>>
\* The op applies or is refused, and the approval lands or fails.
Apply ==
  /\ start = "applying"
  /\ start' \in {"approving", "refused"}
  /\ UNCHANGED <<devices, capable, picked, chosen, named>>
Approve ==
  /\ start = "approving"
  /\ start' \in {"started", "unapproved"}
  /\ UNCHANGED <<devices, capable, picked, chosen, named>>
RetryApprove(p) ==
  /\ "retryApprove" \in Shown(p)
  /\ start' = "approving"
  /\ UNCHANGED <<devices, capable, picked, chosen, named>>

\* The run opens in place of the dialog, which draws nothing more.
Opened ==
  /\ start = "started"
  /\ UNCHANGED vars

Next ==
  \/ DevicesStep
  \/ Opened
  \/ Rename
  \/ Apply
  \/ Approve
  \/ \E p \in People :
       RetryDevices(p) \/ Choose(p) \/ Start(p) \/ RetryApprove(p)

Spec == Init /\ [][Next]_vars

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* Once the op applied, Start never shows again: a second press would be
\* refused as a taken name while the first run waits for approval.
StartOnlyBeforeApply == \A p \in People :
  "start" \in Shown(p) => start \in {"idle", "refused"}
\* A chosen Device can always run the file.
ChosenIsCapable == chosen => capable /\ devices = "ready"
TypeOK ==
  /\ devices \in {"loading", "failed", "ready"}
  /\ capable \in BOOLEAN
  /\ picked \in BOOLEAN
  /\ chosen \in BOOLEAN
  /\ named \in BOOLEAN
  /\ start \in {"idle", "applying", "refused", "approving", "unapproved", "started"}
====

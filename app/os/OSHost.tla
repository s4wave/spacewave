---- MODULE OSHost ----
\* The OS host picker of an OS Config: which Linux Device resolves its
\* drafts, reads its catalogs and sources and runs its builds.
\*
\* A person chooses the host once per OS Config; the choice is remembered
\* and never changes on its own. A host that goes offline or leaves the
\* Space stays chosen and the picker says so; nothing falls back to another
\* Device or to the Space this client mounted. The editor reaches the chosen
\* host directly when it is this client's own Device, and through the
\* Device's OS services access otherwise, which the host may refuse. A
\* request (a draft to resolve or save, a build press) goes only to the
\* chosen host while it is linked; a host change or a lost link aborts it.
\* OSHost.mutants.json lists the refuted designs and the rule each breaks.

EXTENDS Naturals

People == {"writer", "reader"}
Buttons == {"choose", "retry"}
Devices == {"a", "b"}
None == "none"

\* Local is this client's own Device, or None when it is not in the Space.
CONSTANT Local
ASSUME Local \in Devices \cup {None}

\* list: the read of the Space's Devices. up: each Device's state, ready
\* (online and offering OS services), offline, or gone from the Space.
\* chosen: the remembered host. link: the editor's link to it. sent: the
\* host holding a request in flight, or None.
VARIABLES list, up, chosen, link, sent
vars == <<list, up, chosen, link, sent>>

Ready(d) == list = "loaded" /\ up[d] = "ready"
Others == {d \in Devices : d # chosen /\ Ready(d)}

\* The presses on screen, derived from the state alone. Anyone may choose
\* the host: a reader reads catalogs and runs through it too.
Shown(p) ==
  (IF Others # {} THEN {"choose"} ELSE {})
  \cup (IF link = "refused" \/ list = "failed" THEN {"retry"} ELSE {})

\* What the picker accepts.
Allowed(p, b) ==
  CASE b = "choose" -> Others # {}
    [] b = "retry" -> link = "refused" \/ list = "failed"
    [] OTHER -> FALSE

\* What the picker says, which it always shows beside its presses.
Hint(p) ==
  CASE list = "reading" -> "Reading Devices"
    [] list = "failed" -> "Could not read Devices"
    [] chosen = None /\ Others = {} -> "No OS host"
    [] chosen = None -> "Choose a host"
    [] up[chosen] = "gone" -> "Host removed"
    [] up[chosen] = "offline" -> "Host unavailable"
    [] link = "connecting" -> "Connecting"
    [] link = "refused" -> "Host refused"
    [] link = "idle" -> "Connecting"
    [] OTHER -> "Connected"

Init ==
  /\ list = "reading"
  /\ up \in [Devices -> {"ready", "offline", "gone"}]
  \* A remembered choice may name any Device, even one gone since.
  /\ chosen \in Devices \cup {None}
  /\ link = "idle" /\ sent = None

\* The Device list answers or fails; Retry reads it again.
Read ==
  /\ list = "reading" /\ list' \in {"loaded", "failed"}
  /\ UNCHANGED <<up, chosen, link, sent>>

\* A person chooses another ready host. Requests to the old one abort and
\* its link is released.
Choose ==
  /\ "choose" \in Shown("writer")
  /\ \E d \in Others : chosen' = d
  /\ link' = "idle" /\ sent' = None
  /\ UNCHANGED <<list, up>>

Retry ==
  /\ "retry" \in Shown("writer")
  /\ IF list = "failed"
       THEN list' = "reading" /\ UNCHANGED link
       ELSE link' = "connecting" /\ UNCHANGED list
  /\ UNCHANGED <<up, chosen, sent>>

\* The editor links a chosen ready host: its own Device at once, another
\* through the Device's OS services access.
Connect ==
  /\ chosen # None /\ Ready(chosen) /\ link = "idle"
  /\ link' = IF chosen = Local THEN "linked" ELSE "connecting"
  /\ UNCHANGED <<list, up, chosen, sent>>

\* The host answers the access: linked, or refused with a reason.
ConnectAnswer ==
  /\ link = "connecting" /\ Ready(chosen)
  /\ link' \in {"linked", "refused"}
  /\ UNCHANGED <<list, up, chosen, sent>>

\* A Device changes state. A chosen host that stops being ready drops its
\* link and aborts its request, and stays chosen.
Avail ==
  /\ list = "loaded"
  /\ \E d \in Devices, s \in {"ready", "offline", "gone"} :
       /\ up[d] # s /\ up' = [up EXCEPT ![d] = s]
       /\ IF d = chosen /\ s # "ready"
            THEN link' = "idle" /\ sent' = None
            ELSE UNCHANGED <<link, sent>>
  /\ UNCHANGED <<list, chosen>>

\* The linked host's link drops, such as the transport closing; the editor
\* links again.
LinkLost ==
  /\ link = "linked" /\ link' = "idle" /\ sent' = None
  /\ UNCHANGED <<list, up, chosen>>

\* The editor sends a request, and its answer returns.
Send ==
  /\ link = "linked" /\ sent = None /\ sent' = chosen
  /\ UNCHANGED <<list, up, chosen, link>>

Answer ==
  /\ sent # None /\ sent' = None
  /\ UNCHANGED <<list, up, chosen, link>>

Next ==
  \/ Read \/ Choose \/ Retry \/ Connect \/ ConnectAnswer
  \/ Avail \/ LinkLost \/ Send \/ Answer

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

TypeOK ==
  /\ list \in {"reading", "loaded", "failed"}
  /\ up \in [Devices -> {"ready", "offline", "gone"}]
  /\ chosen \in Devices \cup {None}
  /\ link \in {"idle", "connecting", "linked", "refused"}
  /\ sent \in Devices \cup {None}

\* A request goes only to the chosen host, over a live link.
SentOnlyToChosen == sent # None => sent = chosen /\ link = "linked"
\* Only a chosen ready host is linked or asked.
LinkOnlyChosenReady ==
  link \in {"connecting", "linked"} => chosen # None /\ Ready(chosen)
\* This client's own Device needs no access, so it is never refused.
LocalNeverRefused == chosen = Local => link \notin {"connecting", "refused"}
\* The choice changes only by a person's press: no silent fallback.
NoSilentFallback == [][chosen' # chosen => Choose]_vars
====

---- MODULE RuntimeOwnership ----
\* Models Spacewave desktop, standing daemon, and local read-only s4db readers.
\* Compares the recommended shared-daemon design ("shared_daemon", Options B/D)
\* against the current mute-switch handoff/reclaim design ("legacy_handoff").

EXTENDS Naturals

CONSTANT Design

VARIABLES daemon, desktop, writers, readers, bannerShown, statusAccurate
vars == <<daemon, desktop, writers, readers, bannerShown, statusAccurate>>

Init ==
  /\ daemon = "stopped"
  /\ desktop = "closed"
  /\ writers = 0
  /\ readers = 0
  /\ bannerShown = FALSE
  /\ statusAccurate = TRUE

\* --- Shared-daemon design (Options B and D) ---

StartDaemon ==
  /\ Design = "shared_daemon"
  /\ daemon = "stopped"
  /\ daemon' = "running"
  /\ writers' = 1
  /\ desktop' = IF desktop = "reconnecting" THEN "attached" ELSE desktop
  /\ statusAccurate' = TRUE
  /\ UNCHANGED <<readers, bannerShown>>

OpenDesktop ==
  /\ Design = "shared_daemon"
  /\ desktop = "closed"
  /\ daemon' = "running"
  /\ writers' = 1
  /\ desktop' = "attached"
  /\ statusAccurate' = TRUE
  /\ UNCHANGED <<readers, bannerShown>>

CloseDesktop ==
  /\ Design = "shared_daemon"
  /\ desktop \in {"attached", "reconnecting"}
  /\ desktop' = "closed"
  /\ UNCHANGED <<daemon, writers, readers, bannerShown, statusAccurate>>

StopOrRestartDaemon ==
  /\ Design = "shared_daemon"
  /\ daemon = "running"
  /\ daemon' = "stopped"
  /\ writers' = 0
  /\ desktop' = IF desktop = "attached" THEN "reconnecting" ELSE desktop
  /\ statusAccurate' = TRUE
  /\ UNCHANGED <<readers, bannerShown>>

OpenLocalReader ==
  /\ Design = "shared_daemon"
  /\ readers < 2
  /\ readers' = readers + 1
  /\ UNCHANGED <<daemon, desktop, writers, bannerShown, statusAccurate>>

CloseLocalReader ==
  /\ Design = "shared_daemon"
  /\ readers > 0
  /\ readers' = readers - 1
  /\ UNCHANGED <<daemon, desktop, writers, bannerShown, statusAccurate>>

\* --- Legacy handoff/reclaim design (current repos/spacewave@3e2e0ef6e7) ---

LegacyStartServe ==
  /\ Design = "legacy_handoff"
  /\ daemon = "stopped"
  /\ daemon' = "running"
  /\ writers' = 1
  /\ bannerShown' = TRUE        \* compose_native.go:145 BeginHandoff("spacewave CLI", "")
  /\ statusAccurate' = FALSE    \* serve.go never updates StatusBroker
  /\ UNCHANGED <<desktop, readers>>

LegacyAttachDesktop ==
  /\ Design = "legacy_handoff"
  /\ daemon = "running"
  /\ desktop = "closed"
  /\ desktop' = "handed_off"
  /\ UNCHANGED <<daemon, writers, readers, bannerShown, statusAccurate>>

LegacyClickReclaim ==
  /\ Design = "legacy_handoff"
  /\ daemon = "running"
  /\ desktop = "handed_off"
  /\ daemon' = "crashed"        \* resource/listener wakes -> SocketInUseError -> fatal
  /\ writers' = 0
  /\ bannerShown' = FALSE
  /\ UNCHANGED <<desktop, readers, statusAccurate>>

LegacyStopped ==
  /\ Design = "legacy_handoff"
  /\ daemon = "crashed"
  /\ UNCHANGED vars

Next ==
  \/ StartDaemon
  \/ OpenDesktop
  \/ CloseDesktop
  \/ StopOrRestartDaemon
  \/ OpenLocalReader
  \/ CloseLocalReader
  \/ LegacyStartServe
  \/ LegacyAttachDesktop
  \/ LegacyClickReclaim
  \/ LegacyStopped

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ daemon \in {"stopped", "running", "crashed"}
  /\ desktop \in {"closed", "attached", "reconnecting", "handed_off"}
  /\ writers \in 0..2
  /\ readers \in 0..2
  /\ bannerShown \in BOOLEAN
  /\ statusAccurate \in BOOLEAN

\* Reader invariants:
SingleWriter == writers <= 1
NoDisabledBannerWhenDaemonLive == (daemon = "running" /\ desktop # "closed") => ~bannerShown
NoDaemonCrashOnUserAction == daemon # "crashed"
ListenerStatusAccurate == daemon = "running" => statusAccurate
ReadersNeverCreateSecondWriter == readers > 0 => writers <= 1
====

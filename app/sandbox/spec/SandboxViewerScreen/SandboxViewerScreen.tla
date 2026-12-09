---- MODULE SandboxViewerScreen ----
\* Models the spacewave/sandbox ObjectViewer screen states and visible controls
\* (dormant card, waiting for Device/capacity, booting, running live FrameView,
\* human keyboard/mouse takeover, snapshotting, ABI mismatch prompt, and crash
\* inspection) under controls-from-contract.
\*
\* Leaves out multi-sandbox host admission contention (modeled in
\* SandboxRuntimeJourney.tla).
EXTENDS Naturals

VARIABLES phase, hasCheckpoint, humanInput, hasCrashArtifacts
vars == <<phase, hasCheckpoint, humanInput, hasCrashArtifacts>>

Phases == {
  "dormant",
  "waiting_device",
  "booting",
  "running_watch",
  "running_control",
  "snapshotting",
  "abi_mismatch",
  "failed"
}

Actions == {
  "boot",
  "restore",
  "cancel",
  "stop",
  "take_control",
  "release_control",
  "snapshot",
  "cold_boot_disk"
}

ShownActions ==
  CASE phase = "dormant" ->
         IF hasCheckpoint THEN {"boot", "restore"} ELSE {"boot"}
    [] phase = "waiting_device" -> {"cancel"}
    [] phase = "booting" -> {"stop"}
    [] phase = "running_watch" ->
         IF hasCheckpoint THEN {"take_control", "snapshot", "restore", "stop"} ELSE {"take_control", "snapshot", "stop"}
    [] phase = "running_control" ->
         IF hasCheckpoint THEN {"release_control", "snapshot", "restore", "stop"} ELSE {"release_control", "snapshot", "stop"}
    [] phase = "snapshotting" -> {"stop"}
    [] phase = "abi_mismatch" -> {"cold_boot_disk", "cancel"}
    [] phase = "failed" ->
         IF hasCheckpoint THEN {"boot", "restore"} ELSE {"boot"}

AllowedActions ==
  CASE phase = "dormant" ->
         IF hasCheckpoint THEN {"boot", "restore"} ELSE {"boot"}
    [] phase = "waiting_device" -> {"cancel"}
    [] phase = "booting" -> {"stop"}
    [] phase = "running_watch" ->
         IF hasCheckpoint THEN {"take_control", "snapshot", "restore", "stop"} ELSE {"take_control", "snapshot", "stop"}
    [] phase = "running_control" ->
         IF hasCheckpoint THEN {"release_control", "snapshot", "restore", "stop"} ELSE {"release_control", "snapshot", "stop"}
    [] phase = "snapshotting" -> {"stop"}
    [] phase = "abi_mismatch" -> {"cold_boot_disk", "cancel"}
    [] phase = "failed" ->
         IF hasCheckpoint THEN {"boot", "restore"} ELSE {"boot"}

Init ==
  /\ phase = "dormant"
  /\ hasCheckpoint = FALSE
  /\ humanInput = FALSE
  /\ hasCrashArtifacts = FALSE

ClickBootWait ==
  /\ "boot" \in ShownActions
  /\ phase' = "waiting_device"
  /\ humanInput' = FALSE
  /\ UNCHANGED <<hasCheckpoint, hasCrashArtifacts>>

ClickBootDirect ==
  /\ "boot" \in ShownActions
  /\ phase' = "booting"
  /\ humanInput' = FALSE
  /\ UNCHANGED <<hasCheckpoint, hasCrashArtifacts>>

DeviceReadyBoot ==
  /\ phase = "waiting_device"
  /\ phase' = "booting"
  /\ UNCHANGED <<hasCheckpoint, humanInput, hasCrashArtifacts>>

ClickCancel ==
  /\ "cancel" \in ShownActions
  /\ phase' = "dormant"
  /\ humanInput' = FALSE
  /\ UNCHANGED <<hasCheckpoint, hasCrashArtifacts>>

GuestReady ==
  /\ phase = "booting"
  /\ phase' = "running_watch"
  /\ humanInput' = FALSE
  /\ UNCHANGED <<hasCheckpoint, hasCrashArtifacts>>

GuestCrash ==
  /\ phase \in {"booting", "running_watch", "running_control"}
  /\ phase' = "failed"
  /\ humanInput' = FALSE
  /\ hasCrashArtifacts' = TRUE
  /\ UNCHANGED <<hasCheckpoint>>

ClickTakeControl ==
  /\ "take_control" \in ShownActions
  /\ phase' = "running_control"
  /\ humanInput' = TRUE
  /\ UNCHANGED <<hasCheckpoint, hasCrashArtifacts>>

ClickReleaseControl ==
  /\ "release_control" \in ShownActions
  /\ phase' = "running_watch"
  /\ humanInput' = FALSE
  /\ UNCHANGED <<hasCheckpoint, hasCrashArtifacts>>

ClickSnapshot ==
  /\ "snapshot" \in ShownActions
  /\ ~hasCheckpoint
  /\ phase' = "snapshotting"
  /\ humanInput' = FALSE
  /\ UNCHANGED <<hasCheckpoint, hasCrashArtifacts>>

SnapshotDone ==
  /\ phase = "snapshotting"
  /\ phase' = "running_watch"
  /\ hasCheckpoint' = TRUE
  /\ humanInput' = FALSE
  /\ UNCHANGED <<hasCrashArtifacts>>

ClickStop ==
  /\ "stop" \in ShownActions
  /\ phase' = "dormant"
  /\ humanInput' = FALSE
  /\ UNCHANGED <<hasCheckpoint, hasCrashArtifacts>>

ClickRestoreMatch ==
  /\ "restore" \in ShownActions
  /\ hasCheckpoint
  /\ phase' = "booting"
  /\ humanInput' = FALSE
  /\ UNCHANGED <<hasCheckpoint, hasCrashArtifacts>>

ClickRestoreMismatch ==
  /\ "restore" \in ShownActions
  /\ hasCheckpoint
  /\ phase' = "abi_mismatch"
  /\ humanInput' = FALSE
  /\ UNCHANGED <<hasCheckpoint, hasCrashArtifacts>>

ClickColdBootDisk ==
  /\ "cold_boot_disk" \in ShownActions
  /\ hasCheckpoint
  /\ phase' = "booting"
  /\ humanInput' = FALSE
  /\ UNCHANGED <<hasCheckpoint, hasCrashArtifacts>>

Done ==
  /\ phase \in {"dormant", "failed"}
  /\ ~humanInput
  /\ UNCHANGED vars

Next ==
  \/ ClickBootWait
  \/ ClickBootDirect
  \/ DeviceReadyBoot
  \/ ClickCancel
  \/ GuestReady
  \/ GuestCrash
  \/ ClickTakeControl
  \/ ClickReleaseControl
  \/ ClickSnapshot
  \/ SnapshotDone
  \/ ClickStop
  \/ ClickRestoreMatch
  \/ ClickRestoreMismatch
  \/ ClickColdBootDisk
  \/ Done

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ phase \in Phases
  /\ hasCheckpoint \in BOOLEAN
  /\ humanInput \in BOOLEAN
  /\ hasCrashArtifacts \in BOOLEAN

EveryShownActionWorks == ShownActions \subseteq AllowedActions
ControlOnlyWhenRunning == humanInput => (phase = "running_control")
NoBootWhileActive == (phase \in {"booting", "running_watch", "running_control", "snapshotting"}) => ("boot" \notin ShownActions)
CrashViewKeepsArtifacts == (phase = "failed") => hasCrashArtifacts
====

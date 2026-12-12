---- MODULE SandboxViewerScreen ----
\* Models the spacewave/sandbox ObjectViewer screen states and visible controls
\* (dormant card, waiting for Device/capacity, booting, running live FrameView,
\* human keyboard/mouse takeover, saving a checkpoint, ABI mismatch prompt, and
\* crash inspection) under controls-from-contract.
\*
\* hasDisplay is fixed per sandbox: its spec asks for a graphical display
\* (capabilities.gui_wayland) or a display object is linked. Without one the
\* viewer has no Screen view and nothing to take control of, so it opens on
\* Terminal. checkpoints counts the sandbox's checkpoints and active is the one
\* the sandbox resumes from (0 = none); Restore names any one of them, as
\* SetSandboxStateOp.checkpoint_key does.
\*
\* Leaves out multi-sandbox host admission contention (modeled in
\* SandboxRuntimeJourney.tla).
EXTENDS Naturals

CONSTANT MaxCheckpoints

VARIABLES phase, hasDisplay, onScreen, checkpoints, active, humanInput, hasCrashArtifacts
vars == <<phase, hasDisplay, onScreen, checkpoints, active, humanInput, hasCrashArtifacts>>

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

hasCheckpoint == checkpoints > 0

\* Restore when a checkpoint exists; Take control when there is a screen.
Running(extra) ==
  extra \cup (IF hasCheckpoint THEN {"snapshot", "restore", "stop"} ELSE {"snapshot", "stop"})

ShownActions ==
  CASE phase = "dormant" ->
         IF hasCheckpoint THEN {"boot", "restore"} ELSE {"boot"}
    [] phase = "waiting_device" -> {"cancel"}
    [] phase = "booting" -> {"stop"}
    [] phase = "running_watch" ->
         Running(IF hasDisplay THEN {"take_control"} ELSE {})
    [] phase = "running_control" -> Running({"release_control"})
    [] phase = "snapshotting" -> {"stop"}
    [] phase = "abi_mismatch" -> {"cold_boot_disk", "cancel"}
    [] phase = "failed" ->
         IF hasCheckpoint THEN {"boot", "restore"} ELSE {"boot"}

\* AllowedActions is what works: control needs a screen to send input to.
AllowedActions ==
  CASE phase = "dormant" ->
         IF hasCheckpoint THEN {"boot", "restore"} ELSE {"boot"}
    [] phase = "waiting_device" -> {"cancel"}
    [] phase = "booting" -> {"stop"}
    [] phase = "running_watch" ->
         Running(IF hasDisplay THEN {"take_control"} ELSE {})
    [] phase = "running_control" -> Running({"release_control"})
    [] phase = "snapshotting" -> {"stop"}
    [] phase = "abi_mismatch" -> {"cold_boot_disk", "cancel"}
    [] phase = "failed" ->
         IF hasCheckpoint THEN {"boot", "restore"} ELSE {"boot"}

Init ==
  /\ phase = "dormant"
  /\ hasDisplay \in BOOLEAN
  /\ onScreen = hasDisplay
  /\ checkpoints \in 0..1
  /\ active = checkpoints
  /\ humanInput = FALSE
  /\ hasCrashArtifacts = FALSE

Fixed == UNCHANGED <<hasDisplay, checkpoints, active>>

ClickBootWait ==
  /\ "boot" \in ShownActions
  /\ phase' = "waiting_device"
  /\ humanInput' = FALSE
  /\ Fixed /\ UNCHANGED <<onScreen, hasCrashArtifacts>>

ClickBootDirect ==
  /\ "boot" \in ShownActions
  /\ phase' = "booting"
  /\ humanInput' = FALSE
  /\ Fixed /\ UNCHANGED <<onScreen, hasCrashArtifacts>>

DeviceReadyBoot ==
  /\ phase = "waiting_device"
  /\ phase' = "booting"
  /\ Fixed /\ UNCHANGED <<onScreen, humanInput, hasCrashArtifacts>>

ClickCancel ==
  /\ "cancel" \in ShownActions
  /\ phase' = "dormant"
  /\ humanInput' = FALSE
  /\ Fixed /\ UNCHANGED <<onScreen, hasCrashArtifacts>>

GuestReady ==
  /\ phase = "booting"
  /\ phase' = "running_watch"
  /\ humanInput' = FALSE
  /\ Fixed /\ UNCHANGED <<onScreen, hasCrashArtifacts>>

GuestCrash ==
  /\ phase \in {"booting", "running_watch", "running_control"}
  /\ phase' = "failed"
  /\ humanInput' = FALSE
  /\ hasCrashArtifacts' = TRUE
  /\ Fixed /\ UNCHANGED <<onScreen>>

ClickTakeControl ==
  /\ "take_control" \in ShownActions
  /\ phase' = "running_control"
  /\ humanInput' = TRUE
  /\ onScreen' = TRUE
  /\ Fixed /\ UNCHANGED <<hasCrashArtifacts>>

ClickReleaseControl ==
  /\ "release_control" \in ShownActions
  /\ phase' = "running_watch"
  /\ humanInput' = FALSE
  /\ Fixed /\ UNCHANGED <<onScreen, hasCrashArtifacts>>

\* Choosing another view releases control; the Screen view exists only with a
\* display.
SelectScreen ==
  /\ phase \in {"running_watch", "running_control"}
  /\ hasDisplay
  /\ ~onScreen
  /\ onScreen' = TRUE
  /\ Fixed /\ UNCHANGED <<phase, humanInput, hasCrashArtifacts>>

SelectOtherView ==
  /\ phase \in {"running_watch", "running_control"}
  /\ onScreen
  /\ onScreen' = FALSE
  /\ phase' = "running_watch"
  /\ humanInput' = FALSE
  /\ Fixed /\ UNCHANGED <<hasCrashArtifacts>>

\* checkpoints < MaxCheckpoints bounds the model; the screen offers Save
\* checkpoint at any count.
ClickSnapshot ==
  /\ "snapshot" \in ShownActions
  /\ checkpoints < MaxCheckpoints
  /\ phase' = "snapshotting"
  /\ humanInput' = FALSE
  /\ Fixed /\ UNCHANGED <<onScreen, hasCrashArtifacts>>

SnapshotDone ==
  /\ phase = "snapshotting"
  /\ phase' = "running_watch"
  /\ checkpoints' = checkpoints + 1
  /\ active' = checkpoints + 1
  /\ humanInput' = FALSE
  /\ UNCHANGED <<hasDisplay, onScreen, hasCrashArtifacts>>

ClickStop ==
  /\ "stop" \in ShownActions
  /\ phase' = "dormant"
  /\ humanInput' = FALSE
  /\ Fixed /\ UNCHANGED <<onScreen, hasCrashArtifacts>>

ClickRestoreMatch(c) ==
  /\ "restore" \in ShownActions
  /\ phase' = "booting"
  /\ active' = c
  /\ humanInput' = FALSE
  /\ UNCHANGED <<hasDisplay, onScreen, checkpoints, hasCrashArtifacts>>

ClickRestoreMismatch(c) ==
  /\ "restore" \in ShownActions
  /\ phase' = "abi_mismatch"
  /\ active' = c
  /\ humanInput' = FALSE
  /\ UNCHANGED <<hasDisplay, onScreen, checkpoints, hasCrashArtifacts>>

ClickColdBootDisk ==
  /\ "cold_boot_disk" \in ShownActions
  /\ hasCheckpoint
  /\ phase' = "booting"
  /\ humanInput' = FALSE
  /\ Fixed /\ UNCHANGED <<onScreen, hasCrashArtifacts>>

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
  \/ SelectScreen
  \/ SelectOtherView
  \/ ClickSnapshot
  \/ SnapshotDone
  \/ ClickStop
  \/ \E c \in 1..checkpoints : ClickRestoreMatch(c)
  \/ \E c \in 1..checkpoints : ClickRestoreMismatch(c)
  \/ ClickColdBootDisk
  \/ Done

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ phase \in Phases
  /\ hasDisplay \in BOOLEAN
  /\ onScreen \in BOOLEAN
  /\ checkpoints \in 0..MaxCheckpoints
  /\ active \in 0..MaxCheckpoints
  /\ humanInput \in BOOLEAN
  /\ hasCrashArtifacts \in BOOLEAN

EveryShownActionWorks == ShownActions \subseteq AllowedActions
ControlOnlyWhenRunning == humanInput => (phase = "running_control")
ControlOnlyOnScreen == humanInput => (onScreen /\ hasDisplay)
NoScreenWithoutDisplay == onScreen => hasDisplay
RestoreNamesAKnownCheckpoint == active <= checkpoints /\ (hasCheckpoint => active >= 1)
NoBootWhileActive == (phase \in {"booting", "running_watch", "running_control", "snapshotting"}) => ("boot" \notin ShownActions)
CrashViewKeepsArtifacts == (phase = "failed") => hasCrashArtifacts
====

---- MODULE BuildRunRecord ----
\* The build run viewer: one persisted BuildRunRecord, opened from the run
\* Space that holds it at os/build/run/<run_id>.
\*
\* The run Space holds the record and nothing else a person can change. The
\* OS build service of the OS Config's Space (the parent Space the record
\* names) owns the run's phase, whether its outputs are verified, and the
\* only presses it accepts here: cancel, from a writer of that Space, and the
\* verified file list. Plan, start and copying images stay in the OS Editor
\* of the parent Space, so this screen offers none of them. A record that
\* fails its checks, or one this person cannot reach the parent Space for,
\* shows its facts and no press. A canceled record reads Canceled whatever
\* the service reports, and Succeeded shows only from the service's
\* verified outputs, never from the record.
\* BuildRunRecord.mutants.json lists the refuted designs and the rule each
\* breaks.

EXTENDS Naturals

\* writer and reader hold that role in the parent Space; stranger cannot
\* mount it, such as an owner of the run Space who left the parent Space.
People == {"writer", "reader", "stranger"}
Buttons == {"cancel", "files", "reconnect"}

Records == {"loading", "ok", "canceled", "missing", "foreign"}
Parents == {"pending", "up", "down"}
Runs == {"unknown", "planned", "running", "verifying", "succeeded", "failed",
         "canceled", "denied", "lost", "stale"}

\* rec: the record read from the run Space; foreign fails its key, Space or
\* parent check. parent: the mount of the parent Space and its build
\* service. run: the phase the service reports, unknown before its first
\* snapshot. verified: the service verified the run's outputs. watch: the
\* run's watch, lost once it stopped reconnecting. req: the cancel press in
\* flight. files: the read of the verified file list.
VARIABLES rec, parent, run, verified, watch, req, files
vars == <<rec, parent, run, verified, watch, req, files>>

Ended == run \in {"succeeded", "failed", "canceled", "denied", "lost", "stale"}
Shows == rec \in {"ok", "canceled"}
\* Up is a parent Space this person reaches with its build service.
Up(p) == parent = "up" /\ p # "stranger" /\ Shows

\* Phase is what the person reads, as recordPhase in build-run-record.ts.
Phase(p) ==
  CASE ~Shows -> "none"
    [] rec = "canceled" -> "canceled"
    [] parent = "pending" -> "connecting"
    [] ~Up(p) -> "unreachable"
    [] req = "cancel" -> "canceling"
    [] run = "unknown" -> IF watch = "lost" THEN "unreachable" ELSE "connecting"
    [] run = "succeeded" -> IF verified THEN "succeeded" ELSE "verifying"
    [] OTHER -> run

\* The presses on screen, derived from the state alone.
Shown(p) ==
  (IF Up(p) /\ p = "writer" /\ rec = "ok" /\ req = "none"
      /\ run \in {"running", "verifying"} THEN {"cancel"} ELSE {})
  \cup (IF Up(p) /\ Phase(p) = "succeeded" /\ files # "reading"
      THEN {"files"} ELSE {})
  \cup (IF Up(p) /\ watch = "lost" THEN {"reconnect"} ELSE {})

\* What the parent Space's build service accepts.
Allowed(p, b) ==
  CASE b = "cancel" -> Up(p) /\ p = "writer" /\ run \in {"running", "verifying"}
    [] b = "files" -> Up(p) /\ run = "succeeded" /\ verified
    [] b = "reconnect" -> Up(p)
    [] OTHER -> FALSE

\* What the viewer says while a press is missing.
Hint(p) ==
  CASE rec = "loading" -> "Reading the run record"
    [] rec = "missing" -> "No run record here"
    [] rec = "foreign" -> "The run record does not match this Space"
    [] parent = "pending" -> "Reaching the OS Config's Space"
    [] ~Up(p) -> "Open the OS Config's Space to follow this build"
    [] Phase(p) = "canceling" -> "Canceling build"
    [] Phase(p) = "connecting" -> "Reading build"
    [] Phase(p) = "running" -> "Building"
    [] Phase(p) = "verifying" -> "Verifying outputs"
    [] files = "reading" -> "Reading files"
    [] OTHER -> "Plan and start builds in the OS Editor"

Press(b) == \E p \in People : b \in Shown(p)

Init ==
  /\ rec = "loading" /\ parent = "pending" /\ run = "unknown"
  /\ verified = FALSE /\ watch = "up" /\ req = "none" /\ files = "none"

\* The record reads once; a record that fails its checks stays refused.
ReadRecord ==
  /\ rec = "loading" /\ rec' \in Records \ {"loading"}
  /\ UNCHANGED <<parent, run, verified, watch, req, files>>

\* Another writer cancels the run, and the service records it.
RecordCanceled ==
  /\ rec = "ok" /\ rec' = "canceled"
  /\ UNCHANGED <<parent, run, verified, watch, req, files>>

\* The viewer mounts the parent Space the record names, or cannot.
Mount ==
  /\ Shows /\ parent = "pending" /\ parent' \in {"up", "down"}
  /\ UNCHANGED <<rec, run, verified, watch, req, files>>

\* The parent Space goes away, such as across a daemon restart: each press
\* in flight fails, and the watch stops with it.
ParentGone ==
  /\ parent = "up" /\ parent' = "down" /\ req' = "none"
  /\ files' = IF files = "reading" THEN "failed" ELSE files
  /\ UNCHANGED <<rec, run, verified, watch>>

ParentBack ==
  /\ Shows /\ parent = "down" /\ parent' = "up"
  /\ UNCHANGED <<rec, run, verified, watch, req, files>>

\* The watch reports the service's phase. Its first snapshot may hold any
\* phase, since the run may have moved on while nobody watched; the
\* service is free here, so the viewer's own rules carry the invariants.
Watch ==
  /\ parent = "up" /\ watch = "up" /\ Shows
  /\ \/ run = "unknown" /\ run' \in Runs \ {"unknown"} /\ verified' \in BOOLEAN
     \/ run = "planned" /\ run' \in {"running", "stale"} /\ verified' = FALSE
     \/ run = "running" /\ verified' = FALSE
        /\ run' \in {"verifying", "failed", "canceled", "denied", "lost"}
     \/ run = "verifying" /\ run' \in {"succeeded", "failed", "canceled"}
        /\ verified' \in BOOLEAN
     \/ run = "succeeded" /\ ~verified /\ run' = run /\ verified' = TRUE
  /\ UNCHANGED <<rec, parent, watch, req, files>>

\* The watch stops reconnecting before the run ended.
WatchLost ==
  /\ parent = "up" /\ watch = "up" /\ Shows /\ ~Ended /\ watch' = "lost"
  /\ UNCHANGED <<rec, parent, run, verified, req, files>>

Reconnect ==
  /\ Press("reconnect") /\ watch' = "up"
  /\ UNCHANGED <<rec, parent, run, verified, req, files>>

Cancel ==
  /\ Press("cancel") /\ req' = "cancel"
  /\ UNCHANGED <<rec, parent, run, verified, watch, files>>

\* The cancel answer ends the press; the watch reports the canceled phase.
CancelAnswer ==
  /\ req = "cancel" /\ req' = "none"
  /\ UNCHANGED <<rec, parent, run, verified, watch, files>>

Files ==
  /\ Press("files") /\ files' = "reading"
  /\ UNCHANGED <<rec, parent, run, verified, watch, req>>

FilesAnswer ==
  /\ files = "reading" /\ files' \in {"read", "failed"}
  /\ UNCHANGED <<rec, parent, run, verified, watch, req>>

Next ==
  \/ ReadRecord \/ RecordCanceled \/ Mount \/ ParentGone \/ ParentBack
  \/ Watch \/ WatchLost \/ Reconnect \/ Cancel \/ CancelAnswer
  \/ Files \/ FilesAnswer

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

TypeOK ==
  /\ rec \in Records /\ parent \in Parents /\ run \in Runs
  /\ verified \in BOOLEAN /\ watch \in {"up", "lost"}
  /\ req \in {"none", "cancel"} /\ files \in {"none", "reading", "read", "failed"}

\* Succeeded reads only from the service's verified outputs of a record
\* that was not canceled.
SuccessOnlyVerified ==
  \A p \in People : Phase(p) = "succeeded" =>
    run = "succeeded" /\ verified /\ rec = "ok"
\* A canceled record reads Canceled whatever the service reports.
CanceledRecordSticks == rec = "canceled" => \A p \in People : Phase(p) = "canceled"
\* Only a writer of the parent Space sees Cancel.
OnlyWritersCancel == \A p \in People \ {"writer"} : "cancel" \notin Shown(p)
\* A person who cannot reach the parent Space reads the record and presses
\* nothing.
StrangerOnlyReads == Shown("stranger") = {}
\* A record that is loading, missing or fails its checks offers nothing.
RefusedRecordOffersNothing == ~Shows => \A p \in People : Shown(p) = {}
\* Without the parent Space's service, a run that had not ended reads
\* unreachable, never a live phase nobody watches; while the parent Space
\* still mounts, it reads connecting and nothing more.
NoLivePhaseUnwatched ==
  \A p \in People : ~Up(p) =>
    Phase(p) \notin
      (IF parent = "pending" THEN {} ELSE {"connecting"})
        \cup {"running", "verifying", "canceling"}
====

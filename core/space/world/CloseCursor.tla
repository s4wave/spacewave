---- MODULE CloseCursor ----
\* A Space's World closes with its replay cursor saved at the last position,
\* and the next run continues from it.
\*
\* An operation is durable in the log before the driver applies it. A save
\* stores the World of a position, then writes a record that names it
\* (writeCursor), so a record never names a World no store holds. A run adopts
\* the operations up to the record it loaded (restored) and runs the ones after
\* it. Position n stands for the World after the first n operations.
\*
\* Execute's shutdown, in order:
\*   Stop          the run's context ends and stopBody joins the driver, which
\*                 may leave accepted operations unapplied;
\*   Join          waitBackground joins the driver's own save, which either
\*                 landed or failed with the run's context;
\*   CloseSave     saveClosingCursor saves the last position, unless the saved
\*                 record already covers it (followsRestored);
\*   Closed        the replay stage ends and the claim is released.
\* A save may fail at either step: storage refuses it, it runs past its bound,
\* or the process ended the mount or the Volume with the run. The close goes on.
\*
\* Four callers end a run. A Space's controller is released or stopped alone,
\* and the save lands. The process cancels its bus, which ends the storage
\* beside the run, and the save may fail; world.EngineReference.Stop ends the
\* run first. The mount restarts under the run, and the record write fails. The
\* process dies, which is Crash.
\*
\* Left out: checkpoints, which only move the base; a reorder, after which the
\* record covers only the prefix the new order keeps; and refusals and
\* acknowledgments, which leave the World.
EXTENDS Naturals

CONSTANTS
  Ops,     \* How many operations are accepted.
  MaxRuns  \* How many times the World starts.

VARIABLES
  log,       \* The operations in the durable log.
  applied,   \* The run's last position.
  restored,  \* The position of the record the run loaded.
  phase,     \* Where the run stands.
  bg,        \* The save that runs, and the position it saves.
  worlds,    \* The positions whose Worlds a store holds.
  record,    \* The position the saved record names.
  closedAt,  \* The furthest position a completed close had applied.
  runs       \* The starts so far.
vars == <<log, applied, restored, phase, bg, worlds, record, closedAt, runs>>

None == [step |-> "none", at |-> 0]
Saving(at) == [step |-> "first", at |-> at]

TypeOK ==
  /\ log \in 0..Ops /\ applied \in 0..Ops /\ restored \in 0..Ops
  /\ phase \in {"running", "joining", "saving", "failed", "ended"}
  /\ bg.step \in {"none", "first", "second"} /\ bg.at \in 0..Ops
  /\ worlds \subseteq 0..Ops /\ record \in 0..Ops
  /\ closedAt \in 0..Ops /\ runs \in 1..MaxRuns

Init ==
  /\ log = 0 /\ applied = 0 /\ restored = 0 /\ phase = "running" /\ bg = None
  /\ worlds = {0} /\ record = 0 /\ closedAt = 0 /\ runs = 1

Accept ==
  /\ phase = "running" /\ log < Ops /\ log' = log + 1
  /\ UNCHANGED <<applied, restored, phase, bg, worlds, record, closedAt, runs>>

Apply ==
  /\ phase = "running" /\ applied < log /\ applied' = applied + 1
  /\ UNCHANGED <<log, restored, phase, bg, worlds, record, closedAt, runs>>

\* The driver saves beside itself, once it ran past what it adopted.
SaveCursor ==
  /\ phase = "running" /\ bg = None /\ applied > restored
  /\ bg' = Saving(applied)
  /\ UNCHANGED <<log, applied, restored, phase, worlds, record, closedAt, runs>>

\* The two steps of writeCursor, for the driver's save and the closing one.
StoreWorld == worlds' = worlds \cup {bg.at} /\ UNCHANGED record
WriteRecord == record' = bg.at /\ UNCHANGED worlds
WriteFirst ==
  /\ bg.step = "first" /\ bg' = [bg EXCEPT !.step = "second"]
  /\ StoreWorld
  /\ UNCHANGED <<log, applied, restored, phase, closedAt, runs>>
WriteSecond ==
  /\ bg.step = "second" /\ bg' = None
  /\ WriteRecord
  /\ UNCHANGED <<log, applied, restored, phase, closedAt, runs>>
SaveFails ==
  /\ bg # None /\ bg' = None
  /\ phase' = IF phase = "saving" THEN "failed" ELSE phase
  /\ UNCHANGED <<log, applied, restored, worlds, record, closedAt, runs>>

Stop ==
  /\ phase = "running" /\ phase' = "joining"
  /\ UNCHANGED <<log, applied, restored, bg, worlds, record, closedAt, runs>>
Covered == applied <= restored
CloseSave ==
  /\ phase = "joining" /\ bg = None
  /\ phase' = "saving"
  /\ bg' = IF ~Covered THEN Saving(applied) ELSE None
  /\ UNCHANGED <<log, applied, restored, worlds, record, closedAt, runs>>
Closed ==
  /\ phase = "saving" /\ bg = None /\ phase' = "ended"
  /\ closedAt' = IF applied > closedAt THEN applied ELSE closedAt
  /\ UNCHANGED <<log, applied, restored, bg, worlds, record, runs>>
GiveUp ==
  /\ phase = "failed" /\ phase' = "ended"
  /\ UNCHANGED <<log, applied, restored, bg, worlds, record, closedAt, runs>>
Crash ==
  /\ phase # "ended" /\ phase' = "ended" /\ bg' = None
  /\ UNCHANGED <<log, applied, restored, worlds, record, closedAt, runs>>

\* loadCursor adopts the record when a store holds its World, and replays from
\* the checkpoint otherwise.
Loaded == IF record \notin worlds THEN 0 ELSE record
Start ==
  /\ phase = "ended" /\ runs < MaxRuns /\ phase' = "running"
  /\ runs' = runs + 1 /\ restored' = Loaded /\ applied' = 0
  /\ UNCHANGED <<log, bg, worlds, record, closedAt>>
Done == phase = "ended" /\ runs = MaxRuns /\ UNCHANGED vars

Next ==
  \/ Accept \/ Apply \/ SaveCursor \/ WriteFirst \/ WriteSecond \/ SaveFails
  \/ Stop \/ CloseSave \/ Closed \/ GiveUp \/ Crash \/ Start \/ Done
Spec ==
  Init /\ [][Next]_vars
  /\ WF_vars(WriteFirst \/ WriteSecond \/ SaveFails \/ CloseSave \/ Closed \/ GiveUp)

\* A run never continues from a World no store holds.
RestoredExists == restored \in worlds
\* A record names only operations the log holds, so a start loses none.
RecordInLog == record <= log
\* A start runs again no operation a completed close had applied.
CloseCovered == closedAt <= Loaded
\* A close always ends.
CloseEnds == phase = "joining" ~> phase = "ended"
====

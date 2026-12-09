---------------------------- MODULE OrphanSweep ----------------------------
\* Model of the settled orphan sweep in Collector.sweepOrphans: deleting raw
\* stored blocks (h/) that lack a child list (kindChildren) on an adopted,
\* GENERATION_SETTLED Volume once Grace has elapsed.
\*
\* The block starts stored on disk without a child list (pre-format-7 listless
\* orphan), either unreferenced or holding a pending count from a dead parent
\* swept just before Settled. Concurrent actions may interleave freely between
\* the read snapshot (SnapshotScan) and the write transaction (SweepDelete /
\* SweepFinish):
\*   - LandBirth: stores bytes + kindChildren atomically under a live holder.
\*   - LandRef: adds a live holder naming the unlisted block (appending an up
\*     entry to kindUpLog so upPending > 0 until NetUp writes kindCount).
\*   - ParentDie / DownGracePass / NetDown: live holder drops the block into
\*     Grace, then ages and nets kindCount back to absent (0).
\*   - AttachClassified: Audit or Land attaches kindHole/kindPending/kindPeer.
\*   - LandReopen: copied put reopens Settled -> Open, raises addRev, and
\*     deletes kindOrphansClear (without clearing the collector's in-memory scan
\*     state, so SweepDelete and SweepFinish race with reopen).
\*   - SetFreesReset: toggling frees off/on returns freeable to FALSE and
\*     deletes kindOrphansClear (so SweepDelete races with !freeable).
\*   - Resettled: Open -> Settled.
\*
\* SweepDelete runs inside c.update and checks: Settled, freeable, ~listed,
\* block not in unnetted up log (upPending = 0), countVal = 0 (kindCount absent
\* or ripe zero/revoke), and ~classified. SweepFinish stamps kindOrphansClear
\* only when the scan skipped no unlisted block and addRev matches scanAddRev
\* captured at scan start (preventing stale completion across reopen+resettle).

EXTENDS Naturals

CONSTANT Skip

VARIABLES
  gen,          \* "settled" | "open"
  freeable,     \* BOOLEAN: Frees on and AdoptAt + Grace <= now
  stored,       \* BOOLEAN: raw bytes present under h/
  listed,       \* BOOLEAN: kindChildren exists
  holders,      \* 0..2: live roots/lists currently naming the block
  upPending,    \* 0..2: unnetted up log entries naming this block
  downPending,  \* 0..2: unnetted down log entries for this block
  downAged,     \* BOOLEAN: pending downs are past Grace
  countVal,     \* 0..2: stored kindCount (0 = absent/implied 1; >=1 = present)
  classified,   \* BOOLEAN: kindHole, kindPending, or kindPeer exists
  addRev,       \* 0..2: monotonic add/reopen revision (kindAddRev)
  scan,         \* "idle" | "candidate" | "skipped" | "swept"
  scanAddRev,   \* 0..2: addRev captured when the scan started
  orphansClear, \* BOOLEAN: kindOrphansClear completion marker
  badDelete     \* BOOLEAN: SweepDelete deleted while Open or !freeable

vars == <<gen, freeable, stored, listed, holders, upPending, downPending,
          downAged, countVal, classified, addRev, scan, scanAddRev,
          orphansClear, badDelete>>

TypeOK ==
  /\ gen \in {"settled", "open"}
  /\ freeable \in BOOLEAN
  /\ stored \in BOOLEAN
  /\ listed \in BOOLEAN
  /\ holders \in 0..2
  /\ upPending \in 0..2
  /\ downPending \in 0..2
  /\ downAged \in BOOLEAN
  /\ countVal \in 0..2
  /\ classified \in BOOLEAN
  /\ addRev \in 0..2
  /\ scan \in {"idle", "candidate", "skipped", "swept"}
  /\ scanAddRev \in 0..2
  /\ orphansClear \in BOOLEAN
  /\ badDelete \in BOOLEAN

Init ==
  /\ gen = "settled"
  /\ freeable \in BOOLEAN
  /\ stored = TRUE
  /\ listed = FALSE
  /\ holders = 0
  /\ upPending = 0
  /\ classified = FALSE
  /\ addRev = 0
  /\ \/ /\ downPending = 0
        /\ downAged = TRUE
        /\ countVal = 0
     \/ /\ downPending = 1
        /\ downAged = FALSE
        /\ countVal = 1
  /\ scan = "idle"
  /\ scanAddRev = 0
  /\ orphansClear = FALSE
  /\ badDelete = FALSE

\* Grace elapses after adoption.
AdoptGracePass ==
  /\ ~freeable
  /\ freeable' = TRUE
  /\ UNCHANGED <<gen, stored, listed, holders, upPending, downPending,
                 downAged, countVal, classified, addRev, scan, scanAddRev,
                 orphansClear, badDelete>>

\* Grace elapses on pending down pages.
DownGracePass ==
  /\ downPending > 0
  /\ ~downAged
  /\ downAged' = TRUE
  /\ UNCHANGED <<gen, freeable, stored, listed, holders, upPending, downPending,
                 countVal, classified, addRev, scan, scanAddRev, orphansClear,
                 badDelete>>

\* Concurrent Land births the block from content: writes bytes + kindChildren
\* atomically and attaches a live holder.
LandBirth ==
  /\ ~listed
  /\ holders < 2
  /\ stored' = TRUE
  /\ listed' = TRUE
  /\ holders' = holders + 1
  /\ UNCHANGED <<gen, freeable, upPending, downPending, downAged, countVal,
                 classified, addRev, scan, scanAddRev, orphansClear, badDelete>>

\* Concurrent Land writes a live parent/root naming the unlisted block without
\* storing its list (e.g. held-only edge): appends an up entry to kindUpLog.
LandRef ==
  /\ stored
  /\ ~listed
  /\ holders < 2
  /\ upPending < 2
  /\ holders' = holders + 1
  /\ upPending' = upPending + 1
  /\ UNCHANGED <<gen, freeable, stored, listed, downPending, downAged, countVal,
                 classified, addRev, scan, scanAddRev, orphansClear, badDelete>>

\* Live parent dies: logs a down inside Grace.
ParentDie ==
  /\ ~listed
  /\ holders > 0
  /\ countVal > 0
  /\ downPending < 2
  /\ holders' = holders - 1
  /\ downPending' = downPending + 1
  /\ downAged' = FALSE
  /\ UNCHANGED <<gen, freeable, stored, listed, upPending, countVal,
                 classified, addRev, scan, scanAddRev, orphansClear, badDelete>>

\* Netting applies one up log entry: writes/increments kindCount.
NetUp ==
  /\ upPending > 0
  /\ countVal < 2
  /\ upPending' = upPending - 1
  /\ countVal' = countVal + 1
  /\ UNCHANGED <<gen, freeable, stored, listed, holders, downPending, downAged,
                 classified, addRev, scan, scanAddRev, orphansClear, badDelete>>

\* Netting applies one down log entry once past Grace: decrements kindCount
\* (deleting kindCount when it drops to 0 / implied 1).
NetDown ==
  /\ downPending > 0
  /\ downAged
  /\ countVal > 0
  /\ downPending' = downPending - 1
  /\ countVal' = countVal - 1
  /\ UNCHANGED <<gen, freeable, stored, listed, holders, upPending, downAged,
                 classified, addRev, scan, scanAddRev, orphansClear, badDelete>>

\* Concurrent Audit or Land attaches a classification record (hole/pending/peer)
\* to the unlisted block.
AttachClassified ==
  /\ stored
  /\ ~listed
  /\ ~classified
  /\ classified' = TRUE
  /\ UNCHANGED <<gen, freeable, stored, listed, holders, upPending, downPending,
                 downAged, countVal, addRev, scan, scanAddRev, orphansClear,
                 badDelete>>

\* Concurrent copied put reopens Settled -> Open, raises addRev, and deletes
\* kindOrphansClear. Note: in-memory scan state of a concurrent Collector is
\* NOT cleared atomically by LandReopen, so SweepDelete/SweepFinish race with it.
LandReopen ==
  /\ gen = "settled"
  /\ addRev < 2
  /\ gen' = "open"
  /\ addRev' = addRev + 1
  /\ orphansClear' = IF Skip = "reopen-clear" THEN orphansClear ELSE FALSE
  /\ UNCHANGED <<freeable, stored, listed, holders, upPending, downPending,
                 downAged, countVal, classified, scan, scanAddRev, badDelete>>

\* SetFrees(true) or readoption makes the Volume unfreeable until Grace elapses
\* and deletes kindOrphansClear.
SetFreesReset ==
  /\ freeable
  /\ addRev < 2
  /\ freeable' = FALSE
  /\ addRev' = addRev + 1
  /\ orphansClear' = IF Skip = "setfrees-clear" THEN orphansClear ELSE FALSE
  /\ UNCHANGED <<gen, stored, listed, holders, upPending, downPending,
                 downAged, countVal, classified, scan, scanAddRev, badDelete>>

\* Settle completes again (Open -> Settled); an unverified orphan can appear
\* again if a reopen brought one back.
Resettled ==
  /\ gen = "open"
  /\ gen' = "settled"
  /\ stored' = TRUE
  /\ UNCHANGED <<freeable, listed, holders, upPending, downPending,
                 downAged, countVal, classified, addRev, scan, scanAddRev,
                 orphansClear, badDelete>>

\* Phase 1 (single read snapshot): captures scanAddRev and scans h/ filtering !listed.
SnapshotScan ==
  /\ ~orphansClear
  /\ scan = "idle"
  /\ gen = "settled"
  /\ freeable
  /\ scanAddRev' = addRev
  /\ IF stored /\ ~listed
     THEN scan' = "candidate"
     ELSE scan' = "swept"
  /\ UNCHANGED <<gen, freeable, stored, listed, holders, upPending, downPending,
                 downAged, countVal, classified, addRev, orphansClear, badDelete>>

\* Phase 2 (c.update write tx): re-verifies Settled, freeable, ~listed, not in
\* unnetted up log (upPending = 0), countVal = 0, and ~classified before
\* deleting raw bytes.
SweepDelete ==
  /\ scan = "candidate"
  /\ (gen = "settled" \/ Skip = "check-settled")
  /\ (freeable \/ Skip = "check-freeable")
  /\ IF (~listed \/ Skip = "check-listed")
        /\ (upPending = 0 \/ Skip = "check-up-log")
        /\ (countVal = 0 \/ Skip = "check-count")
        /\ (~classified \/ Skip = "check-classified")
     THEN /\ stored' = FALSE
          /\ badDelete' = (badDelete \/ gen # "settled" \/ ~freeable)
          /\ scan' = "swept"
     ELSE /\ stored' = stored
          /\ badDelete' = badDelete
          /\ scan' = IF listed THEN "swept" ELSE "skipped"
  /\ UNCHANGED <<gen, freeable, listed, holders, upPending, downPending,
                 downAged, countVal, classified, addRev, scanAddRev,
                 orphansClear>>

\* End of scan: stamp kindOrphansClear only when the full pass reached the end
\* while still Settled & freeable, skipped no unlisted block, and addRev matches
\* scanAddRev (proving no reopen/SetFrees happened mid-scan).
SweepFinish ==
  /\ scan \in {"swept", "skipped"}
  /\ gen = "settled"
  /\ freeable
  /\ IF (scan = "swept" \/ Skip = "clear-on-skip")
        /\ (addRev = scanAddRev \/ Skip = "check-add-rev")
     THEN /\ orphansClear' = TRUE
          /\ scan' = "idle"
     ELSE /\ orphansClear' = orphansClear
          /\ scan' = "idle"
  /\ UNCHANGED <<gen, freeable, stored, listed, holders, upPending, downPending,
                 downAged, countVal, classified, addRev, scanAddRev, badDelete>>

Next ==
  \/ AdoptGracePass
  \/ DownGracePass
  \/ LandBirth
  \/ LandRef
  \/ ParentDie
  \/ NetUp
  \/ NetDown
  \/ AttachClassified
  \/ LandReopen
  \/ SetFreesReset
  \/ Resettled
  \/ SnapshotScan
  \/ SweepDelete
  \/ SweepFinish

Spec == Init /\ [][Next]_vars

\* --- Safety Invariants ---

\* A block that is listed or has any live holder is never deleted.
LiveOrListedSurvives == (holders > 0 \/ listed) => stored

\* A block with a pending down still within Grace is never deleted.
GraceRespected == (downPending > 0 /\ ~downAged) => stored

\* A classified block (hole/pending/peer) is never deleted as an orphan.
ClassifiedSurvives == classified => stored

\* SweepDelete never deletes while Open or before Adopt Grace elapses.
NoBadDelete == ~badDelete

\* While kindOrphansClear holds on a Settled, freeable Volume, no unreferenced
\* listless orphan remains stored.
ClearSound == (orphansClear /\ gen = "settled") => (~stored \/ listed)

\* Open or unfreeable Volumes never carry a stale kindOrphansClear marker.
NoClearWhileOpenOrUnfreeable == (gen = "open" \/ ~freeable) => ~orphansClear

=============================================================================

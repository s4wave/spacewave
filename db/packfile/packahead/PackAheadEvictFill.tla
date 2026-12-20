---- MODULE PackAheadEvictFill ----
\* One packahead pack whose eviction hands its values to a fill cache, a Log
\* of copies, before it unlinks, so a block written past the keep stays local.
\*
\* The pack holds every block. The pack table locates each block in the pack,
\* in a later pack that took it again, or nowhere once GC removed it. A
\* removal before the upload is deferred and applied at the upload. The bucket
\* holds the pack's blocks once it uploads, and may compact away a block GC
\* removed. The fill cache may evict any copy or lose it in a crash, since it
\* holds only copies. A GC removal does not reach the fill cache, as it does
\* not for a copy a bucket read filled: such a copy is the block's own bytes.
\*
\* Guards, which a mutant turns off to show the invariant needs it:
\*   UploadCheck:  eviction starts only once the pack uploaded.
\*   LocatedCheck: the hand-off selects only the blocks the table still
\*                 locates in this pack with no deferred removal.
\*   CopyFirst:    the pack unlinks only after the hand-off ended.

EXTENDS Naturals, FiniteSets

CONSTANTS NBlocks, MaxCrashes, UploadCheck, LocatedCheck, CopyFirst

VARIABLES
  loc,      \* each block's table location: "p", "later" or "none"
  deferred, \* the blocks removed before the upload, still located in "p"
  live,     \* the blocks GC has not removed
  uploaded, \* the pack's upload has completed
  bucket,   \* the blocks the bucket holds
  phase,    \* the eviction: "idle", "copying" or "unlinked"
  sel,      \* the blocks the running hand-off selected
  todo,     \* the selected blocks not yet handed off
  failed,   \* the running hand-off failed and gave up
  fill,     \* the blocks the fill cache holds
  gone,     \* the selected blocks the fill cache evicted or lost
  handed,   \* the blocks this hand-off put into the fill cache
  deadAtSel, \* the blocks GC had removed when the hand-off selected
  crashes
vars == <<loc, deferred, live, uploaded, bucket, phase, sel, todo, failed,
          fill, gone, handed, deadAtSel, crashes>>

Blocks == 1..NBlocks

Init ==
  /\ loc = [b \in Blocks |-> "p"]
  /\ deferred = {}
  /\ live = Blocks
  /\ uploaded = FALSE
  /\ bucket = {}
  /\ phase = "idle"
  /\ sel = {}
  /\ todo = {}
  /\ failed = FALSE
  /\ fill = {}
  /\ gone = {}
  /\ handed = {}
  /\ deadAtSel = {}
  /\ crashes = 0

\* Remove is GC's removal of a live block. Before the upload a block located
\* in the pack keeps its location until the upload drops it.
Remove(b) ==
  /\ b \in live
  /\ live' = live \ {b}
  /\ IF loc[b] = "p" /\ ~uploaded
       THEN /\ deferred' = deferred \cup {b}
            /\ UNCHANGED loc
       ELSE /\ loc' = [loc EXCEPT ![b] = "none"]
            /\ UNCHANGED deferred
  /\ UNCHANGED <<uploaded, bucket, phase, sel, todo, failed, fill, gone,
                 handed, deadAtSel, crashes>>

\* Put stores a block again. A block the pack still locates, live or with a
\* deferred removal, is revived in place, clearing the removal. A block GC
\* dropped from the table is written into a later pack.
Put(b) ==
  /\ loc[b] # "later"
  /\ loc' = IF loc[b] = "p" THEN loc ELSE [loc EXCEPT ![b] = "later"]
  /\ live' = live \cup {b}
  /\ deferred' = deferred \ {b}
  /\ UNCHANGED <<uploaded, bucket, phase, sel, todo, failed, fill, gone,
                 handed, deadAtSel, crashes>>

\* Upload stores the pack in the bucket, then MarkUploaded applies the
\* deferred removals.
Upload ==
  /\ ~uploaded
  /\ uploaded' = TRUE
  /\ bucket' = Blocks
  /\ loc' = [b \in Blocks |-> IF b \in deferred THEN "none" ELSE loc[b]]
  /\ deferred' = {}
  /\ UNCHANGED <<live, phase, sel, todo, failed, fill, gone, handed,
                 deadAtSel, crashes>>

\* Compact drops from the bucket a block GC removed.
Compact(b) ==
  /\ b \in bucket /\ b \notin live
  /\ bucket' = bucket \ {b}
  /\ UNCHANGED <<loc, deferred, live, uploaded, phase, sel, todo, failed,
                 fill, gone, handed, deadAtSel, crashes>>

\* StartEvict claims the pack and selects the values to hand off.
StartEvict ==
  /\ phase = "idle"
  /\ UploadCheck => uploaded
  /\ LET s == IF LocatedCheck
                THEN {b \in Blocks : loc[b] = "p" /\ b \notin deferred}
                ELSE Blocks
     IN /\ sel' = s
        /\ todo' = s
  /\ phase' = "copying"
  /\ failed' = FALSE
  /\ handed' = {}
  /\ gone' = {}
  /\ deadAtSel' = Blocks \ live
  /\ UNCHANGED <<loc, deferred, live, uploaded, bucket, fill, crashes>>

\* Copy hands one selected value to the fill cache, which appends it.
Copy(b) ==
  /\ phase = "copying" /\ b \in todo
  /\ fill' = fill \cup {b}
  /\ handed' = handed \cup {b}
  /\ todo' = todo \ {b}
  /\ UNCHANGED <<loc, deferred, live, uploaded, bucket, phase, sel, failed,
                 gone, deadAtSel, crashes>>

\* HandFail is a failed read of the pack or a refused append: the hand-off
\* stops and the eviction goes on.
HandFail ==
  /\ phase = "copying" /\ todo # {}
  /\ failed' = TRUE
  /\ todo' = {}
  /\ UNCHANGED <<loc, deferred, live, uploaded, bucket, phase, sel, fill,
                 gone, handed, deadAtSel, crashes>>

\* Unlink drops the pack's locations and its file.
Unlink ==
  /\ phase = "copying"
  /\ CopyFirst => todo = {}
  /\ phase' = "unlinked"
  /\ loc' = [b \in Blocks |-> IF loc[b] = "p" THEN "none" ELSE loc[b]]
  /\ UNCHANGED <<deferred, live, uploaded, bucket, sel, todo, failed, fill,
                 gone, handed, deadAtSel, crashes>>

\* FillEvict drops one copy from the fill cache.
FillEvict(b) ==
  /\ b \in fill
  /\ fill' = fill \ {b}
  /\ gone' = gone \cup {b}
  /\ UNCHANGED <<loc, deferred, live, uploaded, bucket, phase, sel, todo,
                 failed, handed, deadAtSel, crashes>>

\* Crash loses any of the fill cache's unsynced copies and an eviction that
\* had not unlinked, which the drain starts again after the restart.
Crash ==
  /\ crashes < MaxCrashes
  /\ crashes' = crashes + 1
  /\ \E lost \in SUBSET fill :
       /\ fill' = fill \ lost
       /\ gone' = gone \cup lost
  /\ IF phase = "copying"
       THEN /\ phase' = "idle"
            /\ sel' = {}
            /\ todo' = {}
       ELSE UNCHANGED <<phase, sel, todo>>
  /\ UNCHANGED <<loc, deferred, live, uploaded, bucket, failed, handed,
                 deadAtSel>>

Next ==
  \/ \E b \in Blocks : Remove(b) \/ Put(b) \/ Compact(b) \/ Copy(b) \/ FillEvict(b)
  \/ Upload \/ StartEvict \/ HandFail \/ Unlink \/ Crash

Spec == Init /\ [][Next]_vars

\* FillBacked: the fill cache is never the only copy of a live block: the
\* bucket or a local pack holds each live block it holds. It may hold a
\* block GC removed, or one GC removed and a put stored again after the
\* bucket compacted it, as a fill from a bucket read racing GC may: the copy
\* is still the block's own bytes, which a read verifies against its hash.
FillBacked == \A b \in fill \cap live : b \in bucket \/ loc[b] # "none"

\* NoDeadHandoff: a hand-off never copies a block GC removed before it
\* selected, so a removed block's bytes are not given a new life.
NoDeadHandoff == handed \cap deadAtSel = {}

\* Continuity: while and after the eviction, each live selected block stays
\* local, in a pack or in the fill cache, unless the hand-off failed or the
\* fill cache since dropped the copy.
Continuity ==
  phase # "idle" =>
    \A b \in sel \cap live :
      loc[b] # "none" \/ b \in fill \/ b \in gone \/ failed

TypeOK ==
  /\ loc \in [Blocks -> {"p", "later", "none"}]
  /\ deferred \subseteq Blocks /\ live \subseteq Blocks
  /\ todo \subseteq sel /\ phase \in {"idle", "copying", "unlinked"}

====

---- MODULE FrontUnreferenced ----
\* While Open, the front keeps an entry for a block the store lacks, with
\* neither a list nor a hole record, for as long as a root or a stored list
\* that holds its children references it. Such a block's count includes
\* the implied holder its birth would take back, so once its last parent
\* releases, it reads one holder for good and the proof at zero never pops
\* it. One real holder kept after a loss reads the same, so the count
\* cannot tell the two apart.
\*
\* The collector settles such an entry with a reference scan
\* (front-unreferenced.go). It marks the entry's front key with a token of
\* its own, reads every root and every stored list once, in snapshots that
\* other writers interleave with, and pops the entry when the scan found no
\* holding list that references the block and its mark still stands.
\* Records.addFront writes the front key without a mark, so any push after
\* the mark refuses the pop, and so does the mark of another collector on
\* the same store. Each producer of such an entry pushes the block in the
\* transaction that makes a list hold it: the walk, when it verifies a list
\* that references the block, the seeding of a root or an unnetted down
\* page, the unpark of a released parent, and a readoption, which gives
\* every released list its holds back.
\*
\* The model follows one such block, whose storage state is absent (unborn),
\* hole (recorded kindHole, absent), listless (stored bytes without a child
\* list), or born (stored with a child list). Lists are the roots and the lists
\* that can reference it. A list in holds is stored and holds its children.
\* One in kept is parked and its park still holds them, and one in parked is
\* stored and its park released them. A list in neither is not stored, or
\* is an old list the walk did not verify yet. The count is not modeled: it
\* chooses which entries the collector marks, and safety does not rest on
\* it. Neither are the pop's gates on the adoption mark, an owed recount
\* and a freeable Volume, which are the front's own: the pop is safe here
\* without them.
\*
\* A list in claim holds by a writer's own claim: a Land stored it from
\* content, or put again a released parent and kept its marked list. For an
\* unborn absent block, such a Land pushes no absent child, with or without
\* the scan, so the front never promised an entry for it; the invariants below
\* therefore speak of Old(s) for absent blocks. For a recorded hole, Land
\* writes kindHoleNamer and clears any scan mark, so a hole is never forgotten
\* while any holding list (claimed or old) names it. For a listless stored
\* block, format 13 Land (holdEdges) pushes the block onto the front and adds
\* it to kindUnmarked, so every holding list (claimed or old) keeps it on the
\* front, and popping an unreferenced listless block records it in kindUnmarked
\* so the sweep deletes its orphaned bytes after the flip.
\*
\* A second collector on the same store is modeled by its mark alone. Its
\* own pop obeys the same rules, so from here it only takes the entry away.
\* A block the store loses again after its birth is not modeled.

EXTENDS FiniteSets

CONSTANTS Lists, Skip
VARIABLE s

\* The lists that hold the block for the old generation (walk namers only).
WalkOld(t) == ((t.holds \cup t.kept) \ t.heldOnly) \ t.claim

\* All old holders (walk or held-only).
Old(t) == (t.holds \cup t.kept) \ t.claim

\* All live holding lists (old or claimed).
LiveHolders(t) == t.holds \cup t.kept

TypeOK ==
  /\ s.holds \subseteq Lists
  /\ s.kept \subseteq Lists
  /\ s.parked \subseteq Lists
  /\ s.heldOnly \subseteq Lists
  /\ s.holds \cap s.kept = {}
  /\ (s.holds \cup s.kept) \cap s.parked = {}
  /\ s.claim \subseteq s.holds \cup s.kept
  /\ s.kind \in {"absent", "hole", "listless", "born"}
  /\ s.front \in BOOLEAN
  /\ s.unmarked \in BOOLEAN
  /\ s.foreign \in BOOLEAN
  /\ s.mark \in {"none", "mine", "other"}
  /\ s.pc \in {"idle", "scan", "done"}
  /\ s.seen \subseteq Lists
  /\ s.walkHit \in BOOLEAN
  /\ s.heldHit \in BOOLEAN
  /\ s.unsafe \in BOOLEAN

Init ==
  \E kind \in {"absent", "hole", "listless"}:
    \E front \in (IF kind = "hole" THEN BOOLEAN ELSE {kind # "absent"}):
      s = [holds |-> {}, kept |-> {}, parked |-> {}, heldOnly |-> {}, claim |-> {},
           kind |-> kind, front |-> front, unmarked |-> FALSE,
           foreign |-> FALSE, mark |-> "none", pc |-> "idle", seen |-> {},
           walkHit |-> FALSE, heldHit |-> FALSE, unsafe |-> FALSE]

\* Records.addFront writes the front key with an empty value, which
\* deletes any mark, and on format 13 a walk edge clears kindForeign.
Pushed(writer, t) ==
  IF Skip = writer THEN t
  ELSE [t EXCEPT !.front = TRUE,
                 !.foreign = IF Skip = "push-foreign" THEN @ ELSE FALSE,
                 !.mark = IF Skip = "push-mark" THEN @ ELSE "none"]

\* The walk verifies a list that references the block as a walk child,
\* or the seeding reads a root or a down page that does.
Verify(l) ==
  /\ l \notin s.holds \cup s.kept \cup s.parked
  /\ s' = Pushed("verify", [s EXCEPT !.holds = @ \cup {l},
                                     !.heldOnly = @ \ {l}])

\* Held completion or re-verification demotes a list's edge to held-only.
DemoteHeld(l) ==
  /\ l \in s.holds \ s.heldOnly
  /\ s' = [s EXCEPT !.heldOnly = @ \cup {l}]

\* A format 12/13 Land stores a parent from content naming the block as a walk
\* child:
\*  - absent: claim without pushing to front;
\*  - hole: records kindHoleNamer and clears any front scan mark;
\*  - listless: pushes to front (clearing any scan mark) and enters kindUnmarked;
\*  - born: ordinary holder.
Land(l) ==
  /\ l \notin s.holds \cup s.kept
  /\ CASE s.kind = "listless" ->
       s' = [s EXCEPT !.parked = @ \ {l}, !.holds = @ \cup {l},
                      !.claim = @ \cup {l}, !.heldOnly = @ \ {l},
                      !.front = TRUE, !.unmarked = TRUE, !.foreign = FALSE,
                      !.mark = IF Skip = "land-listless-mark" THEN @ ELSE "none"]
     [] s.kind = "hole" ->
       s' = [s EXCEPT !.parked = @ \ {l}, !.holds = @ \cup {l},
                      !.claim = @ \cup {l}, !.heldOnly = @ \ {l},
                      !.mark = IF s.front /\ Skip # "land-hole-mark" THEN "none" ELSE @]
     [] OTHER ->
       s' = [s EXCEPT !.parked = @ \ {l}, !.holds = @ \cup {l},
                      !.claim = @ \cup {l}, !.heldOnly = @ \ {l}]

\* A format 13 held-only Land names the block via Held edge only:
\*  - absent: sets kindForeign unless already on front, and clears any scan mark;
\*  - hole: records kindHoleNamer and clears any scan mark (never kindForeign);
\*  - listless: pushes to front (clearing any scan mark) and enters kindUnmarked;
\*  - born: ordinary held-only edge.
LandHeld(l) ==
  /\ l \notin s.holds \cup s.kept
  /\ CASE s.kind = "listless" ->
       s' = [s EXCEPT !.parked = @ \ {l}, !.holds = @ \cup {l},
                      !.heldOnly = @ \cup {l},
                      !.front = TRUE, !.unmarked = TRUE, !.foreign = FALSE,
                      !.mark = IF Skip = "land-listless-mark" THEN @ ELSE "none"]
     [] s.kind = "hole" ->
       s' = [s EXCEPT !.parked = @ \ {l}, !.holds = @ \cup {l},
                      !.heldOnly = @ \cup {l},
                      !.mark = IF s.front /\ Skip # "land-hole-mark" THEN "none" ELSE @]
     [] s.kind = "absent" ->
       s' = [s EXCEPT !.parked = @ \ {l}, !.holds = @ \cup {l},
                      !.heldOnly = @ \cup {l},
                      !.mark = IF s.front /\ Skip # "land-held-mark" THEN "none" ELSE @,
                      !.foreign = IF ~s.front THEN TRUE ELSE @]
     [] OTHER ->
       s' = [s EXCEPT !.parked = @ \ {l}, !.holds = @ \cup {l},
                      !.heldOnly = @ \cup {l}]

\* The free parks a list at zero, and its park still holds its children.
Park(l) ==
  /\ l \in s.holds
  /\ s' = [s EXCEPT !.holds = @ \ {l}, !.kept = @ \cup {l}]

\* A park that kept its holds ends when the list gains a holder.
Unkeep(l) ==
  /\ l \in s.kept
  /\ s' = [s EXCEPT !.kept = @ \ {l}, !.holds = @ \cup {l}]

\* The park gives the list's children their downs.
Release(l) ==
  /\ l \in s.kept
  /\ s' = [s EXCEPT !.kept = @ \ {l}, !.parked = @ \cup {l},
                    !.claim = @ \ {l}]

\* A released park gains a holder: its list holds again and pushes its children.
Unpark(l) ==
  /\ l \in s.parked
  /\ s' = Pushed("unpark", [s EXCEPT !.parked = @ \ {l}, !.holds = @ \cup {l}])

\* A readoption deletes every parked record and counts every stored list.
Recount ==
  /\ s.parked # {}
  /\ s' = Pushed("recount", [s EXCEPT !.holds = @ \cup s.parked, !.parked = {}])

\* The sweep deletes a parked list.
Sweep(l) ==
  /\ l \in s.parked
  /\ s' = [s EXCEPT !.parked = @ \ {l}, !.heldOnly = @ \ {l}]

\* A put stores the block with a list (birth or hole refill) and revokes any
\* kindForeign and kindUnmarked records in the same tx.
Birth ==
  /\ s.kind # "born"
  /\ s' = [s EXCEPT !.kind = "born",
                    !.unmarked = IF Skip = "birth-unmarked" THEN @ ELSE FALSE,
                    !.front = IF s.kind = "hole" THEN FALSE ELSE @,
                    !.mark = IF s.kind = "hole" THEN "none" ELSE @,
                    !.foreign = IF Skip = "birth-foreign" THEN @ ELSE FALSE]

\* The walk decodes a stored block (born or listless), which takes its entry
\* off the front, clears kindUnmarked, and writes its marked list.
Decode ==
  /\ s.kind \in {"born", "listless"} /\ s.front
  /\ s' = [s EXCEPT !.kind = "born", !.front = FALSE, !.mark = "none",
                    !.unmarked = FALSE]

\* The collector marks the entry with its token and starts a scan.
Mark ==
  /\ s.pc = "idle" /\ s.front
  /\ s' = [s EXCEPT !.mark = "mine", !.pc = "scan", !.seen = {},
                    !.walkHit = FALSE, !.heldHit = FALSE]

\* Another collector on the same store marks the entry with its token.
OtherMark ==
  /\ s.front
  /\ s' = [s EXCEPT !.mark = "other"]

\* One slice reads a root or list, splitting walk namers from held-only namers.
Scan(l) ==
  /\ s.pc = "scan" /\ l \notin s.seen
  /\ LET holding == l \in s.holds \/ (Skip # "scan-kept" /\ l \in s.kept)
         isWalk  == holding /\ (l \notin s.heldOnly) /\ (Skip # "scan-ignore-walk")
         isHeld  == holding /\ (l \in s.heldOnly \/ Skip = "scan-ignore-walk")
     IN s' = [s EXCEPT !.seen = @ \cup {l},
                       !.walkHit = @ \/ isWalk,
                       !.heldHit = @ \/ isHeld]

Finish ==
  /\ s.pc = "scan"
  /\ s.seen = Lists \/ Skip = "scan-short"
  /\ s' = [s EXCEPT !.pc = "done"]

\* The pop rechecks, in its transaction, the entry, its own mark, and the
\* block's storage state:
\*  - no walk or held-only namer:
\*      absent   -> pop front;
\*      hole     -> forget hole and pop front (only when no live namer exists);
\*      listless -> record kindUnmarked and pop front so sweep deletes bytes;
\*  - only held-only namers:
\*      absent   -> pop front and convert to kindForeign;
\*      hole/listless -> keep on front (never convert to kindForeign).
Pop ==
  /\ s.pc = "done"
  /\ IF /\ ~s.walkHit /\ s.front
        /\ \/ s.mark = "mine"
           \/ Skip = "pop-token" /\ s.mark = "other"
           \/ Skip = "pop-mark"
        /\ s.kind # "born" \/ Skip = "pop-born"
     THEN IF ~s.heldHit
          THEN CASE s.kind = "absent" ->
                 s' = [s EXCEPT !.pc = "idle", !.front = FALSE, !.mark = "none",
                                !.unsafe = Old(s) # {}]
               [] s.kind = "hole" ->
                 s' = [s EXCEPT !.pc = "idle", !.kind = "absent", !.front = FALSE,
                                !.mark = "none", !.unsafe = LiveHolders(s) # {}]
               [] s.kind = "listless" ->
                 s' = [s EXCEPT !.pc = "idle", !.front = FALSE, !.mark = "none",
                                !.unmarked = IF Skip = "pop-listless-unmarked" THEN @ ELSE TRUE,
                                !.unsafe = LiveHolders(s) # {}]
               [] OTHER ->
                 s' = [s EXCEPT !.pc = "idle", !.front = FALSE, !.mark = "none",
                                !.unsafe = TRUE]
          ELSE IF s.kind = "absent" \/ Skip = "pop-foreign-kind"
               THEN s' = [s EXCEPT !.pc = "idle", !.front = FALSE, !.mark = "none",
                                   !.foreign = TRUE,
                                   !.unsafe = WalkOld(s) # {} \/ s.kind # "absent"]
               ELSE s' = [s EXCEPT !.pc = "idle"]
     ELSE s' = [s EXCEPT !.pc = "idle"]

\* Collector.scanHoles pushes an off-front recorded hole onto the front so
\* the reference scan can verify zero live holders and forget it.
RequeueHole ==
  /\ s.kind = "hole"
  /\ ~s.front
  /\ s' = [s EXCEPT !.front = TRUE, !.mark = "none"]

\* A restart drops the scan the collector kept in memory.
Restart == s' = [s EXCEPT !.pc = "idle"]

Next ==
  \/ \E l \in Lists : \/ Verify(l) \/ DemoteHeld(l) \/ Land(l) \/ LandHeld(l)
                      \/ Park(l) \/ Unkeep(l) \/ Release(l) \/ Unpark(l)
                      \/ Sweep(l) \/ Scan(l)
  \/ Recount \/ Birth \/ Decode \/ RequeueHole \/ Mark \/ OtherMark \/ Finish \/ Pop
  \/ Restart

Spec == Init /\ [][Next]_s

\* An old walk holder references an absent block only while on the front, and
\* any live holder references a listless stored block only while on the front.
FrontComplete ==
  /\ (s.kind = "absent" /\ WalkOld(s) # {}) => s.front
  /\ (s.kind = "listless" /\ LiveHolders(s) # {}) => s.front

\* kindForeign never coexists with a born/hole/listless block or old walk holder.
ForeignOnlyWhenUnwalked == s.foreign => (s.kind = "absent" /\ WalkOld(s) = {})

\* Every popped listless stored block is tracked in kindUnmarked for sweep.
ListlessTracked == (s.kind = "listless" /\ ~s.front) => s.unmarked

\* A born block is never left in kindUnmarked (else sweep deletes a live block).
BornNotUnmarked == (s.kind = "born") => ~s.unmarked

\* No pop or Foreign conversion runs while a required holder remains or on a born block.
NoUnsafePop == ~s.unsafe

====

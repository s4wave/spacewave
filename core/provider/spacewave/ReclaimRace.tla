---------------------------- MODULE ReclaimRace ----------------------------
\* Pack reclaim against a writer that holds a block outside its named roots.
\* One block X sits in pack P on the cloud. Device A runs reclaim passes
\* (sync-reclaim.go): markTrash moves P to the trash at a new catalog
\* sequence, then a later pass places a fence (storage-fence.go), takes the
\* writers' answers, rescues every live block held by no other current pack,
\* and retires P only when P's trash mark is at or below every answer's
\* catalog sequence. Otherwise the pass ends and a later pass tries again.
\*
\* Device B holds X under one holder at a time: none, a kept block in its
\* PendingStore's memory that references the stored X, a pin, one of two
\* open stages, or a named root of the Space's bucket. B puts X under a stage,
\* which marks it dirty; a dedup probe through a view of B's catalog clears
\* the marker, uploading X unless the view holds X in P. Any other move
\* between holders, such as a root landing on a staged X, a root moving on
\* while a pin or a kept tree still references X, a proof hold moving X from
\* one stage to another, or a pin or stage ending after another holder took
\* X, carries X without a put or a probe, as a write over a pinned base
\* does. B takes a view at its pulled catalog sequence and may keep it while
\* it pulls and while X is written, as a flush pass or the linked lane does
\* (probe-views.go).
\*
\* B answers a fence in two steps: it reads the oldest sequence a view it
\* holds or takes later reads, then lists its holders of the Space's blocks.
\* The listing reads one holder at a time, the pins, the stages, the kept
\* blocks and the named roots in that order, so a move during it can carry X
\* from a holder not yet read to one already read. A root move, a stage's
\* release of roots, and a kept block's leaving memory count on B's release
\* count before the old holder lets go. A pin or stage that ends does not
\* count, but cannot end while the listing reads the pins and stages, which
\* it does under one lock. The listing rereads the count at its end: if it
\* changed, B lists again, and after MaxTries listings answers sequence zero,
\* so the pass retires nothing.
\*
\* CatalogPush models the catalog_push sync flag: B applies a received state,
\* and so the fence it answers, only once its pull cursor reaches the state's
\* catalog_sequence. It only restricts when B answers, so the configuration
\* with it off covers the one with it on.
EXTENDS Naturals, Sequences

CONSTANT CatalogPush

VARIABLES head, markSeq, retireSeq, inQ, cursor, hold, marker, uploaded,
          viewSeq, fence, fenceHead, answerX, answerSeq, listPos, moved,
          tries

vars == <<head, markSeq, retireSeq, inQ, cursor, hold, marker, uploaded,
          viewSeq, fence, fenceHead, answerX, answerSeq, listPos, moved,
          tries>>

Holders == {"none", "kept", "pinned", "stageA", "stageB", "rooted"}

\* The order the listing reads the holders in.
Order == <<"pinned", "stageA", "stageB", "kept", "rooted">>

\* The listings a fence answer makes before it gives up on a quiet one.
MaxTries == 2

Init ==
  /\ head = 1 /\ markSeq = 0 /\ retireSeq = 0 /\ inQ = FALSE
  /\ cursor = 1 /\ hold \in {"none", "kept", "pinned"} /\ marker = "none"
  /\ uploaded = FALSE /\ viewSeq = 0
  /\ fence = "none" /\ fenceHead = 0 /\ answerX = FALSE /\ answerSeq = 0
  /\ listPos = 0 /\ moved = FALSE /\ tries = 0

\* B's held view counts P until the view reads P's trash mark or retirement.
ViewHolds == ~(markSeq # 0 /\ viewSeq >= markSeq)
             /\ ~(retireSeq # 0 /\ viewSeq >= retireSeq)

\* probeViews.floor: the oldest held view, else the pulled sequence.
Floor == IF viewSeq # 0 THEN viewSeq ELSE cursor

\* The holders the answer lists: the kept blocks' stored frontier, the pins,
\* the open stages and the named roots.
Listed == {"kept", "pinned", "stageA", "stageB", "rooted"}

\* The variables only the listing changes.
listVars == <<answerX, listPos, moved, tries>>

\* markTrash: P is mostly dead, whatever holds X.
MarkTrash ==
  /\ markSeq = 0
  /\ head' = head + 1 /\ markSeq' = head + 1
  /\ UNCHANGED <<retireSeq, inQ, cursor, hold, marker, uploaded, viewSeq,
                 fence, fenceHead, answerX, answerSeq>>
  /\ UNCHANGED <<listPos, moved, tries>>

\* ReclaimFence of a retiring pass, at least TrashAge after the mark.
PlaceFence ==
  /\ markSeq # 0 /\ retireSeq = 0 /\ fence = "none"
  /\ fence' = "placed" /\ fenceHead' = head
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, marker,
                 uploaded, viewSeq, answerX, answerSeq>>
  /\ UNCHANGED <<listPos, moved, tries>>

\* noteFenceOp reads B's probe floor first.
ReadFloor ==
  /\ fence = "placed"
  /\ CatalogPush => cursor >= fenceHead
  /\ fence' = "reading" /\ answerSeq' = Floor
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, marker,
                 uploaded, viewSeq, fenceHead>>
  /\ UNCHANGED listVars

\* Then it lists B's holders of the Space's blocks, one at a time, after
\* reading the release count.
ListStart ==
  /\ fence = "reading"
  /\ fence' = "listing" /\ answerX' = FALSE /\ listPos' = 1
  /\ moved' = FALSE /\ tries' = tries + 1
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, marker,
                 uploaded, viewSeq, fenceHead, answerSeq>>

ListRead ==
  /\ fence = "listing" /\ listPos <= Len(Order)
  /\ answerX' = (answerX \/ (hold = Order[listPos] /\ hold \in Listed))
  /\ listPos' = listPos + 1
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, marker,
                 uploaded, viewSeq, fence, fenceHead, answerSeq, moved,
                 tries>>

\* At its end it rereads the count: a quiet listing answers, a moved one
\* lists again, and the last moved one answers sequence zero.
ListEnd ==
  /\ fence = "listing" /\ listPos > Len(Order)
  /\ \/ /\ ~moved
        /\ fence' = "answered" /\ tries' = 0
        /\ UNCHANGED answerSeq
     \/ /\ moved /\ tries < MaxTries
        /\ fence' = "reading" /\ UNCHANGED <<answerSeq, tries>>
     \/ /\ moved /\ tries >= MaxTries
        /\ fence' = "answered" /\ answerSeq' = 0 /\ tries' = 0
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, marker,
                 uploaded, viewSeq, fenceHead, answerX, listPos, moved>>

\* sweepTrash: rescueBlocks, then syncTrash with RetirePackIds.
Retire ==
  /\ fence = "answered" /\ answerSeq # 0 /\ markSeq <= answerSeq
  /\ inQ' = (inQ \/ (answerX /\ ~uploaded))
  /\ head' = head + 1 /\ retireSeq' = head + 1 /\ fence' = "none"
  /\ UNCHANGED <<markSeq, cursor, hold, marker, uploaded, viewSeq, fenceHead,
                 answerX, answerSeq>>
  /\ UNCHANGED <<listPos, moved, tries>>

\* sweepTrash leaves P for a later pass: some answer predates the mark.
Wait ==
  /\ fence = "answered" /\ ~(answerSeq # 0 /\ markSeq <= answerSeq)
  /\ fence' = "none"
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, marker,
                 uploaded, viewSeq, fenceHead, answerX, answerSeq>>
  /\ UNCHANGED <<listPos, moved, tries>>

\* PullNow: B's cursor reaches the catalog head. A held view stays put.
Pull ==
  /\ cursor < head /\ cursor' = head
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, hold, marker, uploaded,
                 viewSeq, fence, fenceHead, answerX, answerSeq>>
  /\ UNCHANGED <<listPos, moved, tries>>

\* probeViews.acquire at the start of a flush or linked lane pass.
TakeView ==
  /\ viewSeq = 0 /\ viewSeq' = cursor
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, marker,
                 uploaded, fence, fenceHead, answerX, answerSeq>>
  /\ UNCHANGED <<listPos, moved, tries>>

\* A pass that probed nothing releases its view.
DropView ==
  /\ viewSeq # 0 /\ marker # "dirty" /\ viewSeq' = 0
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, marker,
                 uploaded, fence, fenceHead, answerX, answerSeq>>
  /\ UNCHANGED <<listPos, moved, tries>>

\* A put under a stage stores X and marks it dirty.
Stage ==
  /\ hold = "none" /\ hold' = "stageA" /\ marker' = "dirty"
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, uploaded, viewSeq,
                 fence, fenceHead, answerX, answerSeq>>
  /\ UNCHANGED <<listPos, moved, tries>>

\* filterDuplicateDirtyBlocks then cleanupDirtyCandidates, or an upload,
\* through the held view, which the pass then releases.
Probe ==
  /\ marker = "dirty" /\ viewSeq # 0 /\ marker' = "clean"
  /\ uploaded' = (uploaded \/ ~ViewHolds) /\ viewSeq' = 0
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, fence,
                 fenceHead, answerX, answerSeq>>
  /\ UNCHANGED <<listPos, moved, tries>>

\* The pins and stages the listing reads under one lock.
LeasedLocked == fence = "listing" /\ listPos \in 2..3

\* X moves to another holder with no put and no probe, through a release
\* that counts before the old holder lets go: a root moves, a stage releases
\* roots, or a kept block leaves memory, or a root lands on X.
Move ==
  /\ hold # "none"
  /\ \E h \in Holders \ {"none", hold} :
       /\ h = "rooted" \/ hold \in {"rooted", "stageA", "stageB", "kept"}
       /\ hold' = h
  /\ moved' = (moved \/ fence = "listing")
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, marker, uploaded,
                 viewSeq, fence, fenceHead, answerX, answerSeq, listPos,
                 tries>>

\* A pin or stage ends after another holder took X. It does not count, and
\* waits while the listing holds the lock over the pins and stages.
End ==
  /\ hold \in {"pinned", "stageA", "stageB"} /\ ~LeasedLocked
  /\ \E h \in Holders \ {"none", hold} : hold' = h
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, marker, uploaded,
                 viewSeq, fence, fenceHead, answerX, answerSeq, listPos,
                 moved, tries>>

Next == MarkTrash \/ PlaceFence \/ ReadFloor \/ ListStart \/ ListRead
        \/ ListEnd \/ Retire \/ Wait \/ Pull \/ TakeView \/ DropView
        \/ Stage \/ Probe \/ Move \/ End

Spec == Init /\ [][Next]_vars

TypeOK == hold \in Holders /\ marker \in {"none", "dirty", "clean"}
          /\ tries \in 0..MaxTries

\* A root names only blocks some cloud pack holds, or that B's dirty marker
\* or A's rescue still uploads.
RootedBlockHeld ==
  hold = "rooted" => (retireSeq = 0 \/ inQ \/ uploaded \/ marker = "dirty")
=============================================================================

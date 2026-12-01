---------------------------- MODULE ReclaimRace ----------------------------
\* Pack reclaim against a writer that holds a block outside its named roots.
\* One block X sits in pack P on the cloud. Device A runs reclaim passes
\* (sync-reclaim.go): markTrash moves P to the trash at a new catalog
\* sequence, then a later pass places a fence (storage-fence.go), takes the
\* writers' answers, rescues every live block held by no other current pack,
\* and retires P only when P's trash mark is at or below every answer's
\* catalog sequence. Otherwise the pass ends and a later pass tries again.
\*
\* Device B holds X under one holder at a time: none, an open stage, a pin,
\* or a named root of the Space's bucket. B puts X under a stage, which marks
\* it dirty; a dedup probe through a view of B's catalog clears the marker,
\* uploading X unless the view holds X in P. A root then references the
\* staged X without a put. B may also hold an X it stored long ago under a
\* pin alone, after its root moved on, and reference it again from a new
\* root without a put or a probe, as a write over a pinned base does. B takes
\* a view at its pulled catalog sequence and may keep it while it pulls and
\* while X is written, as a flush pass or the linked lane does
\* (probe-views.go).
\*
\* B answers a fence in two steps: it reads the oldest sequence a view it
\* holds or takes later reads, then lists its holders of the Space's blocks.
\* A move from a stage or pin to a root lands the root before the stage or
\* pin is released, and the listing reads the stages and pins before the
\* named roots, so one atomic List step stands for the listing.
\*
\* CatalogPush models the catalog_push sync flag: B applies a received state,
\* and so the fence it answers, only once its pull cursor reaches the state's
\* catalog_sequence. It only restricts when B answers, so the configuration
\* with it off covers the one with it on.
EXTENDS Naturals

CONSTANT CatalogPush

VARIABLES head, markSeq, retireSeq, inQ, cursor, hold, marker, uploaded,
          viewSeq, fence, fenceHead, answerX, answerSeq

vars == <<head, markSeq, retireSeq, inQ, cursor, hold, marker, uploaded,
          viewSeq, fence, fenceHead, answerX, answerSeq>>

Holders == {"none", "staged", "pinned", "rooted"}

Init ==
  /\ head = 1 /\ markSeq = 0 /\ retireSeq = 0 /\ inQ = FALSE
  /\ cursor = 1 /\ hold \in {"none", "pinned"} /\ marker = "none"
  /\ uploaded = FALSE /\ viewSeq = 0
  /\ fence = "none" /\ fenceHead = 0 /\ answerX = FALSE /\ answerSeq = 0

\* B's held view counts P until the view reads P's trash mark or retirement.
ViewHolds == ~(markSeq # 0 /\ viewSeq >= markSeq)
             /\ ~(retireSeq # 0 /\ viewSeq >= retireSeq)

\* probeViews.floor: the oldest held view, else the pulled sequence.
Floor == IF viewSeq # 0 THEN viewSeq ELSE cursor

\* The answer's holders: the named roots, the open stages and the pins.
Listed == hold \in {"staged", "pinned", "rooted"}

\* markTrash: P is mostly dead, whatever holds X.
MarkTrash ==
  /\ markSeq = 0
  /\ head' = head + 1 /\ markSeq' = head + 1
  /\ UNCHANGED <<retireSeq, inQ, cursor, hold, marker, uploaded, viewSeq,
                 fence, fenceHead, answerX, answerSeq>>

\* ReclaimFence of a retiring pass, at least TrashAge after the mark.
PlaceFence ==
  /\ markSeq # 0 /\ retireSeq = 0 /\ fence = "none"
  /\ fence' = "placed" /\ fenceHead' = head
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, marker,
                 uploaded, viewSeq, answerX, answerSeq>>

\* noteFenceOp reads B's probe floor first.
ReadFloor ==
  /\ fence = "placed"
  /\ CatalogPush => cursor >= fenceHead
  /\ fence' = "reading" /\ answerSeq' = Floor
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, marker,
                 uploaded, viewSeq, fenceHead, answerX>>

\* Then it lists B's holders of the Space's blocks and answers.
List ==
  /\ fence = "reading"
  /\ fence' = "answered" /\ answerX' = Listed
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, marker,
                 uploaded, viewSeq, fenceHead, answerSeq>>

\* sweepTrash: rescueBlocks, then syncTrash with RetirePackIds.
Retire ==
  /\ fence = "answered" /\ answerSeq # 0 /\ markSeq <= answerSeq
  /\ inQ' = (inQ \/ (answerX /\ ~uploaded))
  /\ head' = head + 1 /\ retireSeq' = head + 1 /\ fence' = "none"
  /\ UNCHANGED <<markSeq, cursor, hold, marker, uploaded, viewSeq, fenceHead,
                 answerX, answerSeq>>

\* sweepTrash leaves P for a later pass: some answer predates the mark.
Wait ==
  /\ fence = "answered" /\ ~(answerSeq # 0 /\ markSeq <= answerSeq)
  /\ fence' = "none"
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, marker,
                 uploaded, viewSeq, fenceHead, answerX, answerSeq>>

\* PullNow: B's cursor reaches the catalog head. A held view stays put.
Pull ==
  /\ cursor < head /\ cursor' = head
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, hold, marker, uploaded,
                 viewSeq, fence, fenceHead, answerX, answerSeq>>

\* probeViews.acquire at the start of a flush or linked lane pass.
TakeView ==
  /\ viewSeq = 0 /\ viewSeq' = cursor
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, marker,
                 uploaded, fence, fenceHead, answerX, answerSeq>>

\* A pass that probed nothing releases its view.
DropView ==
  /\ viewSeq # 0 /\ marker # "dirty" /\ viewSeq' = 0
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, marker,
                 uploaded, fence, fenceHead, answerX, answerSeq>>

\* A put under a stage stores X and marks it dirty.
Stage ==
  /\ hold = "none" /\ hold' = "staged" /\ marker' = "dirty"
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, uploaded, viewSeq,
                 fence, fenceHead, answerX, answerSeq>>

\* filterDuplicateDirtyBlocks then cleanupDirtyCandidates, or an upload,
\* through the held view, which the pass then releases.
Probe ==
  /\ marker = "dirty" /\ viewSeq # 0 /\ marker' = "clean"
  /\ uploaded' = (uploaded \/ ~ViewHolds) /\ viewSeq' = 0
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, hold, fence,
                 fenceHead, answerX, answerSeq>>

\* A root lands on the staged or pinned X, with no put and no probe.
Land ==
  /\ hold \in {"staged", "pinned"} /\ hold' = "rooted"
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, marker, uploaded,
                 viewSeq, fence, fenceHead, answerX, answerSeq>>

\* The root moves on while a pin, such as a writer's base, still holds X.
Unroot ==
  /\ hold = "rooted" /\ hold' = "pinned"
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, marker, uploaded,
                 viewSeq, fence, fenceHead, answerX, answerSeq>>

Next == MarkTrash \/ PlaceFence \/ ReadFloor \/ List \/ Retire \/ Wait
        \/ Pull \/ TakeView \/ DropView \/ Stage \/ Probe \/ Land \/ Unroot

Spec == Init /\ [][Next]_vars

TypeOK == hold \in Holders /\ marker \in {"none", "dirty", "clean"}

\* A root names only blocks some cloud pack holds, or that B's dirty marker
\* or A's rescue still uploads.
RootedBlockHeld ==
  hold = "rooted" => (retireSeq = 0 \/ inQ \/ uploaded \/ marker = "dirty")
=============================================================================

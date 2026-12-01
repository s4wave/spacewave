---------------------------- MODULE ReclaimRace ----------------------------
\* Pack reclaim against an upload dedup probe. One block X sits in pack P on
\* the cloud. Device A runs reclaim passes (sync-reclaim.go): markTrash moves
\* P to the trash at a new catalog sequence, then a later pass places a fence
\* (storage-fence.go), takes the writers' answers, rescues every live block
\* held by no other current pack, and retires P only when P's trash mark is
\* at or below every answer's catalog sequence. Otherwise the pass ends and a
\* later pass tries again.
\*
\* Device B writes X, probes a dedup view of its catalog for X, clears the
\* dirty marker when its view holds X, and publishes a head naming X. B takes
\* a view at its pulled catalog sequence and may keep it while it pulls and
\* while X is written, as a flush pass or the linked lane does
\* (probe-views.go). B answers a fence with the oldest sequence a view it
\* holds or takes later reads.
\*
\* CatalogPush models the catalog_push sync flag: B applies a received state,
\* and so the fence it answers, only once its pull cursor reaches the state's
\* catalog_sequence. It only restricts when B answers, so the configuration
\* with it off covers the one with it on.
EXTENDS Naturals

CONSTANT CatalogPush

VARIABLES head, markSeq, retireSeq, inQ, cursor, b, uploaded, viewSeq,
          fence, fenceHead, answerX, answerSeq

vars == <<head, markSeq, retireSeq, inQ, cursor, b, uploaded, viewSeq,
          fence, fenceHead, answerX, answerSeq>>

Init ==
  /\ head = 1 /\ markSeq = 0 /\ retireSeq = 0 /\ inQ = FALSE
  /\ cursor = 1 /\ b = "idle" /\ uploaded = FALSE /\ viewSeq = 0
  /\ fence = "none" /\ fenceHead = 0 /\ answerX = FALSE /\ answerSeq = 0

\* B's held view counts P until the view reads P's trash mark or retirement.
ViewHolds == ~(markSeq # 0 /\ viewSeq >= markSeq)
             /\ ~(retireSeq # 0 /\ viewSeq >= retireSeq)

\* probeViews.floor: the oldest held view, else the pulled sequence.
Floor == IF viewSeq # 0 THEN viewSeq ELSE cursor

\* markTrash: X is dead at A's fence, so B has not written it yet.
MarkTrash ==
  /\ markSeq = 0 /\ b = "idle"
  /\ head' = head + 1 /\ markSeq' = head + 1
  /\ UNCHANGED <<retireSeq, inQ, cursor, b, uploaded, viewSeq, fence,
                 fenceHead, answerX, answerSeq>>

\* ReclaimFence of a retiring pass, at least TrashAge after the mark.
PlaceFence ==
  /\ markSeq # 0 /\ retireSeq = 0 /\ fence = "none"
  /\ fence' = "placed" /\ fenceHead' = head
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, b, uploaded, viewSeq,
                 answerX, answerSeq>>

\* noteFenceOp: B reads its probe floor, then answers with every root it
\* holds.
Answer ==
  /\ fence = "placed"
  /\ CatalogPush => cursor >= fenceHead
  /\ fence' = "answered" /\ answerX' = (b # "idle")
  /\ answerSeq' = Floor
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, b, uploaded, viewSeq,
                 fenceHead>>

\* sweepTrash: rescueBlocks, then syncTrash with RetirePackIds.
Retire ==
  /\ fence = "answered" /\ answerSeq # 0 /\ markSeq <= answerSeq
  /\ inQ' = (inQ \/ (answerX /\ ~uploaded))
  /\ head' = head + 1 /\ retireSeq' = head + 1 /\ fence' = "none"
  /\ UNCHANGED <<markSeq, cursor, b, uploaded, viewSeq, fenceHead, answerX,
                 answerSeq>>

\* sweepTrash leaves P for a later pass: some answer predates the mark.
Wait ==
  /\ fence = "answered" /\ ~(answerSeq # 0 /\ markSeq <= answerSeq)
  /\ fence' = "none"
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, b, uploaded, viewSeq,
                 fenceHead, answerX, answerSeq>>

\* PullNow: B's cursor reaches the catalog head. A held view stays put.
Pull ==
  /\ cursor < head /\ cursor' = head
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, b, uploaded, viewSeq, fence,
                 fenceHead, answerX, answerSeq>>

\* probeViews.acquire at the start of a flush or linked lane pass.
TakeView ==
  /\ viewSeq = 0 /\ viewSeq' = cursor
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, b, uploaded, fence,
                 fenceHead, answerX, answerSeq>>

\* A pass that probed nothing releases its view.
DropView ==
  /\ viewSeq # 0 /\ b # "dirty" /\ viewSeq' = 0
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, b, uploaded, fence,
                 fenceHead, answerX, answerSeq>>

Write ==
  /\ b = "idle" /\ b' = "dirty"
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, uploaded, viewSeq,
                 fence, fenceHead, answerX, answerSeq>>

\* filterDuplicateDirtyBlocks then cleanupDirtyCandidates, or an upload,
\* through the held view, which the pass then releases.
Probe ==
  /\ b = "dirty" /\ viewSeq # 0 /\ b' = "clean"
  /\ uploaded' = ~ViewHolds /\ viewSeq' = 0
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, fence, fenceHead,
                 answerX, answerSeq>>

Publish ==
  /\ b = "clean" /\ b' = "published"
  /\ UNCHANGED <<head, markSeq, retireSeq, inQ, cursor, uploaded, viewSeq,
                 fence, fenceHead, answerX, answerSeq>>

Next == MarkTrash \/ PlaceFence \/ Answer \/ Retire \/ Wait \/ Pull
        \/ TakeView \/ DropView \/ Write \/ Probe \/ Publish

Spec == Init /\ [][Next]_vars

\* A published head names only blocks some cloud pack holds.
PublishedBlockHeld ==
  b = "published" => (retireSeq = 0 \/ inQ \/ uploaded)
=============================================================================

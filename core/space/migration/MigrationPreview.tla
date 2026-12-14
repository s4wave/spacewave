---------------------------- MODULE MigrationPreview ----------------------------
\* MigrationPreview models how core/space/migration plans a Space migration,
\* checks that the plan is still fresh and binds it into a durable journal,
\* while another writer keeps editing both Worlds.
\*
\* The modeled Go:
\*  - Planner.Plan refuses equal source and destination Space IDs. It reads
\*    the source and destination seqnos (GetSeqno) and then scans both
\*    Worlds. It returns a preview whose digest covers its fields, and
\*    returns ErrPlanBlocked together with the preview when a blocker
\*    exists. Plan never writes either World; it discards its rewrites.
\*  - Planner.VerifyFresh reads both seqnos again, scans for the block-store
\*    mapping, and returns ErrStalePlan when either revision differs from the
\*    preview or the digest no longer matches the preview fields.
\*  - NewMigrationJournal refuses a preview whose digest is invalid or whose
\*    result is not PREVIEW_READY with no blockers.
\*
\* Abstraction:
\*  - Each World is one counter. A write bumps the revision and replaces the
\*    content, so content version r is what a scan sees at revision r.
\*    BlockedRevs names the content versions that make the planner report a
\*    blocker, such as an unclassified type or a key collision.
\*  - Each GetSeqno and each World scan is one atomic step. A scan reads one
\*    content version; a scan that tears across a write reads newer content
\*    than its seqno, as a whole-version scan of the later write does.
\*  - The block-store mapping, Space identity, operation and capacity checks
\*    in VerifyFresh are folded into the digest. A caller that edits a
\*    preview, such as one that clears its blockers, is the Tamper step.
\*  - Go has no migration executor, cleanup or rollback yet. The model stops
\*    at the journal, which is the last durable step that exists, so "no
\*    Space or data lost" here means the planner writes nothing and a
\*    journal binds only a ready preview of the current content.
\*  - The caller is the intended one: Plan, then VerifyFresh, then
\*    NewMigrationJournal, re-planning a stale preview at most MaxTries
\*    times. It may ignore ErrPlanBlocked and carry on with the preview it
\*    got, since Plan returns that preview with the error.
\*  - A cancelled context or a failed read ends the attempt at any step.
\*
\* Bounds: Spaces has two IDs; each World takes at most MaxRev writes.
EXTENDS Naturals

CONSTANTS Spaces, MaxRev, MaxTries, BlockedRevs

VARIABLES st, req, pv, vS, vD, srcRev, dstRev, wS, wD, journal, tries

vars == <<st, req, pv, vS, vD, srcRev, dstRev, wS, wD, journal, tries>>

NoPreview == [has |-> FALSE, sRev |-> 0, dRev |-> 0, sCon |-> 0, dCon |-> 0,
              blocked |-> FALSE, dig |-> FALSE, src |-> 0, dst |-> 0]

NoJournal == [has |-> FALSE, sCon |-> 0, dCon |-> 0, vS |-> 0, vD |-> 0,
              src |-> 0, dst |-> 0]

Terminal == {"journaled", "refused", "blocked", "failed", "gaveUp"}

Active == {"start", "seqS", "seqD", "scanS", "scanD", "planned",
           "vSeqS", "vSeqD", "vCheck", "verified", "stale"}

Blocked(c) == c \in BlockedRevs

Init ==
  /\ st = "start"
  /\ req \in [src : Spaces, dst : Spaces]
  /\ pv = NoPreview
  /\ vS = 0 /\ vD = 0
  /\ srcRev = 0 /\ dstRev = 0
  /\ wS = 0 /\ wD = 0
  /\ journal = NoJournal
  /\ tries = 0

\* SrcWrite and DstWrite are the other writer: a user or a sync editing a
\* World while the migration plans.
SrcWrite ==
  /\ srcRev < MaxRev
  /\ srcRev' = srcRev + 1 /\ wS' = wS + 1
  /\ UNCHANGED <<st, req, pv, vS, vD, dstRev, wD, journal, tries>>

DstWrite ==
  /\ dstRev < MaxRev
  /\ dstRev' = dstRev + 1 /\ wD' = wD + 1
  /\ UNCHANGED <<st, req, pv, vS, vD, srcRev, wS, journal, tries>>

\* Begin is Plan's input validation: equal Space IDs are refused.
Begin ==
  /\ st = "start"
  /\ IF req.src = req.dst
       THEN st' = "failed"
       ELSE st' = "seqS"
  /\ pv' = [NoPreview EXCEPT !.has = TRUE, !.src = req.src, !.dst = req.dst]
  /\ UNCHANGED <<req, vS, vD, srcRev, dstRev, wS, wD, journal, tries>>

\* PlanSeqSrc and PlanSeqDst read the revisions the preview records.
PlanSeqSrc ==
  /\ st = "seqS"
  /\ pv' = [pv EXCEPT !.sRev = srcRev]
  /\ st' = "seqD"
  /\ UNCHANGED <<req, vS, vD, srcRev, dstRev, wS, wD, journal, tries>>

PlanSeqDst ==
  /\ st = "seqD"
  /\ pv' = [pv EXCEPT !.dRev = dstRev]
  /\ st' = "scanS"
  /\ UNCHANGED <<req, vS, vD, srcRev, dstRev, wS, wD, journal, tries>>

\* PlanScanSrc and PlanScanDst read the content the preview describes.
PlanScanSrc ==
  /\ st = "scanS"
  /\ pv' = [pv EXCEPT !.sCon = srcRev]
  /\ st' = "scanD"
  /\ UNCHANGED <<req, vS, vD, srcRev, dstRev, wS, wD, journal, tries>>

\* The last scan computes the blockers and the digest; Plan writes nothing.
PlanScanDst ==
  /\ st = "scanD"
  /\ pv' = [pv EXCEPT !.dCon = dstRev,
                      !.blocked = Blocked(pv.sCon) \/ Blocked(dstRev),
                      !.dig = TRUE]
  /\ st' = "planned"
  /\ UNCHANGED <<req, vS, vD, srcRev, dstRev, wS, wD, journal, tries>>

\* StopBlocked is a caller that honours ErrPlanBlocked.
StopBlocked ==
  /\ st = "planned" /\ pv.blocked
  /\ st' = "blocked"
  /\ UNCHANGED <<req, pv, vS, vD, srcRev, dstRev, wS, wD, journal, tries>>

\* VerifySeqSrc and VerifySeqDst are VerifyFresh's revision reads; a caller
\* that ignored ErrPlanBlocked reaches them with a blocked preview too.
VerifySeqSrc ==
  /\ st = "planned"
  /\ vS' = srcRev
  /\ st' = "vSeqD"
  /\ UNCHANGED <<req, pv, vD, srcRev, dstRev, wS, wD, journal, tries>>

VerifySeqDst ==
  /\ st = "vSeqD"
  /\ vD' = dstRev
  /\ st' = "vCheck"
  /\ UNCHANGED <<req, pv, vS, srcRev, dstRev, wS, wD, journal, tries>>

\* VerifyCheck compares both revisions and the digest.
VerifyCheck ==
  /\ st = "vCheck"
  /\ IF vS = pv.sRev /\ vD = pv.dRev /\ pv.dig
       THEN st' = "verified"
       ELSE st' = "stale"
  /\ UNCHANGED <<req, pv, vS, vD, srcRev, dstRev, wS, wD, journal, tries>>

\* Journal is NewMigrationJournal on the verified preview.
Journal ==
  /\ st = "verified"
  /\ IF pv.dig /\ ~pv.blocked
       THEN /\ journal' = [has |-> TRUE, sCon |-> pv.sCon, dCon |-> pv.dCon,
                           vS |-> vS, vD |-> vD, src |-> pv.src, dst |-> pv.dst]
            /\ st' = "journaled"
       ELSE /\ st' = "refused"
            /\ UNCHANGED journal
  /\ UNCHANGED <<req, pv, vS, vD, srcRev, dstRev, wS, wD, tries>>

\* Replan is the caller's answer to ErrStalePlan: plan again, a bounded
\* number of times.
Replan ==
  /\ st = "stale"
  /\ IF tries < MaxTries
       THEN /\ st' = "seqS"
            /\ tries' = tries + 1
            /\ pv' = [NoPreview EXCEPT !.has = TRUE, !.src = req.src, !.dst = req.dst]
       ELSE /\ st' = "gaveUp"
            /\ UNCHANGED <<tries, pv>>
  /\ UNCHANGED <<req, vS, vD, srcRev, dstRev, wS, wD, journal>>

\* Tamper is a caller editing a preview after Plan returned it: clearing its
\* blockers and adopting the current revisions. Any edit breaks the digest.
Tamper ==
  /\ st \in {"planned", "vSeqD", "vCheck", "verified"}
  /\ pv.dig
  /\ pv' = [pv EXCEPT !.blocked = FALSE, !.sRev = srcRev, !.dRev = dstRev,
                      !.dig = FALSE]
  /\ UNCHANGED <<st, req, vS, vD, srcRev, dstRev, wS, wD, journal, tries>>

\* Fail is a cancelled context or a failed read at any step.
Fail ==
  /\ st \in Active
  /\ st' = "failed"
  /\ UNCHANGED <<req, pv, vS, vD, srcRev, dstRev, wS, wD, journal, tries>>

\* Done stutters once the attempt has ended.
Done ==
  /\ st \in Terminal
  /\ UNCHANGED vars

Progress ==
  \/ Begin \/ PlanSeqSrc \/ PlanSeqDst \/ PlanScanSrc \/ PlanScanDst
  \/ VerifySeqSrc \/ VerifySeqDst \/ VerifyCheck \/ Journal \/ Replan

Next ==
  \/ Progress \/ StopBlocked \/ SrcWrite \/ DstWrite \/ Tamper \/ Fail \/ Done

Spec == Init /\ [][Next]_vars /\ WF_vars(Progress)

\* TypeOK bounds every variable.
TypeOK ==
  /\ st \in Terminal \cup Active
  /\ srcRev \in 0..MaxRev /\ dstRev \in 0..MaxRev
  /\ tries \in 0..MaxTries

\* PlannerWritesNothing: every World revision came from the other writer.
PlannerWritesNothing == srcRev = wS /\ dstRev = wD

\* JournalReady: a journal binds content with no blocker.
JournalReady ==
  journal.has => ~Blocked(journal.sCon) /\ ~Blocked(journal.dCon)

\* JournalFresh: the journaled content is what both Worlds held when
\* VerifyFresh read their revisions.
JournalFresh ==
  journal.has => journal.sCon = journal.vS /\ journal.dCon = journal.vD

\* JournalDistinct: a journal never migrates a Space onto itself.
JournalDistinct == journal.has => journal.src # journal.dst

\* NoJournalUnlessJournaled: a refused, blocked, failed or abandoned attempt
\* leaves no journal.
NoJournalUnlessJournaled == journal.has <=> st = "journaled"

\* Finishes: every attempt ends.
Finishes == <>(st \in Terminal)
=============================================================================

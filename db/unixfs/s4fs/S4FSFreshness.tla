---- MODULE S4FSFreshness ----
\* Freshness of the s4fs kernel caches when the served tree changes from
\* outside the mount. S4FSProtocol covers requests, writeback and disconnects.
\*
\* The tree is one root directory with one entry, plus unrelated siblings. A
\* revision holds the entry's version (0 when absent) and the siblings' state.
\* A node's token names its content, and a directory's token covers everything
\* below it, so the root token changes when any revision differs and returns to
\* an earlier value when a writer restores the earlier content.
\*
\* The server arms a change callback on the served root before it reads for any
\* reply. The callback raises an epoch the kernel reads from shared memory,
\* so an unchanged mount validates an open without a request.
\*
\* The kernel keeps:
\*   the root's token and the epoch it was validated at,
\*   the entry's version and the root token it was read under,
\*   and one cached page.
\*
\* Guarantee: an open that starts once the server serves revision R, and a read
\* through that open, returns the entry as of some revision no older than R.
EXTENDS Naturals

CONSTANTS Procs, MaxRev, Vers

None == 99     \* no version or page
NoTok == <<None, 0>>

VARIABLES
  world,     \* newest revision written, 0..MaxRev
  hist,      \* [0..MaxRev -> Vers \X {0, 1}] entry version and sibling state
  served,    \* revision the server reads
  swapping,  \* the server is replacing its root; its reads wait
  armed,     \* a change callback is registered on the served root
  epoch,     \* shared-memory change epoch
  rEpoch,    \* epoch at which the kernel validated the root, 0 when never
  rTok,      \* the root token the kernel holds
  cTok,      \* root token the entry was read under, NoTok when unknown
  cVer,      \* the entry version the kernel holds, None when unknown
  page,      \* version of the cached page, None when absent
  pc,        \* [Procs -> step]
  need,      \* [Procs -> revision served when the open started]
  pEpoch,    \* [Procs -> epoch read before the request was sent]
  pTok,      \* [Procs -> root token of the reply]
  pVer       \* [Procs -> entry version of the reply, or seen by the caller]

vars == <<world, hist, served, swapping, armed, epoch, rEpoch, rTok, cTok,
          cVer, page, pc, need, pEpoch, pTok, pVer>>

server == <<world, hist, served, swapping, armed, epoch>>
kernel == <<rEpoch, rTok, cTok, cVer, page>>
proc == <<need, pEpoch, pTok, pVer>>

Steps == {"idle", "root", "rootSent", "rootArmed", "rootReply",
          "entry", "entrySent", "entryArmed", "entryReply",
          "opened", "pageSent", "pageArmed", "pageReply", "done"}

Init ==
  /\ world = 0
  /\ hist = [r \in 0..MaxRev |-> <<1, 0>>]
  /\ served = 0
  /\ swapping = FALSE
  /\ armed = FALSE
  /\ epoch = 1
  /\ rEpoch = 0
  /\ rTok = NoTok
  /\ cTok = NoTok
  /\ cVer = None
  /\ page = None
  /\ pc = [p \in Procs |-> "idle"]
  /\ need = [p \in Procs |-> 0]
  /\ pEpoch = [p \in Procs |-> 0]
  /\ pTok = [p \in Procs |-> NoTok]
  /\ pVer = [p \in Procs |-> None]

\* An outside writer commits a revision, possibly restoring earlier content.
OutsideWrite ==
  /\ world < MaxRev
  /\ \E v \in Vers, s \in {0, 1} :
       /\ <<v, s>> # hist[world]
       /\ hist' = [r \in 0..MaxRev |-> IF r > world THEN <<v, s>> ELSE hist[r]]
  /\ world' = world + 1
  /\ UNCHANGED <<served, swapping, armed, epoch, kernel, pc, proc>>

\* The server starts replacing its root. The callback raises the epoch while
\* the root is locked, so no reader sees the raised epoch and the old root.
SwapBegin ==
  /\ ~swapping
  /\ served < world
  /\ swapping' = TRUE
  /\ epoch' = IF armed THEN epoch + 1 ELSE epoch
  /\ armed' = FALSE
  /\ UNCHANGED <<world, hist, served, kernel, pc, proc>>

SwapEnd ==
  /\ swapping
  /\ swapping' = FALSE
  /\ served' = world
  /\ UNCHANGED <<world, hist, armed, epoch, kernel, pc, proc>>

\* A command passes its revision fence and opens the entry.
OpenStart(p) ==
  /\ pc[p] = "idle"
  /\ pc' = [pc EXCEPT ![p] = "root"]
  /\ need' = [need EXCEPT ![p] = served]
  /\ UNCHANGED <<server, kernel, pEpoch, pTok, pVer>>

RootHit(p) ==
  /\ pc[p] = "root"
  /\ rEpoch = epoch
  /\ pc' = [pc EXCEPT ![p] = "entry"]
  /\ UNCHANGED <<server, kernel, proc>>

RootSend(p) ==
  /\ pc[p] = "root"
  /\ rEpoch # epoch
  /\ pEpoch' = [pEpoch EXCEPT ![p] = epoch]
  /\ pc' = [pc EXCEPT ![p] = "rootSent"]
  /\ UNCHANGED <<server, kernel, need, pTok, pVer>>

RootArm(p) ==
  /\ pc[p] = "rootSent"
  /\ ~swapping
  /\ armed' = TRUE
  /\ pc' = [pc EXCEPT ![p] = "rootArmed"]
  /\ UNCHANGED <<world, hist, served, swapping, epoch, kernel, proc>>

RootRead(p) ==
  /\ pc[p] = "rootArmed"
  /\ ~swapping
  /\ pTok' = [pTok EXCEPT ![p] = hist[served]]
  /\ pc' = [pc EXCEPT ![p] = "rootReply"]
  /\ UNCHANGED <<server, kernel, need, pEpoch, pVer>>

\* A reply never replaces a validation made at a later epoch.
RootStore(p) ==
  /\ pc[p] = "rootReply"
  /\ rEpoch' = IF pEpoch[p] >= rEpoch THEN pEpoch[p] ELSE rEpoch
  /\ rTok' = IF pEpoch[p] >= rEpoch THEN pTok[p] ELSE rTok
  /\ pc' = [pc EXCEPT ![p] = "entry"]
  /\ UNCHANGED <<server, cTok, cVer, page, proc>>

EntryHit(p) ==
  /\ pc[p] = "entry"
  /\ cTok = rTok
  /\ pVer' = [pVer EXCEPT ![p] = cVer]
  /\ pc' = [pc EXCEPT ![p] = IF cVer = 0 THEN "done" ELSE "opened"]
  /\ UNCHANGED <<server, kernel, need, pEpoch, pTok>>

EntrySend(p) ==
  /\ pc[p] = "entry"
  /\ cTok # rTok
  /\ pc' = [pc EXCEPT ![p] = "entrySent"]
  /\ UNCHANGED <<server, kernel, proc>>

\* The reply carries the entry and its directory's token from one snapshot.
EntryRead(p) ==
  /\ pc[p] = "entrySent"
  /\ ~swapping
  /\ pTok' = [pTok EXCEPT ![p] = hist[served]]
  /\ pVer' = [pVer EXCEPT ![p] = hist[served][1]]
  /\ pc' = [pc EXCEPT ![p] = "entryReply"]
  /\ UNCHANGED <<server, kernel, need, pEpoch>>

\* Dropping the page waits for a page read in flight, which holds its lock.
PageBusy == \E q \in Procs : pc[q] \in {"pageSent", "pageArmed", "pageReply"}

EntryStore(p) ==
  /\ pc[p] = "entryReply"
  /\ (pVer[p] # cVer => ~PageBusy)
  /\ cTok' = pTok[p]
  /\ cVer' = pVer[p]
  /\ page' = IF pVer[p] # cVer THEN None ELSE page
  /\ pc' = [pc EXCEPT ![p] = IF pVer[p] = 0 THEN "done" ELSE "opened"]
  /\ UNCHANGED <<server, rEpoch, rTok, proc>>

PageHit(p) ==
  /\ pc[p] = "opened"
  /\ page # None
  /\ pVer' = [pVer EXCEPT ![p] = page]
  /\ pc' = [pc EXCEPT ![p] = "done"]
  /\ UNCHANGED <<server, kernel, need, pEpoch, pTok>>

PageSend(p) ==
  /\ pc[p] = "opened"
  /\ page = None
  /\ ~PageBusy
  /\ pEpoch' = [pEpoch EXCEPT ![p] = epoch]
  /\ pc' = [pc EXCEPT ![p] = "pageSent"]
  /\ UNCHANGED <<server, kernel, need, pTok, pVer>>

PageArm(p) ==
  /\ pc[p] = "pageSent"
  /\ ~swapping
  /\ armed' = TRUE
  /\ pc' = [pc EXCEPT ![p] = "pageArmed"]
  /\ UNCHANGED <<world, hist, served, swapping, epoch, kernel, proc>>

\* A page of an entry removed meanwhile fails, which ends the read.
PageRead(p) ==
  /\ pc[p] = "pageArmed"
  /\ ~swapping
  /\ pVer' = [pVer EXCEPT ![p] = hist[served][1]]
  /\ pc' = [pc EXCEPT ![p] = IF hist[served][1] = 0 THEN "done" ELSE "pageReply"]
  /\ UNCHANGED <<server, kernel, need, pEpoch, pTok>>

\* A page of another version than the kernel holds makes the entry unknown, so
\* the next open asks again even if the old content returns.
PageStore(p) ==
  /\ pc[p] = "pageReply"
  /\ (pVer[p] = cVer \/ pEpoch[p] = epoch)
  /\ page' = pVer[p]
  /\ cVer' = IF pVer[p] = cVer THEN cVer ELSE None
  /\ cTok' = IF pVer[p] = cVer THEN cTok ELSE NoTok
  /\ pc' = [pc EXCEPT ![p] = "done"]
  /\ UNCHANGED <<server, rEpoch, rTok, proc>>

\* The served root changed since the request, so another caller may already
\* hold a newer validation. The read asks again.
PageRetry(p) ==
  /\ pc[p] = "pageReply"
  /\ pVer[p] # cVer
  /\ pEpoch[p] # epoch
  /\ pEpoch' = [pEpoch EXCEPT ![p] = epoch]
  /\ pc' = [pc EXCEPT ![p] = "pageSent"]
  /\ UNCHANGED <<server, kernel, need, pTok, pVer>>

Again(p) ==
  /\ pc[p] = "done"
  /\ pc' = [pc EXCEPT ![p] = "idle"]
  /\ need' = [need EXCEPT ![p] = 0]
  /\ pEpoch' = [pEpoch EXCEPT ![p] = 0]
  /\ pTok' = [pTok EXCEPT ![p] = NoTok]
  /\ pVer' = [pVer EXCEPT ![p] = None]
  /\ UNCHANGED <<server, kernel>>

Next ==
  \/ OutsideWrite
  \/ SwapBegin
  \/ SwapEnd
  \/ \E p \in Procs :
       \/ OpenStart(p)
       \/ RootHit(p)
       \/ RootSend(p)
       \/ RootArm(p)
       \/ RootRead(p)
       \/ RootStore(p)
       \/ EntryHit(p)
       \/ EntrySend(p)
       \/ EntryRead(p)
       \/ EntryStore(p)
       \/ PageHit(p)
       \/ PageSend(p)
       \/ PageArm(p)
       \/ PageRead(p)
       \/ PageStore(p)
       \/ PageRetry(p)
       \/ Again(p)

TypeOK ==
  /\ world \in 0..MaxRev
  /\ served \in 0..world
  /\ swapping \in BOOLEAN
  /\ armed \in BOOLEAN
  /\ epoch \in 1..(MaxRev + 1)
  /\ rEpoch \in 0..epoch
  /\ cVer \in Vers \cup {None}
  /\ page \in Vers \cup {None}
  /\ pc \in [Procs -> Steps]

\* Each caller sees the entry as of a revision no older than its fence.
Fresh ==
  \A p \in Procs :
    pc[p] \in {"opened", "done"} =>
      \E r \in need[p]..served : pVer[p] = hist[r][1]

\* A valid entry names the version its directory's token covers.
TokenCoversEntry ==
  cTok # NoTok => cTok[1] = cVer

\* A root validated at the current epoch is the served root.
ValidRootIsServed ==
  (rEpoch = epoch /\ ~swapping) => rTok = hist[served]
====

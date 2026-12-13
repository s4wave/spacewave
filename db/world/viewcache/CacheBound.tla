---- MODULE CacheBound ----
\* The byte budget of the revision cache: least recently used eviction of
\* the finished values Cache keeps, beside readers, catch-ups and facet
\* refreshes. cache-compute.go claims and finishes values, cache-head.go and
\* cache-compute.go hit them, cache-invalidation.go advances, drops and
\* refreshes facet parts, cache-dependencies.go registers retirement waits,
\* and cache-bound.go charges and evicts.
\*
\* Abstraction: an entry is an id with a name, the revision it was computed
\* at, a size, and the parts it read. A name changes at chosen revisions; an
\* entry holds at s while neither its name nor a part's changed after its
\* revision, through s. Every step under the cache's mtx is one action, and
\* lock = "evict" is the eviction loop that ends the critical section of an
\* insertion, during which only the steps outside the mtx (Await) run. The
\* lists' order is abstracted: Evict takes any unprotected entry, and a
\* protected one only when none is left. Readers behind the cache, key
\* indexes, previous values and Unknown change sets are left out: eviction
\* touches none of their state. Budget = 0 is the unbounded cache.
EXTENDS Naturals, FiniteSets

CONSTANTS Names, Readers, MaxEntries, MaxRevision, Sizes, Budget

VARIABLES
    next,      \* the next entry id
    ename,     \* entry id -> its name
    at,        \* entry id -> the revision it was computed at
    size,      \* entry id -> its charged size
    state,     \* entry id -> "none", "computing" or "finished"
    stale,     \* entry id -> a change passed it while it computed
    parts,     \* entry id -> the entries it read as parts
    held,      \* entry id -> the kept finished entries holding it as a part
    retired,   \* entry id -> a view waits on its retirement
    woken,     \* entries whose retirement ended
    kept,      \* name -> the entry kept, or 0
    charged,   \* the bytes charged to kept finished entries
    onList,    \* the entries eviction may take: the two lists
    world,     \* the World's newest revision
    changedAt, \* name -> the revisions that changed it
    seqno,     \* the cache's watermark
    lock,      \* "free", or "evict" while an insertion evicts under mtx
    pc,        \* reader -> "lookup", "compute", "await" or "done"
    rent,      \* reader -> the entry it waits on
    rseq,      \* reader -> its snapshot revision
    bad,       \* a reader returned a value that did not hold at its revision
    evicted    \* the entries eviction removed

vars == <<next, ename, at, size, state, stale, parts, held, retired, woken,
          kept, charged, onList, world, changedAt, seqno, lock, pc, rent,
          rseq, bad, evicted>>

Ent == 1 .. MaxEntries
Bounded == Budget > 0

RECURSIVE SumSize(_)
SumSize(S) == IF S = {} THEN 0
              ELSE LET x == CHOOSE x \in S : TRUE IN size[x] + SumSize(S \ {x})

Changed(n, a, s) == \E r \in changedAt[n] : a < r /\ r <= s

RECURSIVE Touched(_, _)
Touched(e, s) == Changed(ename[e], at[e], s) \/ \E p \in parts[e] : Touched(p, s)

Holds(e, s) == at[e] <= s /\ ~Touched(e, s)

\* The kept finished entries: the ones charged, indexed and evictable.
KF == ({kept[n] : n \in Names} \ {0}) \cap {e \in Ent : state[e] = "finished"}

\* Leaving: each entry in D stops being kept. Its parts lose a holder, and a
\* part left with none joins the list if the cache keeps it.
LeaveHeld(D) == [p \in Ent |-> held[p] - Cardinality({d \in D \cap KF : p \in parts[d]})]
Freed(D, h, kf) == {p \in UNION {parts[d] : d \in D \cap KF} : h[p] = 0 /\ p \in kf}
Unkept(D) == [n \in Names |-> IF kept[n] \in D THEN 0 ELSE kept[n]]
Woken(D) == woken \cup {d \in D : retired[d]}

AfterInsert(c) == IF Bounded /\ c > Budget THEN "evict" ELSE "free"

Init ==
    /\ next = 1
    /\ ename = [e \in Ent |-> CHOOSE n \in Names : TRUE]
    /\ at = [e \in Ent |-> 0]
    /\ size = [e \in Ent |-> 0]
    /\ state = [e \in Ent |-> "none"]
    /\ stale = [e \in Ent |-> FALSE]
    /\ parts = [e \in Ent |-> {}]
    /\ held = [e \in Ent |-> 0]
    /\ retired = [e \in Ent |-> FALSE]
    /\ woken = {}
    /\ kept = [n \in Names |-> 0]
    /\ charged = 0
    /\ onList = {}
    /\ world = 0
    /\ changedAt = [n \in Names |-> {}]
    /\ seqno = 0
    /\ lock = "free"
    /\ pc = [r \in Readers |-> "lookup"]
    /\ rent = [r \in Readers |-> 0]
    /\ rseq = [r \in Readers |-> 0]
    /\ bad = FALSE
    /\ evicted = {}

\* Get: take the kept value of a name, or claim its computation.
Hit(r, n) ==
    /\ pc[r] = "lookup" /\ lock = "free"
    /\ kept[n] # 0 /\ at[kept[n]] <= seqno
    /\ pc' = [pc EXCEPT ![r] = "await"]
    /\ rent' = [rent EXCEPT ![r] = kept[n]]
    /\ rseq' = [rseq EXCEPT ![r] = seqno]
    /\ UNCHANGED <<next, ename, at, size, state, stale, parts, held, retired,
                   woken, kept, charged, onList, world, changedAt, seqno, lock,
                   bad, evicted>>

Claim(r, n) ==
    /\ pc[r] = "lookup" /\ lock = "free"
    /\ kept[n] = 0 /\ next <= MaxEntries
    /\ LET e == next IN
       /\ next' = next + 1
       /\ ename' = [ename EXCEPT ![e] = n]
       /\ at' = [at EXCEPT ![e] = seqno]
       /\ state' = [state EXCEPT ![e] = "computing"]
       /\ kept' = [kept EXCEPT ![n] = e]
       /\ pc' = [pc EXCEPT ![r] = "compute"]
       /\ rent' = [rent EXCEPT ![r] = e]
       /\ rseq' = [rseq EXCEPT ![r] = seqno]
    /\ UNCHANGED <<size, stale, parts, held, retired, woken, charged, onList,
                   world, changedAt, seqno, lock, bad, evicted>>

\* A computation reads parts that hold at its revision.
PartCandidates(e) ==
    {p \in Ent : p < e /\ state[p] = "finished" /\ ename[p] # ename[e]
                 /\ ~stale[p] /\ Holds(p, at[e])}

\* Get after evaluate: check the changes since the claim, then keep and
\* charge the value, take its parts off the list, and evict while over.
Finish(r) ==
    /\ pc[r] = "compute" /\ lock = "free"
    /\ LET e == rent[r]
           n == ename[e]
       IN \E P \in SUBSET PartCandidates(e), s \in Sizes :
          LET touched == Changed(n, at[e], seqno) \/ \E p \in P : Touched(p, seqno)
          IN
          /\ parts' = [parts EXCEPT ![e] = P]
          /\ size' = [size EXCEPT ![e] = s]
          /\ state' = [state EXCEPT ![e] = "finished"]
          /\ pc' = [pc EXCEPT ![r] = "await"]
          /\ IF kept[n] = e /\ ~touched
             THEN /\ charged' = charged + s
                  /\ held' = [p \in Ent |-> IF p \in P THEN held[p] + 1 ELSE held[p]]
                  /\ onList' = (onList \ P) \cup {e}
                  /\ lock' = AfterInsert(charged + s)
                  /\ UNCHANGED <<stale, kept>>
             ELSE /\ stale' = [stale EXCEPT ![e] = touched]
                  /\ kept' = IF kept[n] = e THEN [kept EXCEPT ![n] = 0] ELSE kept
                  /\ UNCHANGED <<charged, held, onList, lock>>
    /\ UNCHANGED <<next, ename, at, retired, woken, world, changedAt, seqno,
                   rent, rseq, bad, evicted>>

\* entry.await outside the mtx, while eviction may run: a stale value is
\* claimed again, any other is returned.
Await(r) ==
    /\ pc[r] = "await" /\ state[rent[r]] = "finished"
    /\ IF stale[rent[r]]
       THEN /\ pc' = [pc EXCEPT ![r] = "lookup"]
            /\ UNCHANGED bad
       ELSE /\ pc' = [pc EXCEPT ![r] = "done"]
            /\ bad' = (bad \/ ~Holds(rent[r], rseq[r]))
    /\ UNCHANGED <<next, ename, at, size, state, stale, parts, held, retired,
                   woken, kept, charged, onList, world, changedAt, seqno, lock,
                   rent, rseq, evicted>>

Again(r) ==
    /\ pc[r] = "done"
    /\ pc' = [pc EXCEPT ![r] = "lookup"]
    /\ UNCHANGED <<next, ename, at, size, state, stale, parts, held, retired,
                   woken, kept, charged, onList, world, changedAt, seqno, lock,
                   rent, rseq, bad, evicted>>

Change(n) ==
    /\ world < MaxRevision
    /\ world' = world + 1
    /\ changedAt' = [changedAt EXCEPT ![n] = @ \cup {world + 1}]
    /\ UNCHANGED <<next, ename, at, size, state, stale, parts, held, retired,
                   woken, kept, charged, onList, seqno, lock, pc, rent, rseq,
                   bad, evicted>>

\* Advance: drop every kept finished value the changes touched. A value
\* still computing checks the changes when it finishes.
Advance ==
    /\ lock = "free" /\ seqno < world
    /\ LET D == {e \in KF : Touched(e, world)}
           h == LeaveHeld(D)
       IN /\ kept' = Unkept(D)
          /\ held' = h
          /\ charged' = charged - SumSize(D)
          /\ onList' = (onList \ D) \cup Freed(D, h, KF \ D)
          /\ woken' = Woken(D)
    /\ seqno' = world
    /\ UNCHANGED <<next, ename, at, size, state, stale, parts, retired, world,
                   changedAt, lock, pc, rent, rseq, bad, evicted>>

\* refreshFacets and dropTouchedLocked: a touched part some kept value
\* reads is computed again at the newest revision and kept in its place.
\* The parents whose facet changed drop; the others read the new part.
Refresh(p) ==
    /\ lock = "free" /\ p \in KF /\ held[p] > 0
    /\ Touched(p, world) /\ next <= MaxEntries
    /\ LET q == next
           Par == {e \in KF : p \in parts[e]}
       IN \E C \in SUBSET Par, s \in Sizes :
          LET D == {p} \cup C
              Rep == Par \ C
              h == LeaveHeld(D)
              h2 == [x \in Ent |-> IF x = p THEN h[x] - Cardinality(Rep)
                                   ELSE IF x = q THEN Cardinality(Rep)
                                   ELSE h[x]]
              c == charged - SumSize(D) + s
          IN
          /\ next' = next + 1
          /\ ename' = [ename EXCEPT ![q] = ename[p]]
          /\ at' = [at EXCEPT ![q] = world]
          /\ size' = [size EXCEPT ![q] = s]
          /\ state' = [state EXCEPT ![q] = "finished"]
          /\ parts' = [e \in Ent |-> IF e \in Rep THEN (parts[e] \ {p}) \cup {q}
                                     ELSE parts[e]]
          /\ kept' = [Unkept(D) EXCEPT ![ename[p]] = q]
          /\ held' = h2
          /\ charged' = c
          /\ onList' = (onList \ D) \cup Freed(D, h, KF \ D)
                       \cup (IF Rep = {} THEN {q} ELSE {})
          /\ woken' = Woken(D)
          /\ lock' = AfterInsert(c)
    /\ UNCHANGED <<stale, retired, world, changedAt, seqno, pc, rent, rseq,
                   bad, evicted>>

\* retirement: a view waits on a kept finished value in place of its reads.
Register(e) ==
    /\ lock = "free" /\ e \in KF /\ ~retired[e]
    /\ retired' = [retired EXCEPT ![e] = TRUE]
    /\ UNCHANGED <<next, ename, at, size, state, stale, parts, held, woken,
                   kept, charged, onList, world, changedAt, seqno, lock, pc,
                   rent, rseq, bad, evicted>>

\* evictLocked: remove the least recently used unprotected entry, or a
\* protected one when none is left, while over the budget.
Evict ==
    /\ lock = "evict" /\ charged > Budget /\ onList # {}
    /\ LET Ord == {e \in onList : ~retired[e]}
       IN \E v \in (IF Ord # {} THEN Ord ELSE onList) :
          LET D == {v}
              h == LeaveHeld(D)
          IN /\ kept' = Unkept(D)
             /\ held' = h
             /\ charged' = charged - size[v]
             /\ onList' = (onList \ D) \cup Freed(D, h, KF \ D)
             /\ woken' = Woken(D)
             /\ evicted' = evicted \cup D
    /\ UNCHANGED <<next, ename, at, size, state, stale, parts, retired, world,
                   changedAt, seqno, lock, pc, rent, rseq, bad>>

EvictDone ==
    /\ lock = "evict" /\ (charged <= Budget \/ onList = {})
    /\ lock' = "free"
    /\ UNCHANGED <<next, ename, at, size, state, stale, parts, held, retired,
                   woken, kept, charged, onList, world, changedAt, seqno, pc,
                   rent, rseq, bad, evicted>>

Next ==
    \/ \E r \in Readers, n \in Names : Hit(r, n) \/ Claim(r, n)
    \/ \E r \in Readers : Finish(r) \/ Await(r) \/ Again(r)
    \/ \E n \in Names : Change(n)
    \/ Advance
    \/ \E p \in Ent : Refresh(p)
    \/ \E e \in Ent : Register(e)
    \/ Evict \/ EvictDone

Spec == Init /\ [][Next]_vars

\* Every value a reader returns holds at its snapshot revision.
ReturnsHeld == ~bad

\* Only finished values are on the lists, so a computation is never evicted,
\* and exactly the kept finished values no kept value holds as a part.
ListExact == onList = {e \in KF : held[e] = 0}

\* Each count of holders matches the kept finished values reading the entry.
HeldExact == \A p \in Ent : held[p] = Cardinality({e \in KF : p \in parts[e]})

ChargedExact == charged = SumSize(KF)

\* Outside an insertion, the charge is within the budget unless nothing is
\* left to evict.
WithinBudget == (Bounded /\ lock = "free") => (charged <= Budget \/ onList = {})

\* A view waiting on a value's retirement wakes once the cache stops keeping it.
RetiredWake == \A e \in Ent : (retired[e] /\ e \notin KF) => e \in woken

\* The unbounded cache evicts nothing.
UnboundedKeeps == ~Bounded => evicted = {}

Safety == ReturnsHeld /\ ListExact /\ HeldExact /\ ChargedExact
          /\ WithinBudget /\ RetiredWake /\ UnboundedKeeps

\* Eviction leaves the watermark alone: it never runs beside a catch-up.
EvictKeepsSeqno == [][lock = "evict" => seqno' = seqno]_vars
====

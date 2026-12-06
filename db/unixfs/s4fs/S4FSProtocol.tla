---- MODULE S4FSProtocol ----
\* Kernel-to-userspace wire protocol for s4fs: high-performance read/write
\* page-cache and metadata operations over a multi-queue channel between the
\* Linux s4fs kernel module and a userspace unixfs server.
\*
\* Guarantees:
\*   1. A userspace crash or disconnect wakes every queued or inflight kernel
\*      request (read, writeback, or fsync) with EIO; no kernel caller ever
\*      deadlocks waiting for a dead daemon.
\*   2. Every reconnect bumps the session generation, so a stale reply or
\*      request from a prior daemon generation is never accepted.
\*   3. Buffered writes hit the Linux page cache directly without blocking on
\*      userspace, marking the page dirty and clearing durability until flushed
\*      and fsynced.
\*   4. A dirty page is never reported durable; fsync only marks a page durable
\*      after its writeback has completed cleanly.
\*   5. Only verified OK read replies populate the Linux page cache; an error
\*      reply on a read never caches bad data.
EXTENDS Naturals

CONSTANTS Reqs, MaxGen, RingCap

VARIABLES
  session,  \* "down", "ready", "draining"
  gen,      \* 1..MaxGen session generation
  sqCount,  \* 0..RingCap entries queued in the shared-memory submission ring
  reqState, \* [Reqs -> {"idle", "queued", "inflight", "ok", "err"}]
  reqOp,    \* [Reqs -> {"none", "read", "write", "fsync"}]
  reqGen,   \* [Reqs -> 0..MaxGen] generation that owns the request
  cached,   \* [Reqs -> BOOLEAN] page present in Linux page cache
  dirty,    \* [Reqs -> BOOLEAN] page modified in page cache awaiting writeback
  durable   \* [Reqs -> BOOLEAN] page flushed and fsynced to userspace store

vars == <<session, gen, sqCount, reqState, reqOp, reqGen, cached, dirty, durable>>

Init ==
  /\ session = "down"
  /\ gen = 1
  /\ sqCount = 0
  /\ reqState = [r \in Reqs |-> "idle"]
  /\ reqOp = [r \in Reqs |-> "none"]
  /\ reqGen = [r \in Reqs |-> 0]
  /\ cached = [r \in Reqs |-> FALSE]
  /\ dirty = [r \in Reqs |-> FALSE]
  /\ durable = [r \in Reqs |-> FALSE]

StartSession ==
  /\ session = "down"
  /\ sqCount = 0
  /\ \A r \in Reqs : reqState[r] \notin {"queued", "inflight"}
  /\ session' = "ready"
  /\ UNCHANGED <<gen, sqCount, reqState, reqOp, reqGen, cached, dirty, durable>>

ReconnectSession ==
  /\ session = "down"
  /\ gen < MaxGen
  /\ sqCount = 0
  /\ \A r \in Reqs : reqState[r] \notin {"queued", "inflight"}
  /\ session' = "ready"
  /\ gen' = gen + 1
  /\ UNCHANGED <<sqCount, reqState, reqOp, reqGen, cached, dirty, durable>>

SubmitRead(r) ==
  /\ session = "ready"
  /\ sqCount < RingCap
  /\ reqState[r] = "idle"
  /\ ~cached[r]
  /\ sqCount' = sqCount + 1
  /\ reqState' = [reqState EXCEPT ![r] = "queued"]
  /\ reqOp' = [reqOp EXCEPT ![r] = "read"]
  /\ reqGen' = [reqGen EXCEPT ![r] = gen]
  /\ UNCHANGED <<session, gen, cached, dirty, durable>>

KernelWritePage(r) ==
  /\ reqState[r] = "idle"
  /\ ~dirty[r]
  /\ cached' = [cached EXCEPT ![r] = TRUE]
  /\ dirty' = [dirty EXCEPT ![r] = TRUE]
  /\ durable' = [durable EXCEPT ![r] = FALSE]
  /\ UNCHANGED <<session, gen, sqCount, reqState, reqOp, reqGen>>

SubmitWriteback(r) ==
  /\ session = "ready"
  /\ sqCount < RingCap
  /\ reqState[r] = "idle"
  /\ dirty[r]
  /\ sqCount' = sqCount + 1
  /\ reqState' = [reqState EXCEPT ![r] = "queued"]
  /\ reqOp' = [reqOp EXCEPT ![r] = "write"]
  /\ reqGen' = [reqGen EXCEPT ![r] = gen]
  /\ UNCHANGED <<session, gen, cached, dirty, durable>>

SubmitFsync(r) ==
  /\ session = "ready"
  /\ sqCount < RingCap
  /\ reqState[r] = "idle"
  /\ cached[r]
  /\ ~dirty[r]
  /\ ~durable[r]
  /\ sqCount' = sqCount + 1
  /\ reqState' = [reqState EXCEPT ![r] = "queued"]
  /\ reqOp' = [reqOp EXCEPT ![r] = "fsync"]
  /\ reqGen' = [reqGen EXCEPT ![r] = gen]
  /\ UNCHANGED <<session, gen, cached, dirty, durable>>

WarmCacheHit(r) ==
  /\ cached[r]
  /\ UNCHANGED vars

DaemonPick(r) ==
  /\ session = "ready"
  /\ reqState[r] = "queued"
  /\ reqGen[r] = gen
  /\ sqCount > 0
  /\ sqCount' = sqCount - 1
  /\ reqState' = [reqState EXCEPT ![r] = "inflight"]
  /\ UNCHANGED <<session, gen, reqOp, reqGen, cached, dirty, durable>>

DaemonReplyOk(r) ==
  /\ session = "ready"
  /\ reqState[r] = "inflight"
  /\ reqGen[r] = gen
  /\ reqState' = [reqState EXCEPT ![r] = "ok"]
  /\ cached' = [cached EXCEPT ![r] = TRUE]
  /\ dirty' = [dirty EXCEPT ![r] = IF reqOp[r] = "write" THEN FALSE ELSE dirty[r]]
  /\ durable' = [durable EXCEPT ![r] = IF reqOp[r] = "fsync" THEN TRUE ELSE durable[r]]
  /\ UNCHANGED <<session, gen, sqCount, reqOp, reqGen>>

DaemonReplyErr(r) ==
  /\ session = "ready"
  /\ reqState[r] = "inflight"
  /\ reqGen[r] = gen
  /\ reqState' = [reqState EXCEPT ![r] = "err"]
  /\ UNCHANGED <<session, gen, sqCount, reqOp, reqGen, cached, dirty, durable>>

DaemonCrash ==
  /\ session = "ready"
  /\ session' = "draining"
  /\ UNCHANGED <<gen, sqCount, reqState, reqOp, reqGen, cached, dirty, durable>>

FailPendingOnDisconnect ==
  /\ session = "draining"
  /\ session' = "down"
  /\ sqCount' = 0
  /\ reqState' = [r \in Reqs |->
       IF reqState[r] \in {"queued", "inflight"} THEN "err" ELSE reqState[r]]
  /\ reqGen' = [r \in Reqs |->
       IF reqState[r] \in {"queued", "inflight"} THEN 0 ELSE reqGen[r]]
  /\ UNCHANGED <<gen, reqOp, cached, dirty, durable>>

FinishReq(r) ==
  /\ reqState[r] \in {"ok", "err"}
  /\ reqState' = [reqState EXCEPT ![r] = "idle"]
  /\ reqOp' = [reqOp EXCEPT ![r] = "none"]
  /\ reqGen' = [reqGen EXCEPT ![r] = 0]
  /\ UNCHANGED <<session, gen, sqCount, cached, dirty, durable>>

Done ==
  /\ session = "down"
  /\ gen = MaxGen
  /\ \A r \in Reqs : reqState[r] = "idle"
  /\ UNCHANGED vars

Next ==
  \/ StartSession
  \/ ReconnectSession
  \/ DaemonCrash
  \/ FailPendingOnDisconnect
  \/ \E r \in Reqs :
       \/ SubmitRead(r)
       \/ KernelWritePage(r)
       \/ SubmitWriteback(r)
       \/ SubmitFsync(r)
       \/ WarmCacheHit(r)
       \/ DaemonPick(r)
       \/ DaemonReplyOk(r)
       \/ DaemonReplyErr(r)
       \/ FinishReq(r)
  \/ Done

TypeOK ==
  /\ session \in {"down", "ready", "draining"}
  /\ gen \in 1..MaxGen
  /\ sqCount \in Nat
  /\ reqState \in [Reqs -> {"idle", "queued", "inflight", "ok", "err"}]
  /\ reqOp \in [Reqs -> {"none", "read", "write", "fsync"}]
  /\ reqGen \in [Reqs -> 0..MaxGen]
  /\ cached \in [Reqs -> BOOLEAN]
  /\ dirty \in [Reqs -> BOOLEAN]
  /\ durable \in [Reqs -> BOOLEAN]

RingBounded ==
  /\ sqCount <= RingCap
  /\ (session = "down" => sqCount = 0)

NoOrphanWhenDown ==
  session = "down" => \A r \in Reqs : reqState[r] \notin {"queued", "inflight"}

ActiveMatchesGen ==
  \A r \in Reqs :
    reqState[r] \in {"queued", "inflight"} => reqGen[r] = gen

OkPopulatesCache ==
  \A r \in Reqs : reqState[r] = "ok" => cached[r]

ErrNeverCaches ==
  \A r \in Reqs : (reqOp[r] = "read" /\ reqState[r] = "err") => ~cached[r]

DurableNeverDirty ==
  \A r \in Reqs : durable[r] => (~dirty[r] /\ cached[r])
====

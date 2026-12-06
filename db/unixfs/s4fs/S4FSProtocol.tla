---- MODULE S4FSProtocol ----
\* Kernel-to-userspace wire protocol for s4fs: concurrent page-cache and
\* metadata reads over a multi-queue channel between the Linux s4fs kernel
\* module and a userspace unixfs.FSCursor server.
\*
\* Guarantees:
\*   1. A userspace crash or disconnect wakes every queued or inflight kernel
\*      request with EIO; no kernel reader ever deadlocks waiting for a dead
\*      daemon.
\*   2. Every reconnect bumps the session generation, so a stale reply or
\*      request from a prior daemon generation is never accepted.
\*   3. Only verified OK replies populate the immutable Linux page cache; an
\*      error reply (malformed or missing block) never caches bad data.
EXTENDS Naturals

CONSTANTS Reqs, MaxGen

VARIABLES
  session,  \* "down", "ready", "draining"
  gen,      \* 1..MaxGen session generation
  reqState, \* [Reqs -> {"idle", "queued", "inflight", "ok", "err"}]
  reqGen,   \* [Reqs -> 0..MaxGen] generation that owns the request
  cached    \* [Reqs -> BOOLEAN] immutable page cached in Linux page cache

vars == <<session, gen, reqState, reqGen, cached>>

Init ==
  /\ session = "down"
  /\ gen = 1
  /\ reqState = [r \in Reqs |-> "idle"]
  /\ reqGen = [r \in Reqs |-> 0]
  /\ cached = [r \in Reqs |-> FALSE]

StartSession ==
  /\ session = "down"
  /\ \A r \in Reqs : reqState[r] \notin {"queued", "inflight"}
  /\ session' = "ready"
  /\ UNCHANGED <<gen, reqState, reqGen, cached>>

ReconnectSession ==
  /\ session = "down"
  /\ gen < MaxGen
  /\ \A r \in Reqs : reqState[r] \notin {"queued", "inflight"}
  /\ session' = "ready"
  /\ gen' = gen + 1
  /\ UNCHANGED <<reqState, reqGen, cached>>

SubmitReq(r) ==
  /\ session = "ready"
  /\ reqState[r] = "idle"
  /\ ~cached[r]
  /\ reqState' = [reqState EXCEPT ![r] = "queued"]
  /\ reqGen' = [reqGen EXCEPT ![r] = gen]
  /\ UNCHANGED <<session, gen, cached>>

WarmCacheHit(r) ==
  /\ cached[r]
  /\ UNCHANGED vars

DaemonPick(r) ==
  /\ session = "ready"
  /\ reqState[r] = "queued"
  /\ reqGen[r] = gen
  /\ reqState' = [reqState EXCEPT ![r] = "inflight"]
  /\ UNCHANGED <<session, gen, reqGen, cached>>

DaemonReplyOk(r) ==
  /\ session = "ready"
  /\ reqState[r] = "inflight"
  /\ reqGen[r] = gen
  /\ reqState' = [reqState EXCEPT ![r] = "ok"]
  /\ cached' = [cached EXCEPT ![r] = TRUE]
  /\ UNCHANGED <<session, gen, reqGen>>

DaemonReplyErr(r) ==
  /\ session = "ready"
  /\ reqState[r] = "inflight"
  /\ reqGen[r] = gen
  /\ reqState' = [reqState EXCEPT ![r] = "err"]
  /\ UNCHANGED <<session, gen, reqGen, cached>>

DaemonCrash ==
  /\ session = "ready"
  /\ session' = "draining"
  /\ UNCHANGED <<gen, reqState, reqGen, cached>>

FailPendingOnDisconnect ==
  /\ session = "draining"
  /\ session' = "down"
  /\ reqState' = [r \in Reqs |->
       IF reqState[r] \in {"queued", "inflight"} THEN "err" ELSE reqState[r]]
  /\ reqGen' = [r \in Reqs |->
       IF reqState[r] \in {"queued", "inflight"} THEN 0 ELSE reqGen[r]]
  /\ UNCHANGED <<gen, cached>>

FinishReq(r) ==
  /\ reqState[r] \in {"ok", "err"}
  /\ reqState' = [reqState EXCEPT ![r] = "idle"]
  /\ reqGen' = [reqGen EXCEPT ![r] = 0]
  /\ UNCHANGED <<session, gen, cached>>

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
       \/ SubmitReq(r)
       \/ WarmCacheHit(r)
       \/ DaemonPick(r)
       \/ DaemonReplyOk(r)
       \/ DaemonReplyErr(r)
       \/ FinishReq(r)
  \/ Done

TypeOK ==
  /\ session \in {"down", "ready", "draining"}
  /\ gen \in 1..MaxGen
  /\ reqState \in [Reqs -> {"idle", "queued", "inflight", "ok", "err"}]
  /\ reqGen \in [Reqs -> 0..MaxGen]
  /\ cached \in [Reqs -> BOOLEAN]

NoOrphanWhenDown ==
  session = "down" => \A r \in Reqs : reqState[r] \notin {"queued", "inflight"}

ActiveMatchesGen ==
  \A r \in Reqs :
    reqState[r] \in {"queued", "inflight"} => reqGen[r] = gen

OkPopulatesCache ==
  \A r \in Reqs : reqState[r] = "ok" => cached[r]

ErrNeverCaches ==
  \A r \in Reqs : reqState[r] = "err" => ~cached[r]
====

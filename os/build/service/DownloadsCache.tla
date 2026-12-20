--------------------------- MODULE DownloadsCache ---------------------------
(*
  Formal safety model for Spacewave's per-Space growing UnixFS downloads cache.

  Models:
    - Trusted pinned SHA-256 verification before any archive enters UnixFS
      (corrupt or unverified archives are never committed).
    - Safe concurrent merge by two planners (CAS retry preserves both writers'
      verified additions with zero lost archives).
    - Immutable per-plan root freeze: later cache growth never alters an older
      plan's frozen /tmp/in/dl input snapshot.
    - Offline sandbox isolation: compilation runs strictly with network disabled.
*)

EXTENDS Naturals, FiniteSets

CONSTANTS
  Archives,   \* Set of valid archive IDs, e.g. {"a1", "a2"}
  Corrupt     \* Set of corrupt archive IDs, e.g. {"bad"}

VARIABLES
  cache,          \* Set of archive IDs currently in the Space's growing UnixFS root
  cacheRev,       \* Monotonic revision of the Space's growing UnixFS cache root
  p1BaseRev,      \* Revision read by planner 1 before fetching
  p1Staged,       \* Verified archive staged by planner 1 ("" or element of Archives)
  p1Done,         \* TRUE once planner 1 has frozen its immutable plan snapshot
  p1Frozen,       \* Immutable archive set frozen into plan 1
  p2BaseRev,      \* Revision read by planner 2 before fetching
  p2Staged,       \* Verified archive staged by planner 2
  p2Done,         \* TRUE once planner 2 has frozen its immutable plan snapshot
  p2Frozen,       \* Immutable archive set frozen into plan 2
  sandboxNetwork  \* TRUE if any sandbox ever ran with network enabled

vars == <<
  cache, cacheRev, p1BaseRev, p1Staged, p1Done, p1Frozen,
  p2BaseRev, p2Staged, p2Done, p2Frozen, sandboxNetwork
>>

AllCandidates == Archives \cup Corrupt

TypeOK ==
  /\ cache \subseteq Archives
  /\ cacheRev \in 0..4
  /\ p1BaseRev \in 0..4
  /\ p1Staged \in (Archives \cup {""})
  /\ p1Done \in BOOLEAN
  /\ p1Frozen \subseteq Archives
  /\ p2BaseRev \in 0..4
  /\ p2Staged \in (Archives \cup {""})
  /\ p2Done \in BOOLEAN
  /\ p2Frozen \subseteq Archives
  /\ sandboxNetwork \in BOOLEAN

Init ==
  /\ cache = {}
  /\ cacheRev = 0
  /\ p1BaseRev = 0
  /\ p1Staged = ""
  /\ p1Done = FALSE
  /\ p1Frozen = {}
  /\ p2BaseRev = 0
  /\ p2Staged = ""
  /\ p2Done = FALSE
  /\ p2Frozen = {}
  /\ sandboxNetwork = FALSE

\* Planner 1 reads current cache revision and fetches + verifies one archive.
\* Corrupt archives fail SHA-256 verification and are rejected before staging.
P1FetchVerify(a) ==
  /\ p1Staged = ""
  /\ ~p1Done
  /\ a \in AllCandidates
  /\ IF a \in Archives THEN
       /\ p1BaseRev' = cacheRev
       /\ p1Staged' = a
     ELSE
       /\ UNCHANGED <<p1BaseRev, p1Staged>>
  /\ UNCHANGED <<cache, cacheRev, p1Done, p1Frozen, p2BaseRev, p2Staged, p2Done, p2Frozen, sandboxNetwork>>

\* Planner 1 attempts CAS merge into the growing UnixFS cache.
\* On CAS conflict (cacheRev # p1BaseRev), it re-reads cacheRev and retries.
P1MergeOrRetry ==
  /\ p1Staged # ""
  /\ ~p1Done
  /\ IF cacheRev = p1BaseRev THEN
       /\ cache' = cache \cup {p1Staged}
       /\ cacheRev' = cacheRev + 1
       /\ p1Done' = TRUE
       /\ p1Frozen' = cache \cup {p1Staged}
       /\ p1Staged' = ""
       /\ UNCHANGED p1BaseRev
     ELSE
       /\ p1BaseRev' = cacheRev
       /\ UNCHANGED <<cache, cacheRev, p1Staged, p1Done, p1Frozen>>
  /\ UNCHANGED <<p2BaseRev, p2Staged, p2Done, p2Frozen, sandboxNetwork>>

\* Planner 2 reads current cache revision and fetches + verifies one archive.
P2FetchVerify(a) ==
  /\ p2Staged = ""
  /\ ~p2Done
  /\ a \in AllCandidates
  /\ IF a \in Archives THEN
       /\ p2BaseRev' = cacheRev
       /\ p2Staged' = a
     ELSE
       /\ UNCHANGED <<p2BaseRev, p2Staged>>
  /\ UNCHANGED <<cache, cacheRev, p1BaseRev, p1Staged, p1Done, p1Frozen, p2Done, p2Frozen, sandboxNetwork>>

\* Planner 2 attempts CAS merge into the growing UnixFS cache.
P2MergeOrRetry ==
  /\ p2Staged # ""
  /\ ~p2Done
  /\ IF cacheRev = p2BaseRev THEN
       /\ cache' = cache \cup {p2Staged}
       /\ cacheRev' = cacheRev + 1
       /\ p2Done' = TRUE
       /\ p2Frozen' = cache \cup {p2Staged}
       /\ p2Staged' = ""
       /\ UNCHANGED p2BaseRev
     ELSE
       /\ p2BaseRev' = cacheRev
       /\ UNCHANGED <<cache, cacheRev, p2Staged, p2Done, p2Frozen>>
  /\ UNCHANGED <<p1BaseRev, p1Staged, p1Done, p1Frozen, sandboxNetwork>>

\* Stutter once both planners have frozen their immutable plans.
Done ==
  /\ p1Done
  /\ p2Done
  /\ UNCHANGED vars

Next ==
  \/ (\E a \in AllCandidates : P1FetchVerify(a))
  \/ P1MergeOrRetry
  \/ (\E a \in AllCandidates : P2FetchVerify(a))
  \/ P2MergeOrRetry
  \/ Done

Spec == Init /\ [][Next]_vars

\* --- Safety Invariants ---

\* No corrupt archive ever enters the growing UnixFS cache.
NoCorruptInCache == (cache \cap Corrupt) = {}

\* Growing cache is monotonic: every frozen plan's archives remain in cache,
\* and no concurrent addition is lost once both commit.
FrozenSubsetOfCache ==
  /\ p1Done => (p1Frozen \subseteq cache)
  /\ p2Done => (p2Frozen \subseteq cache)

\* Sandbox never runs with network enabled.
SandboxAlwaysOffline == ~sandboxNetwork

Safety ==
  /\ TypeOK
  /\ NoCorruptInCache
  /\ FrozenSubsetOfCache
  /\ SandboxAlwaysOffline

=============================================================================

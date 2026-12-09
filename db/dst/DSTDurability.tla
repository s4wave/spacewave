---- MODULE DSTDurability ----
\* Abstract durability and garbage-collection refinement model for s4db + block_gc
\* under deterministic simulation (DST) with ordered/durable commits, GC sweeps,
\* torn writes, ENOSPC, failed fsync, and power-loss crash recovery.
\*
\* NextModel (bounded generative) and NextTrace (O(|live|) set-algebraic) are
\* mathematically equivalent on every transition and share Init and all safety
\* invariants. mustKeepPinned / mayBePinned track exact sound pin bounds across
\* arbitrary sequences of ordered pin and unpin commits between durable flushes.
EXTENDS Naturals, FiniteSets

CONSTANTS MaxSeq

VARIABLES
    seq,            \* Monotonic write sequence number (also latest block ID).
    durable,        \* Highest sequence known flushed durably to disk.
    live,           \* Set of block IDs currently stored with bytes and GC list.
    pinned,         \* Set of block IDs currently reachable from held named roots.
    durableBlocks,  \* Set of block IDs present as of the last durable commit/flush.
    mustKeepPinned, \* Set of durably pinned blocks not unpinned since last flush.
    mayBePinned,    \* Set of blocks pinned at any point since the last durable flush.
    reclaimed,      \* Set of block IDs durably reclaimed by block_gc.Collector.
    crashed,        \* TRUE between an injected storage fault/crash and reopen.
    gcInFlight      \* TRUE when a crash interrupted an active GC free sweep.

vars == <<seq, durable, live, pinned, durableBlocks, mustKeepPinned, mayBePinned, reclaimed, crashed, gcInFlight>>

Init ==
    /\ seq = 0
    /\ durable = 0
    /\ live = {}
    /\ pinned = {}
    /\ durableBlocks = {}
    /\ mustKeepPinned = {}
    /\ mayBePinned = {}
    /\ reclaimed = {}
    /\ crashed = FALSE
    /\ gcInFlight = FALSE

\* PutOrdered commits a new block ID = seq + 1 without flushing to disk.
PutOrdered ==
    /\ ~crashed
    /\ seq < MaxSeq
    /\ seq' = seq + 1
    /\ live' = live \cup {seq + 1}
    /\ \/ /\ pinned' = pinned
          /\ mayBePinned' = mayBePinned
       \/ /\ pinned' = pinned \cup {seq + 1}
          /\ mayBePinned' = mayBePinned \cup {seq + 1}
    /\ UNCHANGED <<durable, durableBlocks, mustKeepPinned, reclaimed, crashed, gcInFlight>>

\* PutDurable commits a new block ID = seq + 1 and flushes all prior ordered
\* commits durably to the device.
PutDurable ==
    /\ ~crashed
    /\ seq < MaxSeq
    /\ seq' = seq + 1
    /\ durable' = seq + 1
    /\ live' = live \cup {seq + 1}
    /\ pinned' \in {pinned, pinned \cup {seq + 1}}
    /\ durableBlocks' = live'
    /\ mustKeepPinned' = pinned'
    /\ mayBePinned' = pinned'
    /\ UNCHANGED <<reclaimed, crashed, gcInFlight>>

\* PinOrdered moves a named root onto live unpinned block(s) without flushing.
PinOrderedModel ==
    /\ ~crashed
    /\ \E P \in (SUBSET (live \ pinned)) \ {{}} :
        /\ pinned' = pinned \cup P
        /\ mayBePinned' = mayBePinned \cup P
        /\ UNCHANGED <<seq, durable, live, durableBlocks, mustKeepPinned, reclaimed, crashed, gcInFlight>>

PinOrderedTrace ==
    /\ ~crashed
    /\ pinned \subseteq pinned'
    /\ pinned' \subseteq live
    /\ pinned' # pinned
    /\ mayBePinned' = mayBePinned \cup (pinned' \ pinned)
    /\ UNCHANGED <<seq, durable, live, durableBlocks, mustKeepPinned, reclaimed, crashed, gcInFlight>>

\* PinDurable moves a named root onto live unpinned block(s) and flushes durably.
PinDurableModel ==
    /\ ~crashed
    /\ \E P \in (SUBSET (live \ pinned)) \ {{}} :
        /\ pinned' = pinned \cup P
        /\ durable' = seq
        /\ durableBlocks' = live
        /\ mustKeepPinned' = pinned'
        /\ mayBePinned' = pinned'
        /\ UNCHANGED <<seq, live, reclaimed, crashed, gcInFlight>>

PinDurableTrace ==
    /\ ~crashed
    /\ pinned \subseteq pinned'
    /\ pinned' \subseteq live
    /\ pinned' # pinned
    /\ durable' = seq
    /\ durableBlocks' = live
    /\ mustKeepPinned' = pinned'
    /\ mayBePinned' = pinned'
    /\ UNCHANGED <<seq, live, reclaimed, crashed, gcInFlight>>

\* UnpinOrdered releases named root(s) without flushing. Released blocks leave
\* mustKeepPinned (a crash may keep the unpin) while remaining in mayBePinned
\* (a crash may roll back before the unpin).
UnpinOrderedModel ==
    /\ ~crashed
    /\ \E U \in (SUBSET pinned) \ {{}} :
        /\ pinned' = pinned \ U
        /\ mustKeepPinned' = mustKeepPinned \ U
        /\ UNCHANGED <<seq, durable, live, durableBlocks, mayBePinned, reclaimed, crashed, gcInFlight>>

UnpinOrderedTrace ==
    /\ ~crashed
    /\ pinned' \subseteq pinned
    /\ pinned' # pinned
    /\ mustKeepPinned' = mustKeepPinned \ (pinned \ pinned')
    /\ UNCHANGED <<seq, durable, live, durableBlocks, mayBePinned, reclaimed, crashed, gcInFlight>>

\* UnpinDurable releases named root(s) and flushes durably.
UnpinDurableModel ==
    /\ ~crashed
    /\ \E U \in (SUBSET pinned) \ {{}} :
        /\ pinned' = pinned \ U
        /\ durable' = seq
        /\ durableBlocks' = live
        /\ mustKeepPinned' = pinned'
        /\ mayBePinned' = pinned'
        /\ UNCHANGED <<seq, live, reclaimed, crashed, gcInFlight>>

UnpinDurableTrace ==
    /\ ~crashed
    /\ pinned' \subseteq pinned
    /\ pinned' # pinned
    /\ durable' = seq
    /\ durableBlocks' = live
    /\ mustKeepPinned' = pinned'
    /\ mayBePinned' = pinned'
    /\ UNCHANGED <<seq, live, reclaimed, crashed, gcInFlight>>

\* Flush syncs all prior ordered commits durably to disk.
Flush ==
    /\ ~crashed
    /\ \/ durable < seq
       \/ durableBlocks # live
       \/ mustKeepPinned # pinned
       \/ mayBePinned # pinned
    /\ durable' = seq
    /\ durableBlocks' = live
    /\ mustKeepPinned' = pinned
    /\ mayBePinned' = pinned
    /\ UNCHANGED <<seq, live, pinned, reclaimed, crashed, gcInFlight>>

\* CollectGC reclaims a non-empty subset of unpinned live blocks in durable
\* collector transactions. Pinned blocks are never reclaimed.
CollectGCModel ==
    /\ ~crashed
    /\ \E F \in (SUBSET (live \ pinned)) \ {{}} :
        /\ live' = live \ F
        /\ reclaimed' = reclaimed \cup F
        /\ durable' = seq
        /\ durableBlocks' = live'
        /\ mustKeepPinned' = pinned
        /\ mayBePinned' = pinned
        /\ UNCHANGED <<seq, pinned, crashed, gcInFlight>>

CollectGCTrace ==
    /\ ~crashed
    /\ live' \subseteq live
    /\ live' # live
    /\ pinned \subseteq live'
    /\ reclaimed' = reclaimed \cup (live \ live')
    /\ durable' = seq
    /\ durableBlocks' = live'
    /\ mustKeepPinned' = pinned
    /\ mayBePinned' = pinned
    /\ UNCHANGED <<seq, pinned, crashed, gcInFlight>>

\* Crash stops the handle after a device fault (CrashAfter, ENOSPC, or failed
\* fsync). gcInFlight records whether a GC sweep was interrupted.
Crash ==
    /\ ~crashed
    /\ crashed' = TRUE
    /\ gcInFlight' \in {FALSE, TRUE}
    /\ UNCHANGED <<seq, durable, live, pinned, durableBlocks, mustKeepPinned, mayBePinned, reclaimed>>

\* Recover reopens s4db after PowerLoss. Every durable block not subject to an
\* interrupted GC sweep survives, every block durably pinned and never unpinned
\* since the last flush remains pinned, and OpenDevice flushes recovery durable.
RecoverModel ==
    /\ crashed
    /\ crashed' = FALSE
    /\ gcInFlight' = FALSE
    /\ \E s \in durable..seq :
        /\ seq' = s
        /\ durable' = s
        /\ \E L \in SUBSET live :
            /\ \A b \in L : b <= s
            /\ (IF gcInFlight THEN (durableBlocks \cap mustKeepPinned) ELSE durableBlocks) \subseteq L
            /\ \E P \in SUBSET (L \cap mayBePinned) :
                /\ mustKeepPinned \subseteq P
                /\ live' = L
                /\ pinned' = P
                /\ durableBlocks' = L
                /\ mustKeepPinned' = P
                /\ mayBePinned' = P
                /\ reclaimed' = IF gcInFlight
                                THEN reclaimed \cup (durableBlocks \ L)
                                ELSE reclaimed

RecoverTrace ==
    /\ crashed
    /\ crashed' = FALSE
    /\ gcInFlight' = FALSE
    /\ durable <= seq'
    /\ seq' <= seq
    /\ durable' = seq'
    /\ live' \subseteq live
    /\ \A b \in live' : b <= seq'
    /\ (IF gcInFlight THEN (durableBlocks \cap mustKeepPinned) ELSE durableBlocks) \subseteq live'
    /\ pinned' \subseteq live'
    /\ mustKeepPinned \subseteq pinned'
    /\ pinned' \subseteq mayBePinned
    /\ durableBlocks' = live'
    /\ mustKeepPinned' = pinned'
    /\ mayBePinned' = pinned'
    /\ reclaimed' = IF gcInFlight
                    THEN reclaimed \cup (durableBlocks \ live')
                    ELSE reclaimed

NextModel ==
    \/ PutOrdered
    \/ PutDurable
    \/ PinOrderedModel
    \/ PinDurableModel
    \/ UnpinOrderedModel
    \/ UnpinDurableModel
    \/ Flush
    \/ CollectGCModel
    \/ Crash
    \/ RecoverModel

NextTrace ==
    \/ PutOrdered
    \/ PutDurable
    \/ PinOrderedTrace
    \/ PinDurableTrace
    \/ UnpinOrderedTrace
    \/ UnpinDurableTrace
    \/ Flush
    \/ CollectGCTrace
    \/ Crash
    \/ RecoverTrace

\* Safety invariants checked on every model state and every streamed trace state.
DurableMonotonic ==
    durable <= seq

DurableBlocksSubsetLive ==
    durableBlocks \subseteq live

PinnedBounds ==
    /\ mustKeepPinned \subseteq pinned
    /\ pinned \subseteq mayBePinned

PinnedNeverReclaimed ==
    (pinned \cap reclaimed) = {}

PinnedAlwaysLive ==
    pinned \subseteq live

ReclaimedDisjointLive ==
    (reclaimed \cap live) = {}

BlocksBoundedBySeq ==
    /\ \A b \in live : b <= seq
    /\ \A b \in reclaimed : b <= seq

====

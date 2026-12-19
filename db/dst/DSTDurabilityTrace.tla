---- MODULE DSTDurabilityTrace ----
\* Trace validation for the DST simulator: checks that a recorded run is a
\* behaviour of DSTDurability under NextTrace. The run is the JSON Lines file
\* named by the environment variable DST_TRACE, one object of DSTDurability's
\* variables per state, with each set written as a JSON array. The first line
\* must be an initial state, and each later line must follow from the one
\* before by one step of NextTrace or repeat it. The simulator records a line
\* after operations that change nothing the model tracks, and a repeated line
\* is a stuttering step of [NextTrace]_vars.
\*
\* Each step assigns every variable from the next line before NextTrace reads
\* it, so the trace actions check a step without choosing among subsets. The
\* check visits one state per line. A line that no step reaches leaves the
\* search with no next state, which the checker reports as a deadlock; a line
\* that breaks an invariant of the config fails that invariant. The last line
\* stutters, so a complete trace ends without a deadlock.
EXTENDS DSTDurability, Json, IOUtils, Sequences

VARIABLE line   \* The trace line the current state was read from.

Trace == ndJsonDeserialize(IOEnv.DST_TRACE)

\* AsSet reads a JSON array as a set.
AsSet(s) == {s[k] : k \in DOMAIN s}

\* Read(k) holds in the state of trace line k.
Read(k) ==
    /\ seq = Trace[k].seq
    /\ durable = Trace[k].durable
    /\ live = AsSet(Trace[k].live)
    /\ pinned = AsSet(Trace[k].pinned)
    /\ durableBlocks = AsSet(Trace[k].durableBlocks)
    /\ mustKeepPinned = AsSet(Trace[k].mustKeepPinned)
    /\ mayBePinned = AsSet(Trace[k].mayBePinned)
    /\ reclaimed = AsSet(Trace[k].reclaimed)
    /\ crashed = Trace[k].crashed
    /\ gcInFlight = Trace[k].gcInFlight

\* ReadNext(k) assigns the next state from trace line k.
ReadNext(k) ==
    /\ seq' = Trace[k].seq
    /\ durable' = Trace[k].durable
    /\ live' = AsSet(Trace[k].live)
    /\ pinned' = AsSet(Trace[k].pinned)
    /\ durableBlocks' = AsSet(Trace[k].durableBlocks)
    /\ mustKeepPinned' = AsSet(Trace[k].mustKeepPinned)
    /\ mayBePinned' = AsSet(Trace[k].mayBePinned)
    /\ reclaimed' = AsSet(Trace[k].reclaimed)
    /\ crashed' = Trace[k].crashed
    /\ gcInFlight' = Trace[k].gcInFlight

TraceInit ==
    /\ line = 1
    /\ Read(1)
    /\ Init

TraceNext ==
    \/ /\ line < Len(Trace)
       /\ line' = line + 1
       /\ ReadNext(line + 1)
       /\ (NextTrace \/ UNCHANGED vars)
    \/ /\ line = Len(Trace)
       /\ UNCHANGED <<line, vars>>
====

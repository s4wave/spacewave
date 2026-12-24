---- MODULE LogExtent ----
\* The chunks of the log across flushes and opens. A record larger than a chunk
\* takes an extent of several chunks, and a replay point can lie in any of them.
\* table holds what each chunk is; chain lists the log chunks the open handle
\* knows of, from the replay point on. A flush makes pending the chunks before
\* its replay point, and frees them once its superblock is durable. Two durable
\* superblocks are kept, and an open may start from either.
\*
\* WholeExtent: an open lists the replay point's whole extent, not its first
\* chunk. RetireStray: a flush also makes pending the log chunks that chain and
\* spare lack. Old: the file starts with a stray chunk an earlier version left.
\* Snapshots, value chunks and torn writes belong to Pins and Durability.
EXTENDS Naturals, Sequences, FiniteSets
CONSTANTS Chunks, MaxSeq, WholeExtent, RetireStray, Old
VARIABLES table, chain, at, spare, replay, seq, supers
vars == <<table, chain, at, spare, replay, seq, supers>>

\* An extent is a record [first, last]; a point is an extent and a chunk of it.
\* A superblock names the point it replays from, the extents linked after it at
\* the time it was written are found by reading, so it keeps them as ghosts.
Range(s) == {s[i] : i \in 1..Len(s)}
Extent(p) == p.first..p.last
Log == [kind |-> "log", seq |-> 0]
Free == [kind |-> "free", seq |-> 0]
Pending(n) == [kind |-> "pending", seq |-> n]
Point(f, l, c) == [first |-> f, last |-> l, chunk |-> c]

\* linked holds every extent from the replay point's to the active one, as a
\* reader finds them. It is derived from the superblock and the records.
VARIABLE linked
all == <<vars, linked>>

Init ==
 /\ table = [c \in Chunks |-> IF c \in {1, 2} \/ (Old /\ c = 3) THEN Log ELSE Free]
 /\ chain = <<1>> /\ at = Point(1, 1, 1) /\ spare = 2 /\ replay = at
 /\ seq = 1 /\ linked = <<Point(1, 1, 1)>>
 /\ supers = {[seq |-> 1, replay |-> replay]}

FreeChunks == {c \in Chunks : table[c].kind = "free"}

\* The log continues in an extent of one or two new chunks, or in the standby,
\* which a new one replaces.
Link ==
 /\ seq < MaxSeq
 /\ \E f \in Chunks, n \in 1..2, s \in FreeChunks \cup {spare} :
    LET l == f + n - 1
        e == f..l
    IN /\ l \in Chunks
       /\ IF n = 1 THEN f = spare /\ s # spare ELSE e \subseteq FreeChunks /\ s = spare
       /\ (n = 1 => s \notin e)
       /\ table' = [c \in Chunks |-> IF c \in e \cup {s} THEN Log ELSE table[c]]
       /\ chain' = chain \o [i \in 1..n |-> f + i - 1]
       /\ at' = Point(f, l, f) /\ spare' = s
       /\ linked' = Append(linked, Point(f, l, f))
 /\ seq' = seq + 1 /\ UNCHANGED <<replay, supers>>

\* A record can end in a later chunk of its extent.
Advance ==
 /\ at.chunk < at.last /\ at' = [at EXCEPT !.chunk = @ + 1]
 /\ UNCHANGED <<table, chain, spare, replay, seq, supers, linked>>

\* The spare is part of the table before a link consumes it. A flush replays
\* from where the log is, or from an earlier extent that is still linked.
Index(s, c) == CHOOSE i \in 1..Len(s) : s[i] = c
Flush ==
 /\ seq < MaxSeq
 /\ \E i \in 1..Len(linked) :
    LET p == IF i = Len(linked) THEN at ELSE [linked[i] EXCEPT !.chunk = linked[i].last]
        known == p.chunk \in Range(chain)
        cut == IF known THEN Index(chain, p.chunk) ELSE 1
        dropped == {chain[j] : j \in 1..(cut - 1)}
        rest == SubSeq(chain, cut, Len(chain))
        stray == IF known /\ RetireStray
                 THEN {c \in Chunks : table[c].kind = "log"} \ (Range(rest) \cup dropped \cup {spare})
                 ELSE {}
    IN /\ (i = 1 => p.chunk >= replay.chunk)
       /\ replay' = p /\ chain' = rest /\ linked' = SubSeq(linked, i, Len(linked))
       /\ table' = [c \in Chunks |->
             IF c \in dropped \cup stray /\ table[c].kind = "log" THEN Pending(seq + 1) ELSE table[c]]
 /\ seq' = seq + 1 /\ UNCHANGED <<at, spare, supers>>

\* The flush's superblock becomes durable beside the one before it.
Publish ==
 /\ LET new == [seq |-> seq, replay |-> replay]
        newest == CHOOSE s \in supers : \A o \in supers : o.seq <= s.seq
    IN /\ newest.replay # replay /\ supers' = {newest, new}
 /\ UNCHANGED <<table, chain, at, spare, replay, seq, linked>>

\* A pending chunk is free once every superblock an open may use follows the
\* flush that retired it.
Release ==
 /\ \E c \in Chunks :
    /\ table[c].kind = "pending" /\ \A s \in supers : s.seq >= table[c].seq
    /\ table' = [table EXCEPT ![c] = Free]
 /\ UNCHANGED <<chain, at, spare, replay, seq, supers, linked>>

\* An open reads the records from the replay point, so it finds each link.
RECURSIVE Chunked(_)
Chunked(es) == IF es = <<>> THEN <<>>
 ELSE [i \in 1..(Head(es).last - Head(es).first + 1) |-> Head(es).first + i - 1] \o Chunked(Tail(es))
Reopen ==
 /\ LET first == IF WholeExtent THEN [i \in 1..(replay.last - replay.chunk + 1) |-> replay.chunk + i - 1]
                 ELSE <<replay.chunk>>
    IN chain' = first \o Chunked(Tail(linked))
 /\ UNCHANGED <<table, at, spare, replay, seq, supers, linked>>

Next == Link \/ Advance \/ Flush \/ Publish \/ Release \/ Reopen
Spec == Init /\ [][Next]_all

\* Every chunk that the handle still reads or writes is a log chunk. A chunk an
\* open from either superblock may read is not free.
LiveLogKept ==
 /\ table[spare].kind = "log"
 /\ \A i \in 1..Len(linked) : \A c \in Extent(linked[i]) :
      (i > 1 \/ c >= replay.chunk) => table[c].kind = "log"
SupersReadable == \A s \in supers : table[s.replay.chunk].kind # "free"
\* A log chunk that no flush can retire holds the end of the file for good.
NoStray == \A c \in Chunks :
 table[c].kind = "log" => c = spare \/ c \in Range(chain)
\* After a flush that retires strays, none is left.
StrayGoes == [][(seq' = seq + 1 /\ replay' # replay /\ RetireStray) =>
 \A c \in Chunks : table'[c].kind = "log" => c = spare' \/ c \in Range(chain')]_all
====

---- MODULE LogExtent ----
\* The chunks of the log across flushes, crashes and opens. A record larger than
\* a chunk takes an extent of several chunks, and a replay point can lie in any
\* of them. A state's table holds what each chunk is; its chain lists the log
\* chunks its handle knows of, from the replay point on. A flush record makes
\* pending the chunks before its replay point. Then its superblock is written
\* and synced, and only then are those chunks freed and used again.
\*
\* An open starts from the durable superblock, or from the one being written if
\* the crash left it whole. It takes that manifest's table and applies every
\* later record as the writer did. Each superblock therefore carries the state
\* that an open from it recovers, and each record advances those states too.
\*
\* A handle in mode "new" lists the replay point's whole extent and makes
\* pending the log chunks that its chain and standby lack. One in mode "old", an
\* earlier version, lists the extent's first chunk only and does no sweep.
\* Old: the file starts with a stray chunk that an earlier version left.
\*
\* Not modeled: snapshot pins (Pins.tla), a merge that publishes a manifest
\* (Publication.tla), torn records and value chunks (Durability.tla), and the
\* relocation of the standby or the truncation of the file's end.
EXTENDS Naturals, Sequences, FiniteSets
CONSTANTS Chunks, MaxSeq, Modes, Old
VARIABLES mode, cur, at, seq, disk, job, written
vars == <<mode, cur, at, seq, disk, job, written>>

\* An extent is a record [first, last]; a point is an extent and a chunk of it.
Range(s) == {s[i] : i \in 1..Len(s)}
Log == [kind |-> "log", seq |-> 0]
Free == [kind |-> "free", seq |-> 0]
Pending(n) == [kind |-> "pending", seq |-> n]
Point(f, l, c) == [first |-> f, last |-> l, chunk |-> c]

\* A state is [table, chain, spare, replay, linked]. linked holds every extent
\* from the replay point's to the active one, as a reader finds them.
RECURSIVE Listed(_)
Listed(es) == IF es = <<>> THEN <<>>
 ELSE [i \in 1..(Head(es).last - Head(es).first + 1) |-> Head(es).first + i - 1] \o Listed(Tail(es))
FirstListed(m, p) ==
 IF m = "new" THEN [i \in 1..(p.last - p.chunk + 1) |-> p.chunk + i - 1] ELSE <<p.chunk>>
Opened(m, s) == [s EXCEPT !.chain = FirstListed(m, s.replay) \o Listed(Tail(s.linked))]

\* The records, applied by a handle in mode m.
Index(s, c) == CHOOSE i \in 1..Len(s) : s[i] = c
LinkRec(s, e, sp) ==
 [s EXCEPT !.table = [c \in Chunks |-> IF c \in e.first..e.last \/ c = sp THEN Log ELSE @[c]],
           !.chain = @ \o [i \in 1..(e.last - e.first + 1) |-> e.first + i - 1],
           !.spare = sp, !.linked = Append(@, e)]
Stray(s, keep) == {c \in Chunks : s.table[c].kind = "log"} \ (keep \cup {s.spare})
FlushRec(m, s, i, p, n) ==
 LET known == p.chunk \in Range(s.chain)
     cut == IF known THEN Index(s.chain, p.chunk) ELSE 1
     dropped == {s.chain[j] : j \in 1..(cut - 1)}
     rest == SubSeq(s.chain, cut, Len(s.chain))
     swept == IF known /\ m = "new" THEN Stray(s, Range(rest)) ELSE {}
 IN [s EXCEPT !.replay = p, !.chain = rest, !.linked = SubSeq(@, i, Len(@)),
              !.table = [c \in Chunks |->
                IF c \in dropped \cup swept /\ @[c].kind = "log" THEN Pending(n) ELSE @[c]]]
FreeRec(s, c) == [s EXCEPT !.table = [@ EXCEPT ![c] = Free]]

\* A superblock holds the state an open in each mode recovers from it, and the
\* chunks that this open reads.
NoSuper == [seq |-> 0, st |-> [m \in {} |-> 0], reads |-> {}]
Super(n, s) ==
 [seq |-> n, st |-> [m \in Modes |-> Opened(m, s)],
  reads |-> Range(FirstListed("new", s.replay) \o Listed(Tail(s.linked)))]
Candidates == IF written THEN {disk, job} ELSE {disk}

Init ==
 LET s == [table |-> [c \in Chunks |-> IF c \in {1, 2} \/ (Old /\ c = 3) THEN Log ELSE Free],
           chain |-> <<1>>, spare |-> 2, replay |-> Point(1, 1, 1), linked |-> <<Point(1, 1, 1)>>]
 IN /\ mode \in Modes /\ cur = s /\ at = Point(1, 1, 1) /\ seq = 1
    /\ disk = Super(1, s) /\ job = NoSuper /\ written = FALSE

FreeChunks == {c \in Chunks : cur.table[c].kind = "free"}

\* The log continues in new chunks or in the standby. A new standby replaces a
\* used one, or none does when a reclaim takes the standby for good.
Link ==
 /\ seq < MaxSeq
 /\ \E f \in Chunks, n \in 1..2 :
    LET e == Point(f, f + n - 1, f)
        used == n = 1 /\ f = cur.spare
    IN /\ f + n - 1 \in Chunks
       /\ used \/ f..(f + n - 1) \subseteq FreeChunks
       /\ \E sp \in (IF used \/ cur.spare = 0 THEN {0} \cup (FreeChunks \ (f..(f + n - 1))) ELSE {cur.spare}) :
          LET upd(b) == [b EXCEPT !.st = [m \in DOMAIN @ |-> LinkRec(@[m], e, sp)],
                                  !.reads = @ \cup f..(f + n - 1)]
          IN /\ cur' = LinkRec(cur, e, sp) /\ at' = e
             /\ disk' = upd(disk) /\ job' = IF job = NoSuper THEN job ELSE upd(job)
 /\ seq' = seq + 1 /\ UNCHANGED <<mode, written>>

\* A record can end in a later chunk of its extent.
Advance ==
 /\ at.chunk < at.last /\ at' = [at EXCEPT !.chunk = @ + 1]
 /\ UNCHANGED <<mode, cur, seq, disk, job, written>>

\* A flush replays from where the log is, or from an earlier extent that is
\* still linked. One flush runs at a time.
Flush ==
 /\ seq < MaxSeq /\ job = NoSuper
 /\ \E i \in 1..Len(cur.linked) :
    LET p == IF i = Len(cur.linked) THEN at ELSE [cur.linked[i] EXCEPT !.chunk = cur.linked[i].last]
        next == FlushRec(mode, cur, i, p, seq + 1)
    IN /\ (i = 1 => p.chunk >= cur.replay.chunk) /\ p # cur.replay
       /\ cur' = next /\ job' = Super(seq + 1, next)
       /\ disk' = [disk EXCEPT !.st = [m \in Modes |-> FlushRec(m, @[m], i, p, seq + 1)]]
 /\ seq' = seq + 1 /\ UNCHANGED <<mode, at, written>>

\* The flush's superblock is written beside the durable one, then synced.
SuperWrite ==
 /\ job # NoSuper /\ ~written /\ written' = TRUE
 /\ UNCHANGED <<mode, cur, at, seq, disk, job>>
SuperSync ==
 /\ written /\ disk' = job /\ job' = NoSuper /\ written' = FALSE
 /\ UNCHANGED <<mode, cur, at, seq>>

\* A pending chunk is free once the durable superblock follows the flush that
\* retired it. The record that frees it names it.
Release ==
 /\ \E c \in Chunks :
    /\ cur.table[c].kind = "pending" /\ disk.seq >= cur.table[c].seq
    /\ LET upd(b) == [b EXCEPT !.st = [m \in DOMAIN @ |-> FreeRec(@[m], c)]]
       IN /\ cur' = FreeRec(cur, c) /\ disk' = upd(disk)
          /\ job' = IF job = NoSuper THEN job ELSE upd(job)
 /\ UNCHANGED <<mode, at, seq, written>>

\* The process ends anywhere, and a handle in either mode opens the file.
Reopen ==
 /\ \E s \in Candidates, m \in Modes :
    mode' = m /\ cur' = s.st[m] /\ disk' = s
 /\ job' = NoSuper /\ written' = FALSE /\ UNCHANGED <<at, seq>>

Next == Link \/ Advance \/ Flush \/ SuperWrite \/ SuperSync \/ Release \/ Reopen
Spec == Init /\ [][Next]_vars

\* Every chunk that a handle in this state reads or writes is a log chunk.
Kept(s) ==
 /\ s.spare = 0 \/ s.table[s.spare].kind = "log"
 /\ \A i \in 1..Len(s.linked) : \A c \in s.linked[i].first..s.linked[i].last :
      (i > 1 \/ c >= s.replay.chunk) => s.table[c].kind = "log"
LiveLogKept == Kept(cur)
\* An open from any superblock that can be on disk recovers such a state, at the
\* writer's position, and agrees with the writer on which chunks are free.
Recovers == \A b \in Candidates : \A m \in Modes :
 /\ Kept(b.st[m])
 /\ b.st[m].replay = cur.replay /\ b.st[m].linked = cur.linked /\ b.st[m].spare = cur.spare
 /\ \A c \in Chunks : (b.st[m].table[c].kind = "free") <=> (cur.table[c].kind = "free")
\* No chunk that such an open reads is free, so none is written over.
SupersReadable == \A b \in Candidates : \A c \in b.reads : cur.table[c].kind # "free"
\* A log chunk that no flush can retire holds the end of the file for good.
NoStray == Stray(cur, Range(cur.chain)) = {}
\* After a flush of a handle that sweeps, none is left.
StrayGoes == [][(job = NoSuper /\ job' # NoSuper /\ mode = "new") => NoStray']_vars
====

---- MODULE WriteBehind ----
\* The writer's appends leave its lock before they reach the file: a commit
\* places its value and record under the writer, queues their writes in
\* order, publishes, and releases the writer; one drain writes the queue to
\* the file in order, and the durable flush drains the queue before it flushes.
\* This spec checks that the queue keeps Durability.tla's guarantees and adds
\* the ones a queue could break.
\*
\* Durability.tla's model of commits, the shared flush, the flush job,
\* release, crash and recovery is kept, with the drive split in three: the
\* writer's view (log, vmem, what its own reads must return), the file (flog,
\* fvals, what other processes' reads and a process crash see), and what a
\* power loss may keep (written, vdisk, any subset of the file's writes since
\* the last flush). A commit changes only the writer's view and the queue. A
\* drain write takes the queue's head into flight and then lands it in the
\* file, or fails, which stops the drain and fails the handle as a failed flush
\* does. A crash, of the process or the power, drops the queue: a process crash
\* keeps every file write and a power loss any subset, which Crash's choice of
\* kept writes covers.
\*
\* The flush job's run, manifest and superblock writes go to the file directly,
\* as before: their chunks and pages are never in the queue (a chunk is reused
\* only after a durable mark, which follows a drain), so the model writes them
\* straight to the file.
\*
\* Callers found from source: writer.append and writer.writeValues (queued),
\* the durable flush through failStop (drain, then fdatasync), the reads of the
\* writable handle (db.readValue, the run and log readers, the cleaner's victim
\* read, the edge pages), the tail of a read-only handle in another process
\* (log reader over the file, values unverified), and close (drain, or discard
\* after a failure).

EXTENDS Naturals, Sequences, FiniteSets

MaxSeq == 3
Slots == {1, 2, 3}
MaxWriters == 2
Empty == 9
Gone == [seq |-> 0, mark |-> 0, slot |-> 1, writer |-> 1, prev |-> 1]
None == [kind |-> "none"]
\* The queue's byte limit, in writes. A commit queues two (value, record), and
\* the slots let at most two commits run ahead of a flush, so a limit of
\* three makes the second commit wait until the drain takes a write.
QMax == 3

VARIABLES
  seq, live, log, written, acked, ordered, durable, vmem, vdisk, writer,
  prev, run, runLive, runDisk, fpc, sbMem, sbDisk, released, logged,
  freedAt, dead, down, drive,
  queue,     \* the queued writes, oldest first
  inflight,  \* the drain write in flight, or None
  flog,      \* the record at each log position as the file holds it
  fvals,     \* each slot's value as the file holds it
  landed,    \* the commits whose value write reached the file
  failed     \* whether a drain write failed (the handle refuses commits)
vars == <<seq, live, log, written, acked, ordered, durable, vmem, vdisk, writer,
          prev, run, runLive, runDisk, fpc, sbMem, sbDisk, released, logged,
          freedAt, dead, down, drive, queue, inflight, flog, fvals, landed, failed>>
fileVars == <<queue, inflight, flog, fvals, landed, failed>>

Max(S) == IF S = {} THEN 0 ELSE CHOOSE x \in S : \A y \in S : y <= x

Init ==
  /\ seq = 0
  /\ live = [slot |-> 1, tag |-> 0]
  /\ log = [p \in 1..MaxSeq |-> Gone]
  /\ written = {}
  /\ acked = {} /\ ordered = {}
  /\ durable = 0
  /\ vmem = [s \in Slots |-> IF s = 1 THEN 0 ELSE Empty]
  /\ vdisk = [s \in Slots |-> {vmem[s]}]
  /\ writer = 1 /\ prev = 1
  /\ run = 0 /\ runDisk = {0} /\ runLive = [slot |-> 1, tag |-> 0]
  /\ fpc = "idle"
  /\ sbMem = [seq |-> 0, pos |-> 1, writer |-> 1, live |-> [slot |-> 1, tag |-> 0]]
  /\ sbDisk = {sbMem}
  /\ released = {}
  /\ logged = 0
  /\ freedAt = [s \in Slots |-> 0]
  /\ dead = {}
  /\ down = FALSE
  /\ drive = [log |-> log, values |-> vmem, sb |-> sbMem, runOk |-> TRUE]
  /\ queue = <<>> /\ inflight = None
  /\ flog = log /\ fvals = vmem
  /\ landed = {0}
  /\ failed = FALSE

\* A commit places its value and record under the writer and queues their
\* writes, the value first, then publishes. Nothing reaches the file here.
\* A full queue blocks the commit until the drain makes room.
Commit(kind) ==
  /\ ~down /\ ~failed /\ seq < MaxSeq
  /\ Len(queue) + 2 <= QMax
  /\ \E s \in Slots \ {live.slot} :
       LET rec == [seq |-> seq + 1, mark |-> durable, slot |-> s, writer |-> writer, prev |-> prev]
       IN /\ freedAt[s] <= logged
          /\ freedAt' = [freedAt EXCEPT ![live.slot] = seq + 1]
          /\ seq' = seq + 1
          /\ vmem' = [vmem EXCEPT ![s] = seq + 1]
          /\ live' = [slot |-> s, tag |-> seq + 1]
          /\ log' = [log EXCEPT ![seq + 1] = rec]
          /\ queue' = queue \o <<[kind |-> "val", slot |-> s, tag |-> seq + 1],
                                 [kind |-> "rec", pos |-> seq + 1, rec |-> rec]>>
          /\ prev' = writer
          /\ IF kind = "ordered" THEN ordered' = ordered \cup {seq + 1} /\ UNCHANGED acked
                                ELSE UNCHANGED <<ordered, acked>>
  /\ UNCHANGED <<written, durable, vdisk, writer, run, runLive, runDisk, fpc, sbMem, sbDisk, released, logged, dead, down, drive>>
  /\ UNCHANGED <<inflight, flog, fvals, landed, failed>>

\* The drain takes the oldest queued write into flight. It stays in the
\* queue, so a read in the meantime still finds its bytes.
Take ==
  /\ ~down /\ ~failed /\ inflight = None /\ queue # <<>>
  /\ inflight' = Head(queue)
  /\ UNCHANGED <<seq, live, log, written, acked, ordered, durable, vmem, vdisk, writer,
                 prev, run, runLive, runDisk, fpc, sbMem, sbDisk, released, logged,
                 freedAt, dead, down, drive, queue, flog, fvals, landed, failed>>

\* The write in flight lands in the file, and only then leaves the queue.
Land ==
  /\ ~down /\ inflight # None
  /\ LET w == inflight
     IN IF w.kind = "val"
          THEN /\ fvals' = [fvals EXCEPT ![w.slot] = w.tag]
               /\ vdisk' = [vdisk EXCEPT ![w.slot] = @ \cup {w.tag}]
               /\ landed' = landed \cup {w.tag}
               /\ UNCHANGED <<flog, written>>
          ELSE /\ flog' = [flog EXCEPT ![w.pos] = w.rec]
               /\ written' = written \cup {w.pos}
               /\ UNCHANGED <<fvals, vdisk, landed>>
  /\ queue' = Tail(queue)
  /\ inflight' = None
  /\ UNCHANGED <<seq, live, log, acked, ordered, durable, vmem, writer,
                 prev, run, runLive, runDisk, fpc, sbMem, sbDisk, released, logged,
                 freedAt, dead, down, drive, failed>>

\* The write in flight fails without landing (ENOSPC, EIO) and is lost. The
\* commit is already published, so the handle fails: no later write starts,
\* and no read, commit or flush is accepted.
LandFails ==
  /\ ~down /\ inflight # None
  /\ failed' = TRUE
  /\ queue' = Tail(queue)
  /\ inflight' = None
  /\ UNCHANGED <<seq, live, log, written, acked, ordered, durable, vmem, vdisk, writer,
                 prev, run, runLive, runDisk, fpc, sbMem, sbDisk, released, logged,
                 freedAt, dead, down, drive, flog, fvals, landed>>

\* The commit a queued write belongs to.
Tag(w) == IF w.kind = "val" THEN w.tag ELSE w.rec.seq

\* The commits the drain has written whole: those before the oldest commit
\* with a write still queued or in flight. The durable flush waits for the
\* drain to pass the writes queued when it started (its ticket), not for an
\* empty queue, so commits queued after it never hold it.
Covered ==
  IF queue = <<>> THEN seq
  ELSE CHOOSE c \in 0..MaxSeq : c + 1 = Tag(Head(queue))

\* The shared durable flush: what the file holds reaches the drive, and the
\* commits the drain has written whole become durable.
FlushEffects ==
  /\ ~down /\ ~failed
  /\ written' = {}
  /\ vdisk' = [s \in Slots |-> {fvals[s]}]
  /\ runDisk' = runDisk \cup {run}
  /\ sbDisk' = {sbMem}
  /\ durable' = Max({durable, Covered})
  /\ logged' = Max({flog[p].mark : p \in 1..MaxSeq} \cup {sbMem.seq, logged})
  /\ acked' = acked \cup (1..Covered)
  /\ UNCHANGED <<seq, live, log, ordered, vmem, writer, prev, run, runLive, sbMem, released, freedAt, dead, down, drive>>
  /\ UNCHANGED fileVars

Flush == FlushEffects /\ UNCHANGED fpc

RunWrite ==
  /\ ~down /\ ~failed /\ fpc = "idle" /\ seq > sbMem.seq
  /\ run' = seq /\ runLive' = live
  /\ fpc' = "written"
  /\ UNCHANGED <<seq, live, log, written, acked, ordered, durable, vmem, vdisk, writer, prev, runDisk, sbMem, sbDisk, released, logged, freedAt, dead>>
  /\ UNCHANGED <<down, drive>> /\ UNCHANGED fileVars

\* The job's syncThrough waits until the durable mark covers the run's seq,
\* so the flush it relies on covers every commit the run holds.
RunFlush ==
  /\ fpc = "written"
  /\ Covered >= run
  /\ FlushEffects
  /\ fpc' = "flushed"

SuperWrite ==
  /\ ~down /\ ~failed /\ fpc = "flushed"
  /\ sbMem' = [seq |-> run, pos |-> run + 1, writer |-> log[run].writer, live |-> runLive]
  /\ sbDisk' = sbDisk \cup {sbMem'}
  /\ fpc' = "idle"
  /\ UNCHANGED <<seq, live, log, written, acked, ordered, durable, vmem, vdisk, writer, prev, run, runLive, runDisk, released, logged, freedAt, dead>>
  /\ UNCHANGED <<down, drive>> /\ UNCHANGED fileVars

\* Release frees log before the durable superblock: the writer's view and the
\* file both lose the record, and no queued write targets it (it is flushed).
ReleaseLog ==
  /\ ~down
  /\ \E p \in 1..MaxSeq :
       /\ p \notin released /\ log[p].seq # 0
       /\ p < sbMem.pos
       /\ sbDisk = {sbMem}
       /\ released' = released \cup {p}
       /\ log' = [log EXCEPT ![p] = Gone]
       /\ flog' = [flog EXCEPT ![p] = Gone]
  /\ UNCHANGED <<seq, live, written, acked, ordered, durable, vmem, vdisk, writer, prev, run, runLive, runDisk, fpc, sbMem, sbDisk, logged, freedAt, dead>>
  /\ UNCHANGED <<down, drive>>
  /\ UNCHANGED <<queue, inflight, fvals, landed, failed>>

\* A crash of the process or the power drops the queue and the write in
\* flight; the drive keeps the flushed file and any subset of the file's
\* writes since (a process crash keeps them all).
Crash ==
  /\ ~down
  /\ \E keep \in SUBSET written, vc \in {f \in [Slots -> 0..MaxSeq \cup {Empty}] : \A s \in Slots : f[s] \in vdisk[s]},
       sb \in sbDisk :
       /\ down' = TRUE
       /\ drive' = [log |-> [p \in 1..MaxSeq |-> IF p \in written /\ p \notin keep THEN Gone ELSE flog[p]],
                    values |-> vc, sb |-> sb, runOk |-> sb.seq = 0 \/ sb.seq \in runDisk]
  /\ queue' = <<>> /\ inflight' = None
  /\ UNCHANGED <<seq, live, log, written, acked, ordered, durable, vmem, vdisk, writer, prev, run, runLive, runDisk, fpc, sbMem, sbDisk, released, logged, freedAt, dead>>
  /\ UNCHANGED <<flog, fvals, landed, failed>>

RecoverFrom(d) ==
  LET sb == d.sb
      Ok(p, pw) == d.log[p].seq = p /\ d.log[p].prev = pw
      RECURSIVE Walk(_, _)
      Walk(p, pw) == IF p > MaxSeq \/ ~Ok(p, pw) THEN p - 1 ELSE Walk(p + 1, d.log[p].writer)
      lastChained == Walk(sb.pos, sb.writer)
      mark == Max({d.log[p].mark : p \in sb.pos..lastChained} \cup {sb.seq})
      bad == {p \in sb.pos..lastChained : p > mark /\ d.values[d.log[p].slot] # p}
  IN IF bad = {} THEN lastChained ELSE Max({sb.pos - 1} \cup {p \in sb.pos..lastChained : \A b \in bad : p < b})

Recovers(d) ==
  LET r == RecoverFrom(d)
  IN /\ d.runOk
     /\ \A a \in acked : a <= r
     /\ r >= d.sb.seq
     /\ \A p \in d.sb.pos..r : d.log[p] \notin dead
     /\ r > d.sb.seq => d.values[d.log[r].slot] = r

\* The writer of the record recovery ended at, which the next record names.
EndWriter(d, r) == IF r = d.sb.seq THEN d.sb.writer ELSE d.log[r].writer

\* Whether recovery cut a whole, chained record after r for its torn values
\* (db.tail with verify). cutTorn erases that record and flushes before the
\* new handle writes: a lost write leaves the old bytes in place, so without
\* the erase a later crash that lands the new handle's value but not its
\* record would show the cut record with a matching value and revive it.
Torn(d, r) == r < MaxSeq /\ d.log[r + 1].seq = r + 1 /\ d.log[r + 1].prev = EndWriter(d, r)

\* Reopen as in Durability.tla, with cutTorn; the new handle starts with an
\* empty queue and the file the drive kept.
Reopen ==
  /\ down /\ writer < MaxWriters
  /\ LET crashed == drive
         r == RecoverFrom(crashed)
         cut == IF Torn(crashed, r) THEN [crashed.log EXCEPT ![r + 1] = Gone] ELSE crashed.log
     IN /\ seq' = r
        /\ live' = IF r = crashed.sb.seq THEN crashed.sb.live ELSE [slot |-> crashed.log[r].slot, tag |-> r]
        /\ log' = cut /\ flog' = cut
        /\ vmem' = crashed.values /\ fvals' = crashed.values
        /\ vdisk' = [s \in Slots |-> {crashed.values[s]}]
        /\ landed' = {crashed.log[p].seq : p \in 1..MaxSeq} \cup {0}
        /\ prev' = IF r = crashed.sb.seq THEN crashed.sb.writer ELSE crashed.log[r].writer
        /\ sbMem' = crashed.sb /\ sbDisk' = {crashed.sb}
        /\ run' = crashed.sb.seq /\ runLive' = crashed.sb.live /\ UNCHANGED runDisk
        /\ acked' = {a \in acked : a <= r} /\ ordered' = {}
        /\ dead' = dead \cup {crashed.log[p] : p \in {q \in (r + 1)..MaxSeq : crashed.log[q].seq # 0}}
        /\ durable' = 0
        /\ logged' = IF r = 0 THEN 0 ELSE Max({crashed.log[p].mark : p \in crashed.sb.pos..r} \cup {crashed.sb.seq})
        /\ freedAt' = [s \in Slots |-> IF s = live'.slot THEN 0 ELSE r]
  /\ written' = {}
  /\ writer' = writer + 1
  /\ fpc' = "idle"
  /\ released' = {}
  /\ queue' = <<>> /\ inflight' = None /\ failed' = FALSE
  /\ down' = FALSE /\ UNCHANGED drive

Done == down /\ writer = MaxWriters /\ UNCHANGED vars

Next ==
  \/ Commit("durable") \/ Commit("ordered") \/ Flush
  \/ Take \/ Land \/ LandFails
  \/ RunWrite \/ RunFlush \/ SuperWrite \/ ReleaseLog
  \/ Crash \/ Reopen \/ Done
Spec == Init /\ [][Next]_vars

\* The writes a read of the writable handle overlays on the file: the write in
\* flight and the queue, oldest first. The write in flight is the queue's head,
\* so the queue alone covers it.
Pending == queue

\* What a read of the writable handle returns: the file under the pending
\* writes, the newest pending write to a place winning.
ReadVal(s) ==
  LET ws == {i \in 1..Len(Pending) : Pending[i].kind = "val" /\ Pending[i].slot = s}
  IN IF ws = {} THEN fvals[s] ELSE Pending[Max(ws)].tag
ReadRec(p) ==
  LET ws == {i \in 1..Len(Pending) : Pending[i].kind = "rec" /\ Pending[i].pos = p}
  IN IF ws = {} THEN flog[p] ELSE Pending[Max(ws)].rec

\* Every crash view recovers every acknowledged commit as a prefix with
\* matching values; the marks never pass what was flushed.
RecoversCommitted == down => Recovers(drive)
MarksFlushed == durable <= seq

\* The queue never holds more than its limit.
QueueBounded == Len(queue) <= QMax

\* The writable handle reads its own writes before they reach the file, until
\* it fails and refuses reads.
ReadsOwnWrites ==
  ~down /\ ~failed => /\ \A s \in Slots : ReadVal(s) = vmem[s]
           /\ \A p \in 1..MaxSeq : ReadRec(p) = log[p]

\* A reader in another process tails the file without checking values: every
\* record the file holds has its value in the file already.
FileRecordsHaveValues ==
  \A p \in 1..MaxSeq : flog[p].seq # 0 => flog[p].seq \in landed

\* Every durable mark the writer hands out names commits whose writes the
\* file holds.
DurableDrained ==
  ~down => \A p \in 1..durable : log[p].seq # 0 => flog[p] = log[p]
====

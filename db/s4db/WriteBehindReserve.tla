---- MODULE WriteBehindReserve ----
\* The reserver of the write-behind queue (write-behind.go) backs the log
\* file's space ahead of the writer, off the writer, so the drain never meets
\* a full filesystem and the writer makes no allocating call. This spec checks
\* it against the writer's appends, the drain, truncation and close.
\*
\* Sizes are in chunks. The writer appends one chunk at a time and asks the
\* reserver to back Ahead chunks past its end (ask, which raises want). An
\* append inside the backed space is queued; one past it waits for the queue
\* to drain and writes directly, which the filesystem allocates. The reserver
\* wakes on a request and takes steps of one chunk under backMtx, each reading
\* want and the stop signal again. A truncate (release) waits for the queued
\* writes past its end, then under backMtx cuts the file, which frees every
\* chunk past it, allocated past the end or not, and lowers backed and want.
\* Close stops the reserver.

EXTENDS Naturals, FiniteSets

MaxEnd == 4
Ahead == 1

VARIABLES
  end,       \* the file end the writer's appends reached
  want,      \* the furthest end the writer asked the reserver to back
  backed,    \* every chunk below backed is allocated
  alloc,     \* the chunks the filesystem holds allocated, as an end
  queue,     \* the ends of the queued writes
  rpc,       \* the reserver: "idle", "run" or "done"
  kicked,    \* a request waits for the reserver
  tgt,       \* the target the reserver read when it woke
  stop,      \* close stopped the reserver
  afterStop  \* chunks the reserver backed after the stop
vars == <<end, want, backed, alloc, queue, rpc, kicked, tgt, stop, afterStop>>

Max(a, b) == IF a > b THEN a ELSE b
Min(a, b) == IF a < b THEN a ELSE b

Init ==
  /\ end = 0 /\ want = 0 /\ backed = 0 /\ alloc = 0
  /\ queue = {} /\ rpc = "idle" /\ kicked = FALSE /\ tgt = 0
  /\ stop = FALSE /\ afterStop = 0

\* The writer appends a chunk: queued inside the backed space, written
\* directly past it once the queue drained. It asks the reserver either way.
Append ==
  /\ ~stop /\ end < MaxEnd
  /\ LET e == end + 1
     IN /\ end' = e
        /\ want' = Max(want, e)
        /\ IF e <= backed
             THEN queue' = queue \cup {e} /\ UNCHANGED alloc
             ELSE queue = {} /\ alloc' = Max(alloc, e) /\ UNCHANGED queue
        /\ kicked' = TRUE
  /\ UNCHANGED <<backed, rpc, tgt, stop, afterStop>>

\* The drain lands a queued write in the file.
Drain ==
  /\ \E e \in queue : queue' = queue \ {e}
  /\ UNCHANGED <<end, want, backed, alloc, rpc, kicked, tgt, stop, afterStop>>

\* The reserver wakes on a request.
Wake ==
  /\ rpc = "idle" /\ kicked /\ ~stop
  /\ rpc' = "run" /\ kicked' = FALSE
  /\ tgt' = want + Ahead
  /\ UNCHANGED <<end, want, backed, alloc, queue, stop, afterStop>>

\* The end the reserver backs to on a step.
Target == want + Ahead

\* One step under backMtx: stop on close, rest at the target, or back one
\* more chunk (fallocate KEEP_SIZE past the end of the file).
Step ==
  /\ rpc = "run"
  /\ IF stop
       THEN rpc' = "done" /\ UNCHANGED <<backed, alloc, afterStop>>
     ELSE IF backed >= Target
       THEN rpc' = "idle" /\ UNCHANGED <<backed, alloc, afterStop>>
     ELSE /\ backed' = backed + 1
          /\ alloc' = Max(alloc, backed + 1)
          /\ afterStop' = IF stop THEN afterStop + 1 ELSE afterStop
          /\ UNCHANGED rpc
  /\ UNCHANGED <<end, want, queue, kicked, tgt, stop>>

\* A truncate to n waits for the queued writes past n, then under backMtx
\* cuts the file, which frees every chunk past n, and lowers backed and want.
Truncate ==
  /\ \E n \in 0..end :
       /\ \A e \in queue : e <= n
       /\ end' = n
       /\ alloc' = Min(alloc, n)
       /\ backed' = Min(backed, n)
       /\ want' = Min(want, n)
  /\ UNCHANGED <<queue, rpc, kicked, tgt, stop, afterStop>>

\* Close drains the queue and stops the reserver.
Close ==
  /\ ~stop /\ queue = {}
  /\ stop' = TRUE
  /\ rpc' = IF rpc = "idle" THEN "done" ELSE rpc
  /\ UNCHANGED <<end, want, backed, alloc, queue, kicked, tgt, afterStop>>

Next == Append \/ Drain \/ Wake \/ Step \/ Truncate \/ Close
Spec == Init /\ [][Next]_vars

\* Every queued write lies in allocated space, so the drain never meets a
\* full filesystem.
QueuedAllocated == \A e \in queue : e <= alloc

\* The backed end is allocated.
BackedAllocated == backed <= alloc

\* The space allocated past the file end never passes the reserve ahead of
\* it: a truncate's freed space is not backed again.
NoRefill == alloc <= end + Ahead

\* The reserver backs nothing after close stopped it.
StopsPromptly == afterStop = 0
====

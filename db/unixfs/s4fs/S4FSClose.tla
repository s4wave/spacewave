---- MODULE S4FSClose ----
\* What a close of a written file guarantees when the served tree is also
\* edited from outside the mount and a store can fail. S4FSFreshness covers the
\* other direction: when the mount sees outside edits.
\*
\* The model is one page of one file. A write reaches the store in three moves:
\* the kernel holds it in a dirty page, writeback sends it to the server, and
\* the server buffers it until a flush or its idle timer stores it. The kernel
\* counts the writes the server accepted and the count known to be stored, and a
\* close sends a flush only when they differ.
\*
\* The server drops a buffered write it cannot store and counts the loss. It
\* answers a write that it could neither buffer nor store with an error. All its
\* replies carry the count, also the one that told the kernel of the file. For an
\* error, or when the count grows, the kernel records one error, which each open
\* file returns once.
\* A program killed in a close leaves without a result, and its flush still runs.
\*
\* Every write and outside edit gets the next stamp, so stamps order them.
\*
\* Guarantee: when a close returns success, every write made through that open
\* file is stored, or something newer is, and none of them replaces an outside
\* edit made after the close. The kernel records at most one error for each lost
\* write.
\*
\* The model leaves out writes through a mapping, which the last release of the
\* file stores, renames, which the server runs while no other request does, and the
\* server's own process being killed, which ends the mount.
EXTENDS Naturals

CONSTANTS Files, MaxStamp, MaxLost

VARIABLES
  clock,    \* newest stamp given to a write or an edit
  page,     \* stamp of the write in the kernel's page, 0 when none
  dirty,    \* the page has a write not sent yet
  sending,  \* stamp of the write under writeback
  wb,       \* step of the writeback
  wbLost,   \* the count of losses in the writeback's reply
  wbErr,    \* the writeback's reply is an error
  written,  \* writes the server accepted, as the kernel counts them
  stored,   \* the count known to be stored
  known,    \* the count of losses every open file was told of
  errseq,   \* errors the kernel recorded for the file
  buf,      \* stamp the server buffers, 0 when none
  lost,     \* the server's count of losses
  failed,   \* writes the server answered with an error
  store,    \* stamp of the stored content
  settled,  \* newest write a successful close covers
  older,    \* settled when the last outside edit was made
  pc,       \* [Files -> step]
  wrote,    \* [Files -> newest write through the open file, 0 when none]
  seen,     \* [Files -> errseq the open file returned or was opened at]
  cap,      \* [Files -> written when the flush was sent]
  got       \* [Files -> the count of losses in the flush's reply]

vars == <<clock, page, dirty, sending, wb, wbLost, wbErr, written, stored, known,
          errseq, buf, lost, failed, store, settled, older, pc, wrote, seen, cap, got>>

writeback == <<page, dirty, sending, wb, wbLost, wbErr, written>>
server == <<buf, lost, failed, store>>
history == <<settled, older>>
files == <<pc, wrote, seen, cap, got>>

Max(a, b) == IF a > b THEN a ELSE b

Init ==
  /\ clock = 0
  /\ page = 0
  /\ dirty = FALSE
  /\ sending = 0
  /\ wb = "none"
  /\ wbLost = 0
  /\ wbErr = FALSE
  /\ written = 0
  /\ stored = 0
  /\ known = 0
  /\ errseq = 0
  /\ buf = 0
  /\ lost = 0
  /\ failed = 0
  /\ store = 0
  /\ settled = 0
  /\ older = 0
  /\ pc = [f \in Files |-> "closed"]
  /\ wrote = [f \in Files |-> 0]
  /\ seen = [f \in Files |-> 0]
  /\ cap = [f \in Files |-> 0]
  /\ got = [f \in Files |-> 0]

Open(f) ==
  /\ pc[f] = "closed"
  /\ clock < MaxStamp
  /\ pc' = [pc EXCEPT ![f] = "open"]
  /\ wrote' = [wrote EXCEPT ![f] = 0]
  /\ seen' = [seen EXCEPT ![f] = errseq]
  /\ UNCHANGED <<clock, writeback, stored, known, errseq, server, history, cap, got>>

Write(f) ==
  /\ pc[f] = "open"
  /\ clock < MaxStamp
  /\ clock' = clock + 1
  /\ page' = clock + 1
  /\ dirty' = TRUE
  /\ wrote' = [wrote EXCEPT ![f] = clock + 1]
  /\ UNCHANGED <<sending, wb, wbLost, wbErr, written, stored, known, errseq, server, history, pc, seen, cap, got>>

\* Someone edits the file outside the mount.
Edit ==
  /\ clock < MaxStamp
  /\ clock' = clock + 1
  /\ store' = clock + 1
  /\ older' = settled
  /\ UNCHANGED <<writeback, stored, known, errseq, buf, lost, failed, settled, files>>

\* Writeback, started by a close or by the kernel itself.
Send ==
  /\ dirty
  /\ wb = "none"
  /\ dirty' = FALSE
  /\ sending' = page
  /\ wb' = "sent"
  /\ UNCHANGED <<clock, page, wbLost, wbErr, written, stored, known, errseq, server, history, files>>

\* The server stores what it buffers before it accepts a write over it.
Accept ==
  /\ wb = "sent"
  /\ wb' = "accepted"
  /\ buf' = sending
  /\ store' = IF buf # 0 THEN buf ELSE store
  /\ wbLost' = lost
  /\ wbErr' = FALSE
  /\ UNCHANGED <<clock, page, dirty, sending, written, stored, known, errseq, lost, failed, history, files>>

\* When the server cannot store the old write, it still accepts the new one.
AcceptOverLoss ==
  /\ wb = "sent"
  /\ buf # 0
  /\ lost + failed < MaxLost
  /\ wb' = "accepted"
  /\ buf' = sending
  /\ lost' = lost + 1
  /\ wbLost' = lost + 1
  /\ wbErr' = FALSE
  /\ UNCHANGED <<clock, page, dirty, sending, written, stored, known, errseq, failed, store, history, files>>

\* A write too large to buffer goes to the store, which can fail. Commit or Lose
\* came first.
Refuse ==
  /\ wb = "sent"
  /\ buf = 0
  /\ lost + failed < MaxLost
  /\ wb' = "accepted"
  /\ failed' = failed + 1
  /\ wbLost' = lost
  /\ wbErr' = TRUE
  /\ UNCHANGED <<clock, page, dirty, sending, written, stored, known, errseq, buf, lost, store, history, files>>

\* The kernel records an error and the count from the reply in one step, and then
\* counts the write.
NoteWrite ==
  /\ wb = "accepted"
  /\ wb' = "noted"
  /\ errseq' = IF wbErr \/ wbLost > known THEN errseq + 1 ELSE errseq
  /\ known' = Max(known, wbLost)
  /\ UNCHANGED <<clock, page, dirty, sending, wbLost, wbErr, written, stored, server, history, files>>

CountWrite ==
  /\ wb = "noted"
  /\ wb' = "counted"
  /\ written' = written + 1
  /\ UNCHANGED <<clock, page, dirty, sending, wbLost, wbErr, stored, known, errseq, server, history, files>>

EndWriteback ==
  /\ wb = "counted"
  /\ wb' = "none"
  /\ UNCHANGED <<clock, page, dirty, sending, wbLost, wbErr, written, stored, known, errseq, server, history, files>>

\* The server's idle timer, a closed handle or another program's request.
Commit ==
  /\ buf # 0
  /\ store' = buf
  /\ buf' = 0
  /\ UNCHANGED <<clock, writeback, stored, known, errseq, lost, failed, history, files>>

Lose ==
  /\ buf # 0
  /\ lost + failed < MaxLost
  /\ buf' = 0
  /\ lost' = lost + 1
  /\ UNCHANGED <<clock, writeback, stored, known, errseq, failed, store, history, files>>

CloseBegin(f) ==
  /\ pc[f] = "open"
  /\ pc' = [pc EXCEPT ![f] = "wait"]
  /\ UNCHANGED <<clock, writeback, stored, known, errseq, server, history, wrote, seen, cap, got>>

\* The page has no write left to send and none under writeback.
CloseWaited(f) ==
  /\ pc[f] = "wait"
  /\ wb = "none"
  /\ ~dirty
  /\ pc' = [pc EXCEPT ![f] = "check"]
  /\ UNCHANGED <<clock, writeback, stored, known, errseq, server, history, wrote, seen, cap, got>>

CloseCheck(f) ==
  /\ pc[f] = "check"
  /\ pc' = [pc EXCEPT ![f] = IF written = stored THEN "return" ELSE "flush"]
  /\ cap' = [cap EXCEPT ![f] = written]
  /\ UNCHANGED <<clock, writeback, stored, known, errseq, server, history, wrote, seen, got>>

\* Commit or Lose may come first, and then nothing is buffered.
FlushServed(f) ==
  /\ pc[f] = "flush"
  /\ buf = 0
  /\ pc' = [pc EXCEPT ![f] = "flushed"]
  /\ got' = [got EXCEPT ![f] = lost]
  /\ UNCHANGED <<clock, writeback, stored, known, errseq, server, history, wrote, seen, cap>>

FlushNote(f) ==
  /\ pc[f] = "flushed"
  /\ pc' = [pc EXCEPT ![f] = "noted"]
  /\ errseq' = IF got[f] > known THEN errseq + 1 ELSE errseq
  /\ known' = Max(known, got[f])
  /\ UNCHANGED <<clock, writeback, stored, server, history, wrote, seen, cap, got>>

FlushReply(f) ==
  /\ pc[f] = "noted"
  /\ pc' = [pc EXCEPT ![f] = "return"]
  /\ stored' = cap[f]
  /\ UNCHANGED <<clock, writeback, known, errseq, server, history, wrote, seen, cap, got>>

\* The close fails when an error was recorded since the file was opened.
CloseReturn(f) ==
  /\ pc[f] = "return"
  /\ pc' = [pc EXCEPT ![f] = "closed"]
  /\ seen' = [seen EXCEPT ![f] = errseq]
  /\ settled' = IF errseq = seen[f] THEN Max(settled, wrote[f]) ELSE settled
  /\ UNCHANGED <<clock, writeback, stored, known, errseq, server, older, wrote, cap, got>>

\* A fatal signal ends the wait of a close.
CloseKilled(f) ==
  /\ pc[f] \in {"wait", "flush", "flushed"}
  /\ pc' = [pc EXCEPT ![f] = "closed"]
  /\ UNCHANGED <<clock, writeback, stored, known, errseq, server, history, wrote, seen, cap, got>>

\* The bounded run ended with nothing left to do.
Finished ==
  /\ clock = MaxStamp
  /\ wb = "none"
  /\ buf = 0
  /\ ~dirty
  /\ \A f \in Files : pc[f] = "closed"
  /\ UNCHANGED vars

Next ==
  \/ Finished
  \/ Edit
  \/ Send
  \/ Accept
  \/ AcceptOverLoss
  \/ Refuse
  \/ NoteWrite
  \/ CountWrite
  \/ EndWriteback
  \/ Commit
  \/ Lose
  \/ \E f \in Files :
       \/ Open(f)
       \/ Write(f)
       \/ CloseBegin(f)
       \/ CloseWaited(f)
       \/ CloseCheck(f)
       \/ FlushServed(f)
       \/ FlushNote(f)
       \/ FlushReply(f)
       \/ CloseReturn(f)
       \/ CloseKilled(f)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ clock \in 0..MaxStamp
  /\ buf \in 0..MaxStamp
  /\ store \in 0..MaxStamp
  /\ settled \in 0..MaxStamp
  /\ lost \in 0..MaxLost
  /\ known <= lost
  /\ stored <= written
  /\ wb \in {"none", "sent", "accepted", "noted", "counted"}
  /\ \A f \in Files : pc[f] \in {"closed", "open", "wait", "check", "flush", "flushed", "noted", "return"}

\* A successful close left its writes, or something newer, in the store.
Stored == store >= settled

\* No write from before a successful close replaces a later outside edit.
EditKept == older = 0 \/ store > older

\* Each error stands for a lost write of its own.
Honest == errseq <= lost + failed

====

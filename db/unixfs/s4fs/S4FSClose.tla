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
\* The server drops a buffered write it cannot store and counts the loss. Its
\* replies carry the count, also the one that told the kernel of the file. When
\* the count grows, the kernel records an error that each open file returns once.
\* A program killed in a close leaves without a result, and its flush still runs.
\*
\* Every write and outside edit gets the next stamp, so stamps order them.
\*
\* Guarantee: when a close returns success, every write made through that open
\* file is stored, or something newer is, and none of them replaces an outside
\* edit made after the close. No open file gets an error unless a write was lost.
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
  written,  \* writes the server accepted, as the kernel counts them
  stored,   \* the count known to be stored
  known,    \* the count of losses every open file was told of
  errseq,   \* errors the kernel recorded for the file
  buf,      \* stamp the server buffers, 0 when none
  lost,     \* the server's count of losses
  store,    \* stamp of the stored content
  settled,  \* newest write a successful close covers
  older,    \* settled when the last outside edit was made
  pc,       \* [Files -> step]
  wrote,    \* [Files -> newest write through the open file, 0 when none]
  seen,     \* [Files -> errseq the open file returned or was opened at]
  cap,      \* [Files -> written when the flush was sent]
  got       \* [Files -> the count of losses in the flush's reply]

vars == <<clock, page, dirty, sending, wb, wbLost, written, stored, known,
          errseq, buf, lost, store, settled, older, pc, wrote, seen, cap, got>>

writeback == <<page, dirty, sending, wb, wbLost, written>>
server == <<buf, lost, store>>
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
  /\ written = 0
  /\ stored = 0
  /\ known = 0
  /\ errseq = 0
  /\ buf = 0
  /\ lost = 0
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
  /\ UNCHANGED <<sending, wb, wbLost, written, stored, known, errseq, server, history, pc, seen, cap, got>>

\* Someone edits the file outside the mount.
Edit ==
  /\ clock < MaxStamp
  /\ clock' = clock + 1
  /\ store' = clock + 1
  /\ older' = settled
  /\ UNCHANGED <<writeback, stored, known, errseq, buf, lost, settled, files>>

\* Writeback, started by a close or by the kernel itself.
Send ==
  /\ dirty
  /\ wb = "none"
  /\ dirty' = FALSE
  /\ sending' = page
  /\ wb' = "sent"
  /\ UNCHANGED <<clock, page, wbLost, written, stored, known, errseq, server, history, files>>

\* The server stores what it buffers before it accepts a write over it. When
\* that fails, the reply is an error and the new write is not accepted.
Accept ==
  /\ wb = "sent"
  /\ wb' = "accepted"
  /\ buf' = sending
  /\ store' = IF buf # 0 THEN buf ELSE store
  /\ wbLost' = lost
  /\ UNCHANGED <<clock, page, dirty, sending, written, stored, known, errseq, lost, history, files>>

Refuse ==
  /\ wb = "sent"
  /\ buf # 0
  /\ lost < MaxLost
  /\ wb' = "accepted"
  /\ buf' = 0
  /\ lost' = lost + 1
  /\ wbLost' = known
  /\ errseq' = errseq + 1
  /\ UNCHANGED <<clock, page, dirty, sending, written, stored, known, store, history, files>>

\* The kernel takes the count from the reply and counts the write.
NoteWrite ==
  /\ wb = "accepted"
  /\ wb' = "noted"
  /\ errseq' = IF wbLost > known THEN errseq + 1 ELSE errseq
  /\ UNCHANGED <<clock, page, dirty, sending, wbLost, written, stored, known, server, history, files>>

CountWrite ==
  /\ wb = "noted"
  /\ wb' = "counted"
  /\ known' = Max(known, wbLost)
  /\ written' = written + 1
  /\ UNCHANGED <<clock, page, dirty, sending, wbLost, stored, errseq, server, history, files>>

EndWriteback ==
  /\ wb = "counted"
  /\ wb' = "none"
  /\ UNCHANGED <<clock, page, dirty, sending, wbLost, written, stored, known, errseq, server, history, files>>

\* The server's idle timer, a closed handle or another program's request.
Commit ==
  /\ buf # 0
  /\ store' = buf
  /\ buf' = 0
  /\ UNCHANGED <<clock, writeback, stored, known, errseq, lost, history, files>>

Lose ==
  /\ buf # 0
  /\ lost < MaxLost
  /\ buf' = 0
  /\ lost' = lost + 1
  /\ UNCHANGED <<clock, writeback, stored, known, errseq, store, history, files>>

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
  /\ UNCHANGED <<clock, writeback, stored, known, server, history, wrote, seen, cap, got>>

FlushReply(f) ==
  /\ pc[f] = "noted"
  /\ pc' = [pc EXCEPT ![f] = "return"]
  /\ known' = Max(known, got[f])
  /\ stored' = cap[f]
  /\ UNCHANGED <<clock, writeback, errseq, server, history, wrote, seen, cap, got>>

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

\* An error stands for a lost write.
Honest == errseq > 0 => lost > 0

====

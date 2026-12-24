---- MODULE S4FSClose ----
\* What a close of a written file guarantees when the served tree is also
\* edited from outside the mount. S4FSFreshness covers the other direction:
\* when the mount sees outside edits.
\*
\* The model is one page of one file. A write reaches the store in three moves:
\* the kernel holds it in a dirty page, writeback sends it to the server, and
\* the server buffers it until a flush or its idle timer stores it. The kernel
\* counts the writes the server accepted and the count known to be stored, and a
\* close sends a flush only when they differ.
\*
\* Every write and outside edit gets the next stamp, so stamps order them.
\*
\* Guarantee: a write is stored when a close that began after it returns, and it
\* never replaces an outside edit made after that.
EXTENDS Naturals

CONSTANTS Closers, MaxStamp

VARIABLES
  clock,    \* newest stamp given to a write or an edit
  page,     \* stamp of the write in the kernel's page, 0 when none
  dirty,    \* the page has a write not sent yet
  sending,  \* stamp of the write under writeback
  wb,       \* step of the writeback
  written,  \* writes the server accepted, as the kernel counts them
  stored,   \* the count known to be stored
  buf,      \* stamp the server buffers, 0 when none
  store,    \* stamp of the stored content
  settled,  \* newest write a returned close covers
  older,    \* settled when the last outside edit was made
  pc,       \* [Closers -> step]
  covers,   \* [Closers -> newest write when the close began]
  cap       \* [Closers -> written when the flush was sent]

vars == <<clock, page, dirty, sending, wb, written, stored, buf, store,
          settled, older, pc, covers, cap>>

writeback == <<page, dirty, sending, wb, written>>
closers == <<pc, covers, cap>>

Init ==
  /\ clock = 0
  /\ page = 0
  /\ dirty = FALSE
  /\ sending = 0
  /\ wb = "none"
  /\ written = 0
  /\ stored = 0
  /\ buf = 0
  /\ store = 0
  /\ settled = 0
  /\ older = 0
  /\ pc = [c \in Closers |-> "idle"]
  /\ covers = [c \in Closers |-> 0]
  /\ cap = [c \in Closers |-> 0]

\* A program writes the page.
Write ==
  /\ clock < MaxStamp
  /\ clock' = clock + 1
  /\ page' = clock + 1
  /\ dirty' = TRUE
  /\ UNCHANGED <<sending, wb, written, stored, buf, store, settled, older, closers>>

\* Someone edits the file outside the mount.
Edit ==
  /\ clock < MaxStamp
  /\ clock' = clock + 1
  /\ store' = clock + 1
  /\ older' = settled
  /\ UNCHANGED <<writeback, stored, buf, settled, closers>>

\* Writeback, started by a close or by the kernel itself.
Send ==
  /\ dirty
  /\ wb = "none"
  /\ dirty' = FALSE
  /\ sending' = page
  /\ wb' = "sent"
  /\ UNCHANGED <<clock, page, written, stored, buf, store, settled, older, closers>>

\* The server stores what it buffers before it accepts a write over it.
Accept ==
  /\ wb = "sent"
  /\ wb' = "accepted"
  /\ buf' = sending
  /\ store' = IF buf # 0 THEN buf ELSE store
  /\ UNCHANGED <<clock, page, dirty, sending, written, stored, settled, older, closers>>

Count ==
  /\ wb = "accepted"
  /\ wb' = "counted"
  /\ written' = written + 1
  /\ UNCHANGED <<clock, page, dirty, sending, stored, buf, store, settled, older, closers>>

EndWriteback ==
  /\ wb = "counted"
  /\ wb' = "none"
  /\ UNCHANGED <<clock, page, dirty, sending, written, stored, buf, store, settled, older, closers>>

\* The server's idle timer.
IdleFlush ==
  /\ buf # 0
  /\ store' = buf
  /\ buf' = 0
  /\ UNCHANGED <<clock, writeback, stored, settled, older, closers>>

CloseBegin(c) ==
  /\ pc[c] = "idle"
  /\ page > settled
  /\ pc' = [pc EXCEPT ![c] = "wait"]
  /\ covers' = [covers EXCEPT ![c] = page]
  /\ UNCHANGED <<clock, writeback, stored, buf, store, settled, older, cap>>

\* The page has no write left to send and none under writeback.
CloseWaited(c) ==
  /\ pc[c] = "wait"
  /\ ~dirty
  /\ wb = "none"
  /\ pc' = [pc EXCEPT ![c] = "check"]
  /\ UNCHANGED <<clock, writeback, stored, buf, store, settled, older, covers, cap>>

CloseCheck(c) ==
  /\ pc[c] = "check"
  /\ pc' = [pc EXCEPT ![c] = IF written = stored THEN "return" ELSE "flush"]
  /\ cap' = [cap EXCEPT ![c] = written]
  /\ UNCHANGED <<clock, writeback, stored, buf, store, settled, older, covers>>

FlushServed(c) ==
  /\ pc[c] = "flush"
  /\ store' = IF buf # 0 THEN buf ELSE store
  /\ buf' = 0
  /\ pc' = [pc EXCEPT ![c] = "flushed"]
  /\ UNCHANGED <<clock, writeback, stored, settled, older, covers, cap>>

FlushReply(c) ==
  /\ pc[c] = "flushed"
  /\ stored' = cap[c]
  /\ pc' = [pc EXCEPT ![c] = "return"]
  /\ UNCHANGED <<clock, writeback, buf, store, settled, older, covers, cap>>

CloseReturn(c) ==
  /\ pc[c] = "return"
  /\ pc' = [pc EXCEPT ![c] = "idle"]
  /\ settled' = IF covers[c] > settled THEN covers[c] ELSE settled
  /\ UNCHANGED <<clock, writeback, stored, buf, store, older, covers, cap>>

\* The bounded run ended with nothing left to store.
Finished ==
  /\ clock = MaxStamp
  /\ wb = "none"
  /\ ~dirty
  /\ buf = 0
  /\ \A c \in Closers : pc[c] = "idle"
  /\ UNCHANGED vars

Next ==
  \/ Finished
  \/ Write
  \/ Edit
  \/ Send
  \/ Accept
  \/ Count
  \/ EndWriteback
  \/ IdleFlush
  \/ \E c \in Closers :
       \/ CloseBegin(c)
       \/ CloseWaited(c)
       \/ CloseCheck(c)
       \/ FlushServed(c)
       \/ FlushReply(c)
       \/ CloseReturn(c)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ clock \in 0..MaxStamp
  /\ page \in 0..MaxStamp
  /\ buf \in 0..MaxStamp
  /\ store \in 0..MaxStamp
  /\ settled \in 0..MaxStamp
  /\ wb \in {"none", "sent", "accepted", "counted"}
  /\ stored <= written
  /\ \A c \in Closers : pc[c] \in {"idle", "wait", "check", "flush", "flushed", "return"}

\* A returned close left its writes, or something newer, in the store.
Stored == store >= settled

\* No write from before a returned close replaces a later outside edit.
EditKept == older = 0 \/ store > older

====

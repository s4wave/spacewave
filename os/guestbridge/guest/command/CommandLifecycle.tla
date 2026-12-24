---- MODULE CommandLifecycle ----
\* Lifecycle of a sandbox's supervised commands: the hosting Device's wait for a
\* World revision, the guest's command table, and one job's process group.
\*
\* Guarantees:
\*   1. A command starts only once the sandbox's mounts serve the revision its
\*      caller asked for, and a retried start never runs it twice.
\*   2. A signal never reaches a process group whose ID may belong to another
\*      process, because the group is only signaled before its leader is reaped.
\*   3. A reader sees the exit only after all output, after every process of the
\*      group is gone, and after the command's slot is free.
\*   4. Close leaves no process behind, including one that was starting.
\*
\* A lost call, stream or connection is Abandon or Replay: it changes the caller
\* and never the command. A process that leaves its group lives until the sandbox
\* ends and is outside this model, as is output it writes after drainGrace.
EXTENDS Naturals, FiniteSets

CONSTANTS Cmds, MaxRunning, MaxOut, MinRev

VARIABLES
  world,     \* 0..MinRev World revision
  mount,     \* 0..MinRev revision the sandbox's mounts serve
  call,      \* [Cmds -> {"idle", "waiting", "sent"}] the caller's start call
  closed,    \* BOOLEAN: Close refuses new commands
  closeDone, \* BOOLEAN: Close returned
  state,     \* [Cmds -> {"none", "starting", "running", "exiting", "retired", "ended"}]
  killed,    \* [Cmds -> BOOLEAN] kill was called
  leader,    \* [Cmds -> {"none", "alive", "zombie", "reaped"}]
  child,     \* [Cmds -> BOOLEAN] a background process of the group is alive
  out,       \* [Cmds -> 0..MaxOut] output the processes wrote
  log,       \* [Cmds -> 0..MaxOut] output the job read into its log
  seen,      \* [Cmds -> 0..MaxOut] output the reader has
  sawExit,   \* [Cmds -> BOOLEAN] the reader has the exit
  starts,    \* [Cmds -> 0..2] processes started for the command ID
  early,     \* BOOLEAN: a command started before its World revision
  stray      \* BOOLEAN: a signal went to a group whose leader was reaped

vars == <<world, mount, call, closed, closeDone, state, killed, leader, child,
          out, log, seen, sawExit, starts, early, stray>>

Init ==
  /\ world = 0
  /\ mount = 0
  /\ call = [c \in Cmds |-> "idle"]
  /\ closed = FALSE
  /\ closeDone = FALSE
  /\ state = [c \in Cmds |-> "none"]
  /\ killed = [c \in Cmds |-> FALSE]
  /\ leader = [c \in Cmds |-> "none"]
  /\ child = [c \in Cmds |-> FALSE]
  /\ out = [c \in Cmds |-> 0]
  /\ log = [c \in Cmds |-> 0]
  /\ seen = [c \in Cmds |-> 0]
  /\ sawExit = [c \in Cmds |-> FALSE]
  /\ starts = [c \in Cmds |-> 0]
  /\ early = FALSE
  /\ stray = FALSE

\* Occupied lists the commands that hold a running slot.
Occupied == {c \in Cmds : state[c] \in {"starting", "running", "exiting"}}

WorldAdvance ==
  /\ world < MinRev
  /\ world' = world + 1
  /\ UNCHANGED <<mount, call, closed, closeDone, state, killed, leader, child, out, log, seen, sawExit, starts, early, stray>>

MountApply ==
  /\ mount < world
  /\ mount' = mount + 1
  /\ UNCHANGED <<world, call, closed, closeDone, state, killed, leader, child, out, log, seen, sawExit, starts, early, stray>>

CallStart(c) ==
  /\ call[c] = "idle"
  /\ call' = [call EXCEPT ![c] = "waiting"]
  /\ UNCHANGED <<world, mount, closed, closeDone, state, killed, leader, child, out, log, seen, sawExit, starts, early, stray>>

Abandon(c) ==
  /\ call[c] # "idle"
  /\ call' = [call EXCEPT ![c] = "idle"]
  /\ UNCHANGED <<world, mount, closed, closeDone, state, killed, leader, child, out, log, seen, sawExit, starts, early, stray>>

RelayStart(c) ==
  /\ call[c] = "waiting"
  /\ mount >= MinRev
  /\ call' = [call EXCEPT ![c] = "sent"]
  /\ UNCHANGED <<world, mount, closed, closeDone, state, killed, leader, child, out, log, seen, sawExit, starts, early, stray>>

ReserveSlot(c) ==
  /\ call[c] = "sent"
  /\ state[c] = "none"
  /\ ~closed
  /\ Cardinality(Occupied) < MaxRunning
  /\ state' = [state EXCEPT ![c] = "starting"]
  /\ call' = [call EXCEPT ![c] = "idle"]
  /\ UNCHANGED <<world, mount, closed, closeDone, killed, leader, child, out, log, seen, sawExit, starts, early, stray>>

ForkFails(c) ==
  /\ state[c] = "starting"
  /\ state' = [state EXCEPT ![c] = "none"]
  /\ killed' = [killed EXCEPT ![c] = FALSE]
  /\ UNCHANGED <<world, mount, call, closed, closeDone, leader, child, out, log, seen, sawExit, starts, early, stray>>

\* Fork publishes the process and applies a kill that came before it.
Fork(c) ==
  /\ state[c] = "starting"
  /\ state' = [state EXCEPT ![c] = "running"]
  /\ leader' = [leader EXCEPT ![c] = IF killed[c] THEN "zombie" ELSE "alive"]
  /\ starts' = [starts EXCEPT ![c] = IF @ < 2 THEN @ + 1 ELSE @]
  /\ early' = (early \/ mount < MinRev)
  /\ UNCHANGED <<world, mount, call, closed, closeDone, killed, child, out, log, seen, sawExit, stray>>

SpawnChild(c) ==
  /\ leader[c] = "alive"
  /\ ~child[c]
  /\ child' = [child EXCEPT ![c] = TRUE]
  /\ UNCHANGED <<world, mount, call, closed, closeDone, state, killed, leader, out, log, seen, sawExit, starts, early, stray>>

WriteOutput(c) ==
  /\ leader[c] = "alive" \/ child[c]
  /\ out[c] < MaxOut
  /\ out' = [out EXCEPT ![c] = @ + 1]
  /\ UNCHANGED <<world, mount, call, closed, closeDone, state, killed, leader, child, log, seen, sawExit, starts, early, stray>>

LeaderExits(c) ==
  /\ leader[c] = "alive"
  /\ leader' = [leader EXCEPT ![c] = "zombie"]
  /\ UNCHANGED <<world, mount, call, closed, closeDone, state, killed, child, out, log, seen, sawExit, starts, early, stray>>

\* Kill is a cancellation's SIGKILL or Close. It holds the job's lock.
Kill(c) ==
  /\ state[c] \in {"starting", "running"}
  /\ ~killed[c]
  /\ killed' = [killed EXCEPT ![c] = TRUE]
  /\ leader' = [leader EXCEPT ![c] = IF @ = "alive" THEN "zombie" ELSE @]
  /\ child' = [child EXCEPT ![c] = FALSE]
  /\ stray' = (stray \/ leader[c] = "reaped")
  /\ UNCHANGED <<world, mount, call, closed, closeDone, state, out, log, seen, sawExit, starts, early>>

\* ObserveExit marks the job exiting and kills the rest of the group under one
\* hold of the job's lock, while the zombie leader still owns the group ID.
ObserveExit(c) ==
  /\ state[c] = "running"
  /\ leader[c] = "zombie"
  /\ state' = [state EXCEPT ![c] = "exiting"]
  /\ child' = [child EXCEPT ![c] = FALSE]
  /\ stray' = (stray \/ leader[c] = "reaped")
  /\ UNCHANGED <<world, mount, call, closed, closeDone, killed, leader, out, log, seen, sawExit, starts, early>>

Reap(c) ==
  /\ state[c] = "exiting"
  /\ leader[c] = "zombie"
  /\ leader' = [leader EXCEPT ![c] = "reaped"]
  /\ UNCHANGED <<world, mount, call, closed, closeDone, state, killed, child, out, log, seen, sawExit, starts, early, stray>>

ReadPipe(c) ==
  /\ log[c] < out[c]
  /\ log' = [log EXCEPT ![c] = @ + 1]
  /\ UNCHANGED <<world, mount, call, closed, closeDone, state, killed, leader, child, out, seen, sawExit, starts, early, stray>>

Retire(c) ==
  /\ state[c] = "exiting"
  /\ leader[c] = "reaped"
  /\ log[c] = out[c]
  /\ state' = [state EXCEPT ![c] = "retired"]
  /\ UNCHANGED <<world, mount, call, closed, closeDone, killed, leader, child, out, log, seen, sawExit, starts, early, stray>>

PublishExit(c) ==
  /\ state[c] = "retired"
  /\ state' = [state EXCEPT ![c] = "ended"]
  /\ UNCHANGED <<world, mount, call, closed, closeDone, killed, leader, child, out, log, seen, sawExit, starts, early, stray>>

ReadLog(c) ==
  /\ seen[c] < log[c]
  /\ seen' = [seen EXCEPT ![c] = @ + 1]
  /\ UNCHANGED <<world, mount, call, closed, closeDone, state, killed, leader, child, out, log, sawExit, starts, early, stray>>

ReadExit(c) ==
  /\ state[c] = "ended"
  /\ seen[c] = log[c]
  /\ ~sawExit[c]
  /\ sawExit' = [sawExit EXCEPT ![c] = TRUE]
  /\ UNCHANGED <<world, mount, call, closed, closeDone, state, killed, leader, child, out, log, seen, starts, early, stray>>

Replay(c) ==
  /\ seen[c] > 0
  /\ seen' = [seen EXCEPT ![c] = 0]
  /\ sawExit' = [sawExit EXCEPT ![c] = FALSE]
  /\ UNCHANGED <<world, mount, call, closed, closeDone, state, killed, leader, child, out, log, starts, early, stray>>

Close ==
  /\ ~closed
  /\ closed' = TRUE
  /\ UNCHANGED <<world, mount, call, closeDone, state, killed, leader, child, out, log, seen, sawExit, starts, early, stray>>

CloseReturns ==
  /\ closed
  /\ ~closeDone
  /\ Occupied = {}
  /\ closeDone' = TRUE
  /\ UNCHANGED <<world, mount, call, closed, state, killed, leader, child, out, log, seen, sawExit, starts, early, stray>>

Next ==
  \/ WorldAdvance
  \/ MountApply
  \/ Close
  \/ CloseReturns
  \/ \E c \in Cmds :
       \/ CallStart(c)
       \/ Abandon(c)
       \/ RelayStart(c)
       \/ ReserveSlot(c)
       \/ ForkFails(c)
       \/ Fork(c)
       \/ SpawnChild(c)
       \/ WriteOutput(c)
       \/ LeaderExits(c)
       \/ Kill(c)
       \/ ObserveExit(c)
       \/ Reap(c)
       \/ ReadPipe(c)
       \/ Retire(c)
       \/ PublishExit(c)
       \/ ReadLog(c)
       \/ ReadExit(c)
       \/ Replay(c)

TypeOK ==
  /\ world \in 0..MinRev
  /\ mount \in 0..MinRev
  /\ call \in [Cmds -> {"idle", "waiting", "sent"}]
  /\ closed \in BOOLEAN
  /\ closeDone \in BOOLEAN
  /\ state \in [Cmds -> {"none", "starting", "running", "exiting", "retired", "ended"}]
  /\ killed \in [Cmds -> BOOLEAN]
  /\ leader \in [Cmds -> {"none", "alive", "zombie", "reaped"}]
  /\ child \in [Cmds -> BOOLEAN]
  /\ out \in [Cmds -> 0..MaxOut]
  /\ log \in [Cmds -> 0..MaxOut]
  /\ seen \in [Cmds -> 0..MaxOut]
  /\ sawExit \in [Cmds -> BOOLEAN]
  /\ starts \in [Cmds -> 0..2]

StartsAfterRevision == ~early

StartsOnce == \A c \in Cmds : starts[c] <= 1

SignalsOwnGroup == ~stray

SlotsBounded == Cardinality(Occupied) <= MaxRunning

ExitIsLast ==
  \A c \in Cmds : sawExit[c] =>
    /\ seen[c] = out[c]
    /\ leader[c] = "reaped"
    /\ ~child[c]
    /\ c \notin Occupied

CloseLeavesNothing ==
  closeDone => \A c \in Cmds : leader[c] \notin {"alive", "zombie"} /\ ~child[c]
====

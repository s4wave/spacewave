---------------------------- MODULE ThreadBaton ----------------------------
\* The handoff between the engine goroutine and the host call goroutines of a
\* process with cooperative threads, in thread.go.
\*
\* One engine goroutine runs all guest code. Each host call of a thread runs
\* on a goroutine of its own, and the right to touch the process, the baton,
\* passes between the two. A call that blocks hands the baton back and waits;
\* when its wait ends it queues its thread and waits for the baton again. The
\* engine goroutine runs the first ready thread: the blocked thread continues
\* in place, and another thread makes the blocked one unwind first.
\*
\* The process ends when its first thread returns, when a thread exits it or
\* replaces its program, or when it is killed. A killed process gives no
\* further thread the baton. Whatever ends it, the engine goroutine waits for
\* every host call goroutine before the instance closes, and a replacement
\* program starts only after that.
\*
\* Abstraction: a thread's guest code, a host call's work and the events
\* that end a wait are single steps. A wait may end at any time, as every
\* wait ends when the process's context does. Memory, stacks, futex queues
\* and signal handlers are left out. Bounds: the threads of the
\* configuration, each created at most once.
EXTENDS FiniteSets, Naturals, Sequences

CONSTANTS Threads, Main

VARIABLES
  th,       \* the state of each thread
  unwound,  \* whether each thread's guest stack is unwound
  e,        \* what the engine goroutine does
  cur,      \* the thread the engine goroutine runs
  ready,    \* the ready threads, first to run first
  killed,   \* whether the process's context ended while it ran
  late,     \* whether a thread got the baton after the process was killed
  inst,     \* whether the instance is open
  exec      \* the progress of replacing the program

vars == <<th, unwound, e, cur, ready, killed, late, inst, exec>>

\* The parts of the state only the end of the process changes.
ending == <<killed, late, inst, exec>>

\* unborn: not created. new: created, never run. guest: no host call in
\* progress. calling: its host call holds the baton. waiting: its host call
\* blocks. queued: its host call finished waiting and wants the baton.
\* exited: its guest call is over. ended: its host call ran to its end after
\* the process was over.
ThreadStates ==
  {"unborn", "new", "guest", "calling", "waiting", "queued", "exited", "ended"}

\* guest: runs the current thread's guest code. event: waits for the current
\* thread's host call to hand the baton back. pick: inside the host import of
\* the blocked current thread, waits for a ready thread. top: outside every
\* guest call, waits for a ready thread. over: the process is over and its
\* host calls are being released. joined: every host call goroutine is gone.
EngineStates == {"guest", "event", "pick", "top", "over", "joined"}

Running == e \notin {"over", "joined"}

InCall(t) == th[t] \in {"calling", "waiting", "queued"}

TypeOK ==
  /\ th \in [Threads -> ThreadStates]
  /\ unwound \in [Threads -> BOOLEAN]
  /\ e \in EngineStates
  /\ cur \in Threads
  /\ ready \in Seq(Threads)
  /\ killed \in BOOLEAN
  /\ late \in BOOLEAN
  /\ inst \in {"open", "closed"}
  /\ exec \in {"none", "pending", "started"}

Init ==
  /\ th = [t \in Threads |-> IF t = Main THEN "guest" ELSE "unborn"]
  /\ unwound = [t \in Threads |-> FALSE]
  /\ e = "guest"
  /\ cur = Main
  /\ ready = <<>>
  /\ killed = FALSE
  /\ late = FALSE
  /\ inst = "open"
  /\ exec = "none"

\* The current thread makes a host call, which takes the baton.
Call ==
  /\ e = "guest"
  /\ th' = [th EXCEPT ![cur] = "calling"]
  /\ e' = "event"
  /\ UNCHANGED <<unwound, cur, ready, ending>>

\* The host call returns. An unwound thread rewinds to take the result.
Return ==
  /\ e = "event"
  /\ th' = [th EXCEPT ![cur] = "guest"]
  /\ unwound' = [unwound EXCEPT ![cur] = FALSE]
  /\ e' = "guest"
  /\ UNCHANGED <<cur, ready, ending>>

\* The host call blocks and hands the baton back.
Park ==
  /\ e = "event"
  /\ th' = [th EXCEPT ![cur] = "waiting"]
  /\ e' = IF unwound[cur] THEN "top" ELSE "pick"
  /\ UNCHANGED <<unwound, cur, ready, ending>>

\* The host call yields: it queues its thread and hands the baton back.
Yield ==
  /\ e = "event"
  /\ th' = [th EXCEPT ![cur] = "queued"]
  /\ ready' = Append(ready, cur)
  /\ e' = IF unwound[cur] THEN "top" ELSE "pick"
  /\ UNCHANGED <<unwound, cur, ending>>

\* The host call creates a thread, which is ready.
Create(u) ==
  /\ e = "event"
  /\ th[u] = "unborn"
  /\ th' = [th EXCEPT ![u] = "new"]
  /\ ready' = Append(ready, u)
  /\ UNCHANGED <<unwound, e, cur, ending>>

\* A blocked host call's wait ends, and it queues its thread.
Wake(t) ==
  /\ th[t] = "waiting"
  /\ th' = [th EXCEPT ![t] = "queued"]
  /\ ready' = Append(ready, t)
  /\ UNCHANGED <<unwound, e, cur, ending>>

\* The process is killed: its context ends, at any time.
Kill ==
  /\ Running
  /\ killed' = TRUE
  /\ UNCHANGED <<th, unwound, e, cur, ready, late, inst, exec>>

\* The engine goroutine, waiting for a ready thread, finds the process
\* killed and ends it.
Stop ==
  /\ e \in {"pick", "top"}
  /\ killed
  /\ e' = "over"
  /\ UNCHANGED <<th, unwound, cur, ready, killed, late, inst, exec>>

\* The engine goroutine takes the first ready thread, unless the process is
\* killed. The blocked current thread gets the baton in place. Another thread
\* makes the current one unwind, then starts, or gets the baton for its host
\* call.
Run ==
  /\ e \in {"pick", "top"}
  /\ ~killed
  /\ late' = killed
  /\ UNCHANGED <<killed, inst, exec>>
  /\ ready /= <<>>
  /\ LET t == Head(ready) IN
       /\ ready' = Tail(ready)
       /\ cur' = t
       /\ unwound' = IF e = "pick" /\ t /= cur
                       THEN [unwound EXCEPT ![cur] = TRUE]
                       ELSE unwound
       /\ th' = [th EXCEPT ![t] = IF th[t] = "new" THEN "guest" ELSE "calling"]
       /\ e' = IF th[t] = "new" THEN "guest" ELSE "event"

Others(t) == Threads \ {t}

\* The current thread ends, by returning or from a host call. The process is
\* over when it was the last.
ThreadExit ==
  /\ e \in {"guest", "event"}
  /\ th' = [th EXCEPT ![cur] = "exited"]
  /\ e' = IF \A u \in Others(cur) : th[u] \in {"unborn", "exited"}
            THEN "over" ELSE "top"
  /\ UNCHANGED <<unwound, cur, ready, ending>>

\* The current thread ends the process, by exiting it or, for the first
\* thread, by returning.
ProcessExit ==
  /\ e \in {"guest", "event"}
  /\ th' = [th EXCEPT ![cur] = "exited"]
  /\ e' = "over"
  /\ UNCHANGED <<unwound, cur, ready, ending>>

\* The current thread's host call replaces the program: it records the
\* program and ends the process, leaving the instance to the engine
\* goroutine.
Exec ==
  /\ e = "event"
  /\ th' = [th EXCEPT ![cur] = "exited"]
  /\ e' = "over"
  /\ exec' = "pending"
  /\ inst' = inst
  /\ UNCHANGED <<unwound, cur, ready, killed, late>>

\* Once the process is over, a host call that waits for the baton runs to its
\* end without it.
Release(t) ==
  /\ e = "over"
  /\ th[t] = "queued"
  /\ th' = [th EXCEPT ![t] = "ended"]
  /\ UNCHANGED <<unwound, e, cur, ready, ending>>

\* The engine goroutine has waited for every host call goroutine.
Join ==
  /\ e = "over"
  /\ \A t \in Threads : ~InCall(t)
  /\ e' = "joined"
  /\ UNCHANGED <<th, unwound, cur, ready, ending>>

\* The engine goroutine closes the instance of the process that is over.
Close ==
  /\ e = "joined"
  /\ inst = "open"
  /\ inst' = "closed"
  /\ UNCHANGED <<th, unwound, e, cur, ready, killed, late, exec>>

\* The engine goroutine starts the program a host call recorded.
Start ==
  /\ inst = "closed"
  /\ exec = "pending"
  /\ exec' = "started"
  /\ UNCHANGED <<th, unwound, e, cur, ready, killed, late, inst>>

\* Nothing happens after the end.
Done ==
  /\ inst = "closed"
  /\ exec /= "pending"
  /\ UNCHANGED vars

Next ==
  \/ Call \/ Return \/ Park \/ Yield \/ Run
  \/ ThreadExit \/ ProcessExit \/ Join \/ Done
  \/ Kill \/ Stop \/ Exec \/ Close \/ Start
  \/ \E u \in Threads : Create(u)
  \/ \E t \in Threads : Wake(t) \/ Release(t)

Spec == Init /\ [][Next]_vars

\* While the process runs, exactly one goroutine holds the baton: the host
\* call of the current thread, or the engine goroutine.
OneBaton ==
  Running =>
    /\ \A t \in Threads : th[t] = "calling" => (t = cur /\ e = "event")
    /\ e = "event" => th[cur] = "calling"
    /\ e = "guest" => (th[cur] = "guest" /\ ~unwound[cur])

\* The ready threads are exactly the new ones and those whose host call
\* wants the baton, each once: no wake is lost and none counts twice.
ReadyMatches ==
  Running =>
    /\ {ready[i] : i \in 1..Len(ready)} = {t \in Threads : th[t] \in {"new", "queued"}}
    /\ Len(ready) = Cardinality({t \in Threads : th[t] \in {"new", "queued"}})

\* Only the current thread's guest stack is in place. Every other thread in
\* a host call is unwound, so the engine goroutine can run another.
OthersUnwound ==
  Running =>
    /\ \A t \in Others(cur) : InCall(t) => unwound[t]
    /\ e = "pick" => ~unwound[cur]
    /\ e = "top" => (unwound[cur] \/ th[cur] = "exited")

\* A thread unwinds only when another thread exists to run.
LoneThreadStays ==
  \A t \in Threads : unwound[t] => \E u \in Others(t) : th[u] /= "unborn"

\* No host call goroutine outlives the process.
JoinedClean ==
  e = "joined" => \A t \in Threads : ~InCall(t)

\* The instance closes, and a replacement program starts, only once every
\* host call goroutine of the process is gone.
InstanceOutlivesCalls ==
  (inst = "closed" \/ exec = "started") => \A t \in Threads : ~InCall(t)

\* A killed process gives no thread the baton.
KilledRunsNothing == ~late

=============================================================================

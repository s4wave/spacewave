-------------------------- MODULE IsoJsInvocation --------------------------
\* One IsoJsHost.ExecutePlugin invocation (host.go), the worker that
\* PluginLifecycle.tla counts as dying until ExecutePlugin returns. This spec
\* proves that boundary: when ExecutePlugin returns, no producer started for
\* the invocation still runs and the result is the cause that began the stop.
\*
\* phase is "boot" while the boot harness imports, "serving" while the event
\* loop runs, "stopping" once any exit began, and "returned" after
\* ExecutePlugin returns. cause latches the first exit: "exit" (std.exit or a
\* finished loop), "failure" (boot or loop error), "cancel" (the caller's
\* context) or "stream" (the host RPC accept loop failed while the run context
\* was live). first is a ghost copy of that latch; result is what
\* ExecutePlugin returns.
\*
\* canceled is the run context, which every host RPC handler context derives
\* from. open is the yamux transport and its pipes. accepting is the accept
\* loop, pumping the stdin pump, and handlers counts host RPC calls whose
\* handler has not returned. Accept admits a call while the transport is open
\* even after cancel, as yamux does; the handler then sees a canceled context.
\* Timer callbacks and stdin chunks reach JS only through the event loop, which
\* has exited before "stopping", so they are not modeled. MaxCalls bounds the
\* calls a plugin makes.
EXTENDS Naturals

CONSTANTS MaxCalls

Causes == {"exit", "failure", "cancel", "stream"}

VARIABLES phase, cause, first, result, canceled, open, accepting, pumping,
          handlers, calls
vars == <<phase, cause, first, result, canceled, open, accepting, pumping,
          handlers, calls>>

TypeOK == /\ phase \in {"boot", "serving", "stopping", "returned"}
          /\ cause \in Causes \cup {"none"} /\ first \in Causes \cup {"none"}
          /\ result \in Causes \cup {"none"}
          /\ canceled \in BOOLEAN /\ open \in BOOLEAN
          /\ accepting \in BOOLEAN /\ pumping \in BOOLEAN
          /\ handlers \in 0..MaxCalls /\ calls \in 0..MaxCalls

Init == /\ phase = "boot" /\ cause = "none" /\ first = "none"
        /\ result = "none" /\ canceled = FALSE /\ open = TRUE
        /\ accepting = TRUE /\ pumping = TRUE /\ handlers = 0 /\ calls = 0

Running == phase \in {"boot", "serving"}

\* Latch keeps the first cause of the stop; a later cause changes nothing.
Latch(c) == /\ cause' = IF cause = "none" THEN c ELSE cause
            /\ first' = IF first = "none" THEN c ELSE first

\* Stop moves a running invocation to stopping; the event loop has returned.
Stop == phase' = IF Running THEN "stopping" ELSE phase

\* The boot harness import succeeds and the event loop starts.
Boot == /\ phase = "boot" /\ ~canceled /\ phase' = "serving"
        /\ UNCHANGED <<cause, first, result, canceled, open, accepting,
                       pumping, handlers, calls>>

\* The boot import or the event loop fails.
Fail == /\ Running /\ Stop /\ Latch("failure")
        /\ UNCHANGED <<result, canceled, open, accepting, pumping, handlers,
                       calls>>

\* The plugin calls std.exit or its event loop runs out of work.
Exit == /\ phase = "serving" /\ Stop /\ Latch("exit")
        /\ UNCHANGED <<result, canceled, open, accepting, pumping, handlers,
                       calls>>

\* The run context is canceled: by the caller while running (the watcher
\* interrupts IsoJS), or by the stop sequence itself once stopping.
Cancel == /\ ~canceled /\ phase # "returned"
          /\ canceled' = TRUE /\ Stop /\ Latch("cancel")
          /\ UNCHANGED <<result, open, accepting, pumping, handlers, calls>>

\* The accept loop fails while the run context is live, such as on garbage
\* written to /dev/out, and cancels the run.
StreamError == /\ accepting /\ open /\ ~canceled /\ phase # "returned"
               /\ accepting' = FALSE /\ canceled' = TRUE
               /\ Stop /\ Latch("stream")
               /\ UNCHANGED <<result, open, pumping, handlers, calls>>

\* The plugin opens a host RPC stream and the accept loop starts its handler.
Accept == /\ accepting /\ open /\ calls < MaxCalls
          /\ handlers' = handlers + 1 /\ calls' = calls + 1
          /\ UNCHANGED <<phase, cause, first, result, canceled, open,
                         accepting, pumping>>

\* A host RPC handler returns, on its own or because its context ended.
Finish == /\ handlers > 0 /\ handlers' = handlers - 1
          /\ UNCHANGED <<phase, cause, first, result, canceled, open,
                         accepting, pumping, calls>>

\* The stop sequence closes the transport and pipes after canceling, which
\* unblocks a plugin write and the stdin pump and fails the accept loop.
CloseTransport == /\ phase = "stopping" /\ canceled /\ open /\ open' = FALSE
                  /\ UNCHANGED <<phase, cause, first, result, canceled,
                                 accepting, pumping, handlers, calls>>

\* The accept loop sees the closed transport and exits; the run context is
\* already canceled, so the teardown error is not a cause.
AcceptExit == /\ accepting /\ ~open /\ accepting' = FALSE
              /\ UNCHANGED <<phase, cause, first, result, canceled, open,
                             pumping, handlers, calls>>

\* The stdin pump reads the closed pipe and exits.
PumpExit == /\ pumping /\ ~open /\ pumping' = FALSE
            /\ UNCHANGED <<phase, cause, first, result, canceled, open,
                           accepting, handlers, calls>>

\* ExecutePlugin returns the latched cause once every producer was joined.
Return == /\ phase = "stopping" /\ canceled /\ ~open
          /\ ~accepting /\ ~pumping /\ handlers = 0
          /\ phase' = "returned" /\ result' = cause
          /\ UNCHANGED <<cause, first, canceled, open, accepting, pumping,
                         handlers, calls>>

\* A returned invocation stays returned.
Done == phase = "returned" /\ UNCHANGED vars

Next == Boot \/ Fail \/ Exit \/ Cancel \/ StreamError \/ Accept \/ Finish
        \/ CloseTransport \/ AcceptExit \/ PumpExit \/ Return \/ Done

\* The stop sequence runs to completion and handlers honor their context.
Spec == /\ Init /\ [][Next]_vars
        /\ WF_vars(phase = "stopping" /\ Cancel)
        /\ WF_vars(CloseTransport) /\ WF_vars(AcceptExit)
        /\ WF_vars(PumpExit) /\ WF_vars(Finish) /\ WF_vars(Return)

\* No host RPC handler, accept loop or stdin pump outlives the return.
NoProducerAfterReturn == phase = "returned" =>
    /\ handlers = 0 /\ ~accepting /\ ~pumping /\ ~open

\* ExecutePlugin returns the cause that began the stop.
ResultIsInitiating == phase = "returned" => result = first /\ result # "none"

\* Once stopping, ExecutePlugin returns.
StopReturns == phase = "stopping" ~> phase = "returned"
============================================================================

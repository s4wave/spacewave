-------------------------- MODULE PluginLifecycle --------------------------
\* Lifecycle of one logical plugin binding in the plugin host scheduler
\* (scheduler/controller.go, plugin-instance.go, selected-plugin.go and
\* execute-plugin.go).
\*
\* held is whether any LoadPlugin reference (AddPluginReference) holds the
\* pluginInstances key. binding is the keyed pluginInstance.execute routine:
\* "setup" runs ensureManifestStore and the access controllers, "retry" waits
\* on the keyed retry backoff after a setup error, "serving" has set the
\* executions and executePluginRoutine contexts, and "stopping" has had its
\* context canceled but not yet run its defers (closeExecutions). Releasing
\* the last reference removes the key: a pending retry timer is stopped at
\* once, a live routine moves to "stopping". "failed" is a routine that
\* exited with an error and is never retried, the behavior before the keyed
\* set had a retry backoff; only mutants reach it.
\*
\* exec is the executePluginRoutine (execSelectedPlugin under execBackoff):
\* "starting" selects a candidate and admits a worker, "admitted" supervises a
\* running worker, "backoff" waits on execBackoff after a startup failure or a
\* crash, and "terminal" is a reported Mismatch. A pass still
\* "starting" when its binding stops finds executionsClosed set (or its
\* context canceled) in admitExecution and admits nothing; closed is
\* executionsClosed. live counts admitted workers; dying counts
\* released workers whose ExecutePlugin has not returned yet.
\*
\* reported is the recorded plugin status error (recordPluginStatusError or
\* finishExecution), cleared by a successful start and by a fresh load.
\* Failures are environment choices bounded by SetupFailures, StartFailures,
\* Crashes and Mismatches; MaxLoads bounds reloads. Host selection, the
\* manifest fetch routines, prepared swaps (PreparedSwap.tla), the startup
\* wait budget and the no-host path, which records a status error the same
\* way as a startup failure, are omitted.
EXTENDS Naturals

CONSTANTS MaxLoads, SetupFailures, StartFailures, Crashes, Mismatches

VARIABLES held, loads, binding, closed, exec, live, dying, reported,
          setupFails, startFails, crashes, mismatches
vars == <<held, loads, binding, closed, exec, live, dying, reported,
          setupFails, startFails, crashes, mismatches>>

TypeOK == /\ held \in BOOLEAN /\ loads \in 0..MaxLoads
          /\ binding \in {"none", "setup", "retry", "failed", "serving", "stopping"}
          /\ closed \in BOOLEAN
          /\ exec \in {"idle", "starting", "admitted", "backoff", "terminal"}
          /\ live \in 0..2 /\ dying \in 0..(MaxLoads + Crashes) /\ reported \in BOOLEAN

Init == /\ held = FALSE /\ loads = 0 /\ binding = "none" /\ closed = TRUE
        /\ exec = "idle" /\ live = 0 /\ dying = 0 /\ reported = FALSE
        /\ setupFails = SetupFailures /\ startFails = StartFailures
        /\ crashes = Crashes /\ mismatches = Mismatches

\* AddPluginReference: AddKeyRef starts a new routine; a routine of a removed
\* key must finish first (the keyed routine waits on its exitedCh).
Load == /\ ~held /\ loads < MaxLoads /\ binding = "none"
        /\ held' = TRUE /\ loads' = loads + 1 /\ binding' = "setup"
        /\ reported' = FALSE
        /\ UNCHANGED <<closed, exec, live, dying, setupFails, startFails,
                       crashes, mismatches>>

\* The last reference is released: RemoveKey cancels the routine context and
\* stops any pending retry timer.
Unload == /\ held /\ held' = FALSE
          /\ binding' = IF binding \in {"setup", "serving"} THEN "stopping" ELSE "none"
          /\ UNCHANGED <<loads, closed, exec, live, dying, reported,
                         setupFails, startFails, crashes, mismatches>>

\* ensureManifestStore or AddController fails: the status error is recorded
\* and the keyed routine retries after its backoff.
SetupFail == /\ binding = "setup" /\ setupFails > 0
             /\ setupFails' = setupFails - 1
             /\ reported' = TRUE /\ binding' = "retry"
             /\ UNCHANGED <<held, loads, closed, exec, live, dying,
                            startFails, crashes, mismatches>>

RetryFire == /\ binding = "retry" /\ held /\ binding' = "setup"
             /\ UNCHANGED <<held, loads, closed, exec, live, dying, reported,
                            setupFails, startFails, crashes, mismatches>>

\* Setup succeeds: executionsClosed is reset and the execute routine starts.
SetupOk == /\ binding = "setup" /\ exec = "idle"
           /\ binding' = "serving" /\ closed' = FALSE /\ exec' = "starting"
           /\ UNCHANGED <<held, loads, live, dying, reported, setupFails,
                          startFails, crashes, mismatches>>

\* admitExecution checks executionsClosed under pluginUpdateMtx; the worker
\* then completes startup and the status error clears.
StartOk == /\ exec = "starting" /\ ~closed
           /\ live' = live + 1 /\ exec' = "admitted" /\ reported' = FALSE
           /\ UNCHANGED <<held, loads, binding, closed, dying, setupFails,
                          startFails, crashes, mismatches>>

\* A pass that finds executions closed or its context canceled admits nothing.
StartReject == /\ exec = "starting" /\ closed
               /\ exec' = "idle"
               /\ UNCHANGED <<held, loads, binding, closed, live, dying,
                              reported, setupFails, startFails, crashes,
                              mismatches>>

\* waitStartup fails: clearExecution releases the worker, finishExecution
\* records the error and the routine returns it for execBackoff.
StartFail == /\ exec = "starting" /\ ~closed /\ startFails > 0
             /\ startFails' = startFails - 1
             /\ reported' = TRUE /\ exec' = "backoff"
             /\ UNCHANGED <<held, loads, binding, closed, live, dying,
                            setupFails, crashes, mismatches>>

\* A startup that proves the manifest cannot start here (a StartupProtocolError,
\* or the memory limit during startup) marks it incompatible, reports it and
\* returns nil: the pass ends without a retry.
Mismatch == /\ exec = "starting" /\ ~closed /\ mismatches > 0
            /\ mismatches' = mismatches - 1
            /\ reported' = TRUE /\ exec' = "terminal"
            /\ UNCHANGED <<held, loads, binding, closed, live, dying,
                           setupFails, startFails, crashes>>

\* The admitted worker exits: superviseExecution clears it, the error is
\* recorded and "admitted plugin exited" restarts the pass after backoff.
Crash == /\ exec = "admitted" /\ live > 0 /\ crashes > 0
         /\ crashes' = crashes - 1
         /\ live' = live - 1 /\ dying' = dying + 1
         /\ reported' = TRUE /\ exec' = "backoff"
         /\ UNCHANGED <<held, loads, binding, closed, setupFails, startFails,
                        mismatches>>

\* execBackoff fires only while the routine context is set.
BackoffFire == /\ exec = "backoff" /\ binding = "serving"
               /\ exec' = "starting"
               /\ UNCHANGED <<held, loads, binding, closed, live, dying,
                              reported, setupFails, startFails, crashes,
                              mismatches>>

\* The canceled binding runs its defers: closeExecutions sets
\* executionsClosed and releases the admitted worker, and ClearContext ends
\* the execute routine; an in-flight pass is left to admission.
Stop == /\ binding = "stopping"
        /\ binding' = "none" /\ closed' = TRUE
        /\ dying' = dying + live /\ live' = 0
        /\ exec' = IF exec = "starting" THEN "starting" ELSE "idle"
        /\ UNCHANGED <<held, loads, reported, setupFails, startFails,
                       crashes, mismatches>>

\* A released worker's context is canceled and ExecutePlugin returns.
WorkerExit == /\ dying > 0 /\ dying' = dying - 1
              /\ UNCHANGED <<held, loads, binding, closed, exec, live,
                             reported, setupFails, startFails, crashes,
                             mismatches>>

Env == Load \/ Unload \/ SetupFail \/ StartFail \/ Mismatch \/ Crash
Next == Env \/ RetryFire \/ SetupOk \/ StartOk \/ StartReject
        \/ BackoffFire \/ Stop \/ WorkerExit

Spec == /\ Init /\ [][Next]_vars
        /\ WF_vars(RetryFire) /\ WF_vars(SetupOk) /\ WF_vars(StartOk)
        /\ WF_vars(StartReject) /\ WF_vars(BackoffFire) /\ WF_vars(Stop)
        /\ WF_vars(WorkerExit)

\* At most one admitted worker runs per binding.
SingleWorker == live <= 1

\* No admitted worker survives closeExecutions.
NoWorkerAfterClose == closed => live = 0

\* A worker runs only under a binding that has not finished stopping.
WorkerHasBinding == live > 0 => binding \in {"serving", "stopping"}

\* Every failed setup, failed start, crash or mismatch is reported.
FailureReported ==
    (binding = "retry" \/ exec \in {"backoff", "terminal"}) => reported

\* A held plugin starts, ends in a reported mismatch, or is released.
HeldPluginStarts == held ~> (~held \/ live > 0 \/ exec = "terminal")

\* An unloaded plugin leaves no running or exiting worker and no binding.
UnloadedStops ==
    ~held ~> (held \/ (binding = "none" /\ live = 0 /\ dying = 0))
=============================================================================

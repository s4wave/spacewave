---- MODULE TimelineRun ----
\* Lifecycle of one service-owned Timeline run: editing/stopped, 3D simulation
\* and replay preview, arming named outputs with local SafetyBounds
\* verification, live execution with operator and sensor gates, hardware-enforced
\* E-stop recovery, exclusive control lease ownership with expiry/loss, stop
\* confirmation with silent outputs requiring readiness checks before rearming,
\* and daemon restart recovery preserving holds while disarming live runs.
EXTENDS Naturals, FiniteSets

VARIABLES phase, boundsLoaded, safetyVerified, actuatorsMoving, estopLatched,
          holders, leaseLost, outputsKnown, lostAckPending, stolenLease,
          outStatus, armedOutputs, actuatedOutputs, readinessRequired,
          holdLostOnRestart
vars == <<phase, boundsLoaded, safetyVerified, actuatorsMoving, estopLatched,
          holders, leaseLost, outputsKnown, lostAckPending, stolenLease,
          outStatus, armedOutputs, actuatedOutputs, readinessRequired,
          holdLostOnRestart>>

Phases == {"stopped", "simulate", "armed", "playing", "holding", "estop"}
Operators == {"op1", "op2"}
Outputs == {"out1", "out2"}
OutputStates == {"ready", "stopped", "unknown"}
ArmTargetSets == {{"out1"}, {"out1", "out2"}}

CanCommand(op) == op \in holders /\ ~leaseLost

Init == /\ phase = "stopped"
        /\ boundsLoaded = FALSE
        /\ safetyVerified = FALSE
        /\ actuatorsMoving = FALSE
        /\ estopLatched = FALSE
        /\ holders = {}
        /\ leaseLost = FALSE
        /\ outputsKnown = TRUE
        /\ lostAckPending = FALSE
        /\ stolenLease = FALSE
        /\ outStatus = [o \in Outputs |-> "ready"]
        /\ armedOutputs = {}
        /\ actuatedOutputs = {}
        /\ readinessRequired = FALSE
        /\ holdLostOnRestart = FALSE

\* An operator acquires the single control lease only when no operator holds it.
AcquireLease(op) ==
  /\ holders = {}
  /\ holders' = {op}
  /\ leaseLost' = FALSE
  /\ stolenLease' = (stolenLease \/ (holders /= {} /\ op \notin holders))
  /\ UNCHANGED <<phase, boundsLoaded, safetyVerified, actuatorsMoving,
                 estopLatched, outputsKnown, lostAckPending, outStatus,
                 armedOutputs, actuatedOutputs, readinessRequired,
                 holdLostOnRestart>>

\* A second operator requesting control while a lease is held sees the current
\* holder and is refused without changing ownership or run state.
RefuseSecondHolder(op) ==
  /\ holders /= {}
  /\ op \notin holders
  /\ UNCHANGED vars

\* The lease holder voluntarily releases control once stopped or in E-stop.
ReleaseLease(op) ==
  /\ op \in holders
  /\ phase \in {"stopped", "estop"}
  /\ holders' = {}
  /\ UNCHANGED <<phase, boundsLoaded, safetyVerified, actuatorsMoving,
                 estopLatched, leaseLost, outputsKnown, lostAckPending,
                 stolenLease, outStatus, armedOutputs, actuatedOutputs,
                 readinessRequired, holdLostOnRestart>>

\* Control lease expires or is lost: stops commands and motion immediately and
\* marks outputs unknown until they report back.
LoseLease ==
  /\ holders /= {}
  /\ holders' = {}
  /\ leaseLost' = TRUE
  /\ actuatorsMoving' = FALSE
  /\ outputsKnown' = FALSE
  /\ lostAckPending' = TRUE
  /\ outStatus' = [o \in Outputs |-> "unknown"]
  /\ armedOutputs' = {}
  /\ actuatedOutputs' = {}
  /\ phase' = IF phase = "estop" THEN "estop" ELSE "stopped"
  /\ boundsLoaded' = IF phase = "estop" THEN boundsLoaded ELSE FALSE
  /\ UNCHANGED <<safetyVerified, estopLatched, stolenLease, readinessRequired,
                 holdLostOnRestart>>

\* Outputs report their safe/confirmed status after a lost lease when no
\* explicit readiness check is required from an unconfirmed stop or restart.
OutputsReport ==
  /\ ~outputsKnown
  /\ ~readinessRequired
  /\ outStatus' = [o \in Outputs |-> "stopped"]
  /\ outputsKnown' = TRUE
  /\ lostAckPending' = FALSE
  /\ UNCHANGED <<phase, boundsLoaded, safetyVerified, actuatorsMoving,
                 estopLatched, holders, leaseLost, stolenLease, armedOutputs,
                 actuatedOutputs, readinessRequired, holdLostOnRestart>>

\* Operator checks readiness across all outputs, clearing unknown and
\* readiness-required blocks once every output confirms ready.
CheckReadiness(op) ==
  /\ CanCommand(op)
  /\ phase \in {"stopped", "estop"}
  /\ (readinessRequired \/ ~outputsKnown)
  /\ outStatus' = [o \in Outputs |-> "ready"]
  /\ outputsKnown' = TRUE
  /\ readinessRequired' = FALSE
  /\ lostAckPending' = FALSE
  /\ UNCHANGED <<phase, boundsLoaded, safetyVerified, actuatorsMoving,
                 estopLatched, holders, leaseLost, stolenLease, armedOutputs,
                 actuatedOutputs, holdLostOnRestart>>

\* Simulate runs virtual fields, media, and simulated agents in the 3D Scene
\* without arming or sending commands to any physical output.
StartSimulate(op) ==
  /\ CanCommand(op)
  /\ phase = "stopped"
  /\ ~estopLatched
  /\ phase' = "simulate"
  /\ safetyVerified' = TRUE
  /\ actuatorsMoving' = FALSE
  /\ armedOutputs' = {}
  /\ actuatedOutputs' = {}
  /\ UNCHANGED <<boundsLoaded, estopLatched, holders, leaseLost,
                 outputsKnown, lostAckPending, stolenLease, outStatus,
                 readinessRequired, holdLostOnRestart>>

\* Scrubbing, looping, editing, and replay while stopped or simulating never
\* actuate any output.
PreviewActivity(op) ==
  /\ CanCommand(op)
  /\ phase \in {"stopped", "simulate"}
  /\ actuatedOutputs' = {}
  /\ UNCHANGED <<phase, boundsLoaded, safetyVerified, actuatorsMoving,
                 estopLatched, holders, leaseLost, outputsKnown,
                 lostAckPending, stolenLease, outStatus, armedOutputs,
                 readinessRequired, holdLostOnRestart>>

StopSimulate(op) ==
  /\ CanCommand(op)
  /\ phase = "simulate"
  /\ phase' = "stopped"
  /\ actuatorsMoving' = FALSE
  /\ armedOutputs' = {}
  /\ actuatedOutputs' = {}
  /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched, holders,
                 leaseLost, outputsKnown, lostAckPending, stolenLease,
                 outStatus, readinessRequired, holdLostOnRestart>>

\* Arming loads the pinned Timeline's SafetyBounds onto only the named target
\* outputs and verifies separation, geofence, and kinematic bounds. Refused if
\* E-stop is latched, without an active lease, while outputs are unknown, or
\* while a readiness check is required.
ArmTimeline(op, targets) ==
  /\ CanCommand(op)
  /\ outputsKnown
  /\ ~readinessRequired
  /\ \A o \in Outputs : outStatus[o] /= "unknown"
  /\ phase = "stopped"
  /\ ~estopLatched
  /\ phase' = "armed"
  /\ boundsLoaded' = TRUE
  /\ safetyVerified' = TRUE
  /\ actuatorsMoving' = FALSE
  /\ armedOutputs' = targets
  /\ actuatedOutputs' = {}
  /\ UNCHANGED <<estopLatched, holders, leaseLost, outputsKnown,
                 lostAckPending, stolenLease, outStatus, readinessRequired,
                 holdLostOnRestart>>

DisarmTimeline(op) ==
  /\ CanCommand(op)
  /\ phase = "armed"
  /\ phase' = "stopped"
  /\ boundsLoaded' = FALSE
  /\ actuatorsMoving' = FALSE
  /\ armedOutputs' = {}
  /\ actuatedOutputs' = {}
  /\ outStatus' = [o \in Outputs |-> IF o \in armedOutputs THEN "stopped" ELSE outStatus[o]]
  /\ UNCHANGED <<safetyVerified, estopLatched, holders, leaseLost,
                 outputsKnown, lostAckPending, stolenLease, readinessRequired,
                 holdLostOnRestart>>

\* Operator calls GO: the TimelineClock advances live and only armed outputs actuate.
CallGo(op) ==
  /\ CanCommand(op)
  /\ outputsKnown
  /\ ~readinessRequired
  /\ phase = "armed"
  /\ boundsLoaded
  /\ safetyVerified
  /\ ~estopLatched
  /\ armedOutputs /= {}
  /\ phase' = "playing"
  /\ actuatorsMoving' = TRUE
  /\ actuatedOutputs' = armedOutputs
  /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched, holders,
                 leaseLost, outputsKnown, lostAckPending, stolenLease,
                 outStatus, armedOutputs, readinessRequired, holdLostOnRestart>>

\* Timeline reaches an operator or sensor gate and holds safely until released.
HitGate ==
  /\ phase = "playing"
  /\ phase' = "holding"
  /\ actuatorsMoving' = FALSE
  /\ actuatedOutputs' = {}
  /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched, holders,
                 leaseLost, outputsKnown, lostAckPending, stolenLease,
                 outStatus, armedOutputs, readinessRequired, holdLostOnRestart>>

\* Operator confirms GO or spatial sensor condition is met.
ReleaseGate(op) ==
  /\ CanCommand(op)
  /\ outputsKnown
  /\ ~readinessRequired
  /\ phase = "holding"
  /\ boundsLoaded
  /\ safetyVerified
  /\ ~estopLatched
  /\ armedOutputs /= {}
  /\ phase' = "playing"
  /\ actuatorsMoving' = TRUE
  /\ actuatedOutputs' = armedOutputs
  /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched, holders,
                 leaseLost, outputsKnown, lostAckPending, stolenLease,
                 outStatus, armedOutputs, readinessRequired, holdLostOnRestart>>

\* Timeline finishes or stops cleanly when all armed outputs confirm stopped.
FinishRun ==
  /\ phase \in {"playing", "holding"}
  /\ phase' = "stopped"
  /\ boundsLoaded' = FALSE
  /\ actuatorsMoving' = FALSE
  /\ armedOutputs' = {}
  /\ actuatedOutputs' = {}
  /\ outStatus' = [o \in Outputs |-> IF o \in armedOutputs THEN "stopped" ELSE outStatus[o]]
  /\ UNCHANGED <<safetyVerified, estopLatched, holders, leaseLost,
                 outputsKnown, lostAckPending, stolenLease, readinessRequired,
                 holdLostOnRestart>>

\* Stopping a live run when one output confirms stopped and another stays silent:
\* the run shows one stopped and one unknown, and refuses rearming until
\* readiness is checked again.
StopWithSilentOutput(op) ==
  /\ CanCommand(op)
  /\ phase \in {"armed", "playing", "holding"}
  /\ armedOutputs = Outputs
  /\ phase' = "stopped"
  /\ boundsLoaded' = FALSE
  /\ actuatorsMoving' = FALSE
  /\ armedOutputs' = {}
  /\ actuatedOutputs' = {}
  /\ outStatus' = [o \in Outputs |-> IF o = "out1" THEN "stopped" ELSE "unknown"]
  /\ outputsKnown' = FALSE
  /\ readinessRequired' = TRUE
  /\ UNCHANGED <<safetyVerified, estopLatched, holders, leaseLost,
                 lostAckPending, stolenLease, holdLostOnRestart>>

\* Any physical/virtual E-stop or local watchdog timeout halts motion and latches fault.
TriggerEstop ==
  /\ phase \in {"armed", "playing", "holding"}
  /\ phase' = "estop"
  /\ actuatorsMoving' = FALSE
  /\ estopLatched' = TRUE
  /\ armedOutputs' = {}
  /\ actuatedOutputs' = {}
  /\ UNCHANGED <<boundsLoaded, safetyVerified, holders, leaseLost,
                 outputsKnown, lostAckPending, stolenLease, outStatus,
                 readinessRequired, holdLostOnRestart>>

\* Clearing E-stop requires an active lease holder once outputs report safe;
\* always returns to stopped, never directly to playing.
ClearEstop(op) ==
  /\ CanCommand(op)
  /\ outputsKnown
  /\ ~readinessRequired
  /\ phase = "estop"
  /\ phase' = "stopped"
  /\ boundsLoaded' = FALSE
  /\ actuatorsMoving' = FALSE
  /\ estopLatched' = FALSE
  /\ actuatedOutputs' = {}
  /\ UNCHANGED <<safetyVerified, holders, leaseLost, outputsKnown,
                 lostAckPending, stolenLease, outStatus, armedOutputs,
                 readinessRequired, holdLostOnRestart>>

\* Restarting the daemon during a hold keeps the hold intact with zero motion;
\* an operator must acquire control before issuing GO or Stop.
RestartDuringHold ==
  /\ phase = "holding"
  /\ phase' = "holding"
  /\ holdLostOnRestart' = (holdLostOnRestart \/ phase' /= "holding")
  /\ actuatorsMoving' = FALSE
  /\ actuatedOutputs' = {}
  /\ holders' = {}
  /\ leaseLost' = FALSE
  /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched, outputsKnown,
                 lostAckPending, stolenLease, outStatus, armedOutputs,
                 readinessRequired>>

\* Restarting the daemon during a live armed or playing run returns disarmed
\* (stopped) with zero live motion and marks outputs unknown until readiness is
\* checked again.
RestartDuringRun ==
  /\ phase \in {"armed", "playing"}
  /\ phase' = "stopped"
  /\ boundsLoaded' = FALSE
  /\ actuatorsMoving' = FALSE
  /\ holders' = {}
  /\ leaseLost' = FALSE
  /\ armedOutputs' = {}
  /\ actuatedOutputs' = {}
  /\ outStatus' = [o \in Outputs |-> IF o \in armedOutputs THEN "unknown" ELSE outStatus[o]]
  /\ outputsKnown' = FALSE
  /\ readinessRequired' = TRUE
  /\ UNCHANGED <<safetyVerified, estopLatched, lostAckPending, stolenLease,
                 holdLostOnRestart>>

Next == \/ (\E op \in Operators :
              \/ AcquireLease(op)
              \/ RefuseSecondHolder(op)
              \/ ReleaseLease(op)
              \/ CheckReadiness(op)
              \/ StartSimulate(op)
              \/ PreviewActivity(op)
              \/ StopSimulate(op)
              \/ (\E targets \in ArmTargetSets : ArmTimeline(op, targets))
              \/ DisarmTimeline(op)
              \/ CallGo(op)
              \/ ReleaseGate(op)
              \/ StopWithSilentOutput(op)
              \/ ClearEstop(op))
        \/ LoseLease
        \/ OutputsReport
        \/ HitGate
        \/ FinishRun
        \/ TriggerEstop
        \/ RestartDuringHold
        \/ RestartDuringRun

TypeOK == /\ phase \in Phases
          /\ boundsLoaded \in BOOLEAN
          /\ safetyVerified \in BOOLEAN
          /\ actuatorsMoving \in BOOLEAN
          /\ estopLatched \in BOOLEAN
          /\ holders \subseteq Operators
          /\ leaseLost \in BOOLEAN
          /\ outputsKnown \in BOOLEAN
          /\ lostAckPending \in BOOLEAN
          /\ stolenLease \in BOOLEAN
          /\ outStatus \in [Outputs -> OutputStates]
          /\ armedOutputs \subseteq Outputs
          /\ actuatedOutputs \subseteq Outputs
          /\ readinessRequired \in BOOLEAN
          /\ holdLostOnRestart \in BOOLEAN

\* Rule 1: Physical actuators never move unless playing, bounds loaded, safety verified, and E-stop clear.
NoMotionWithoutSafety == actuatorsMoving => (phase = "playing" /\ boundsLoaded /\ safetyVerified /\ ~estopLatched)

\* Rule 2: A latched E-stop never permits arming or live playback.
NoArmOrPlayWhenEstopLatched == estopLatched => phase \notin {"armed", "playing"}

\* Rule 3: Simulation never moves physical actuators or arms outputs.
SimulateNeverActuates == phase = "simulate" => (~actuatorsMoving /\ armedOutputs = {} /\ actuatedOutputs = {})

\* Rule 4: In E-stop, motion is stopped and the fault stays latched until cleared.
EstopHaltsAndLatches == phase = "estop" => (~actuatorsMoving /\ estopLatched /\ actuatedOutputs = {})

\* Rule 5: At most one operator holds the control lease at any time.
SingleLeaseHolder == Cardinality(holders) <= 1

\* Rule 6: A second operator can never steal an active control lease.
NoLeaseTakeover == ~stolenLease

\* Rule 7: No simulation, armed, or playing run continues without an active control lease.
NoRunWithoutLease == phase \in {"simulate", "armed", "playing"} => (Cardinality(holders) = 1 /\ ~leaseLost)

\* Rule 8: A lost lease stops commands and halts motion.
LostLeaseStopsCommands == leaseLost => (holders = {} /\ ~actuatorsMoving /\ actuatedOutputs = {} /\ phase \in {"stopped", "estop"})

\* Rule 9: Outputs stay unknown until reported or checked, and no live phase runs with unknown outputs.
UnknownOutputsUntilReported ==
  /\ (lostAckPending => ~outputsKnown)
  /\ ((\E o \in Outputs : outStatus[o] = "unknown") => ~outputsKnown)
  /\ (~outputsKnown => (phase \notin {"armed", "playing", "holding"} /\ ~actuatorsMoving))

\* Rule 10: After an unconfirmed stop or restart from a live run, rearming is refused until readiness is checked again.
ReadinessBeforeRearm ==
  readinessRequired => (~outputsKnown /\ phase \notin {"armed", "playing", "holding"} /\ ~actuatorsMoving)

\* Rule 11: Non-live actions never actuate outputs, and live execution actuates only named armed outputs.
OnlyArmedNamedOutputsActuate ==
  /\ actuatedOutputs \subseteq armedOutputs
  /\ (actuatorsMoving <=> actuatedOutputs /= {})
  /\ (phase \in {"stopped", "simulate"} => (armedOutputs = {} /\ actuatedOutputs = {}))

\* Rule 12: Restarting the daemon during a hold preserves the hold.
HoldSurvivesRestart == ~holdLostOnRestart
====

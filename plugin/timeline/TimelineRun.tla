---- MODULE TimelineRun ----
\* Lifecycle of one service-owned Timeline run: editing/stopped, 3D simulation
\* preview, arming with local SafetyBounds verification, live execution with
\* operator and sensor gates, hardware-enforced E-stop recovery, exclusive
\* control lease ownership with expiry/loss, and output confirmation after
\* lease loss.
EXTENDS Naturals, FiniteSets

VARIABLES phase, boundsLoaded, safetyVerified, actuatorsMoving, estopLatched,
          holders, leaseLost, outputsKnown, lostAckPending, stolenLease
vars == <<phase, boundsLoaded, safetyVerified, actuatorsMoving, estopLatched,
          holders, leaseLost, outputsKnown, lostAckPending, stolenLease>>

Phases == {"stopped", "simulate", "armed", "playing", "holding", "estop"}
Operators == {"op1", "op2"}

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

\* An operator acquires the single control lease only when no operator holds it.
AcquireLease(op) ==
  /\ holders = {}
  /\ holders' = {op}
  /\ leaseLost' = FALSE
  /\ stolenLease' = (stolenLease \/ (holders /= {} /\ op \notin holders))
  /\ UNCHANGED <<phase, boundsLoaded, safetyVerified, actuatorsMoving,
                 estopLatched, outputsKnown, lostAckPending>>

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
                 estopLatched, leaseLost, outputsKnown, lostAckPending, stolenLease>>

\* Control lease expires or is lost: stops commands and motion immediately and
\* marks outputs unknown until they report back.
LoseLease ==
  /\ holders /= {}
  /\ holders' = {}
  /\ leaseLost' = TRUE
  /\ actuatorsMoving' = FALSE
  /\ outputsKnown' = FALSE
  /\ lostAckPending' = TRUE
  /\ phase' = IF phase = "estop" THEN "estop" ELSE "stopped"
  /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched, stolenLease>>

\* Outputs report their safe/confirmed status after a lost lease.
OutputsReport ==
  /\ ~outputsKnown
  /\ outputsKnown' = TRUE
  /\ lostAckPending' = FALSE
  /\ UNCHANGED <<phase, boundsLoaded, safetyVerified, actuatorsMoving,
                 estopLatched, holders, leaseLost, stolenLease>>

\* Simulate runs virtual fields, media, and simulated agents in the 3D Scene
\* without arming or moving physical actuators.
StartSimulate(op) ==
  /\ CanCommand(op)
  /\ phase = "stopped"
  /\ ~estopLatched
  /\ phase' = "simulate"
  /\ safetyVerified' = TRUE
  /\ actuatorsMoving' = FALSE
  /\ UNCHANGED <<boundsLoaded, estopLatched, holders, leaseLost,
                 outputsKnown, lostAckPending, stolenLease>>

StopSimulate(op) ==
  /\ CanCommand(op)
  /\ phase = "simulate"
  /\ phase' = "stopped"
  /\ actuatorsMoving' = FALSE
  /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched, holders,
                 leaseLost, outputsKnown, lostAckPending, stolenLease>>

\* Arming loads the pinned Timeline's SafetyBounds onto every actuating Device
\* and verifies separation, geofence, and kinematic bounds. Refused if E-stop
\* is latched, without an active lease, or while outputs are unknown.
ArmTimeline(op) ==
  /\ CanCommand(op)
  /\ outputsKnown
  /\ phase = "stopped"
  /\ ~estopLatched
  /\ phase' = "armed"
  /\ boundsLoaded' = TRUE
  /\ safetyVerified' = TRUE
  /\ actuatorsMoving' = FALSE
  /\ UNCHANGED <<estopLatched, holders, leaseLost,
                 outputsKnown, lostAckPending, stolenLease>>

DisarmTimeline(op) ==
  /\ CanCommand(op)
  /\ phase = "armed"
  /\ phase' = "stopped"
  /\ actuatorsMoving' = FALSE
  /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched, holders,
                 leaseLost, outputsKnown, lostAckPending, stolenLease>>

\* Operator calls GO: the TimelineClock advances live and armed actuators follow tracks.
CallGo(op) ==
  /\ CanCommand(op)
  /\ outputsKnown
  /\ phase = "armed"
  /\ boundsLoaded
  /\ safetyVerified
  /\ ~estopLatched
  /\ phase' = "playing"
  /\ actuatorsMoving' = TRUE
  /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched, holders,
                 leaseLost, outputsKnown, lostAckPending, stolenLease>>

\* Timeline reaches an operator or sensor gate and holds safely until released.
HitGate ==
  /\ phase = "playing"
  /\ phase' = "holding"
  /\ actuatorsMoving' = FALSE
  /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched, holders,
                 leaseLost, outputsKnown, lostAckPending, stolenLease>>

\* Operator confirms GO or spatial sensor condition is met.
ReleaseGate(op) ==
  /\ CanCommand(op)
  /\ outputsKnown
  /\ phase = "holding"
  /\ boundsLoaded
  /\ safetyVerified
  /\ ~estopLatched
  /\ phase' = "playing"
  /\ actuatorsMoving' = TRUE
  /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched, holders,
                 leaseLost, outputsKnown, lostAckPending, stolenLease>>

\* Timeline finishes cleanly and disarms actuators.
FinishRun ==
  /\ phase \in {"playing", "holding"}
  /\ phase' = "stopped"
  /\ actuatorsMoving' = FALSE
  /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched, holders,
                 leaseLost, outputsKnown, lostAckPending, stolenLease>>

\* Any physical/virtual E-stop or local watchdog timeout halts motion and latches fault.
TriggerEstop ==
  /\ phase \in {"armed", "playing", "holding"}
  /\ phase' = "estop"
  /\ actuatorsMoving' = FALSE
  /\ estopLatched' = TRUE
  /\ UNCHANGED <<boundsLoaded, safetyVerified, holders, leaseLost,
                 outputsKnown, lostAckPending, stolenLease>>

\* Clearing E-stop requires an active lease holder once outputs report safe;
\* always returns to stopped, never directly to playing.
ClearEstop(op) ==
  /\ CanCommand(op)
  /\ outputsKnown
  /\ phase = "estop"
  /\ phase' = "stopped"
  /\ actuatorsMoving' = FALSE
  /\ estopLatched' = FALSE
  /\ UNCHANGED <<boundsLoaded, safetyVerified, holders, leaseLost,
                 outputsKnown, lostAckPending, stolenLease>>

Next == \/ (\E op \in Operators :
              \/ AcquireLease(op)
              \/ RefuseSecondHolder(op)
              \/ ReleaseLease(op)
              \/ StartSimulate(op)
              \/ StopSimulate(op)
              \/ ArmTimeline(op)
              \/ DisarmTimeline(op)
              \/ CallGo(op)
              \/ ReleaseGate(op)
              \/ ClearEstop(op))
        \/ LoseLease
        \/ OutputsReport
        \/ HitGate
        \/ FinishRun
        \/ TriggerEstop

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

\* Rule 1: Physical actuators never move unless playing, bounds loaded, safety verified, and E-stop clear.
NoMotionWithoutSafety == actuatorsMoving => (phase = "playing" /\ boundsLoaded /\ safetyVerified /\ ~estopLatched)

\* Rule 2: A latched E-stop never permits arming or live playback.
NoArmOrPlayWhenEstopLatched == estopLatched => phase \notin {"armed", "playing"}

\* Rule 3: Simulation never moves physical actuators.
SimulateNeverActuates == phase = "simulate" => ~actuatorsMoving

\* Rule 4: In E-stop, motion is stopped and the fault stays latched until cleared.
EstopHaltsAndLatches == phase = "estop" => (~actuatorsMoving /\ estopLatched)

\* Rule 5: At most one operator holds the control lease at any time.
SingleLeaseHolder == Cardinality(holders) <= 1

\* Rule 6: A second operator can never steal an active control lease.
NoLeaseTakeover == ~stolenLease

\* Rule 7: No simulation or live run continues without an active control lease.
NoRunWithoutLease == phase \in {"simulate", "armed", "playing", "holding"} => (Cardinality(holders) = 1 /\ ~leaseLost)

\* Rule 8: A lost lease stops commands and halts motion.
LostLeaseStopsCommands == leaseLost => (holders = {} /\ ~actuatorsMoving /\ phase \in {"stopped", "estop"})

\* Rule 9: Outputs stay unknown after a lost lease until they report, and no live phase runs with unknown outputs.
UnknownOutputsUntilReported == (lostAckPending => ~outputsKnown) /\ (~outputsKnown => (phase \notin {"armed", "playing", "holding"} /\ ~actuatorsMoving))
====

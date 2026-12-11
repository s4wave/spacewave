---- MODULE TimelineRun ----
\* Lifecycle of one Timeline run: editing/stopped, 3D simulation preview,
\* arming with local SafetyBounds verification, live execution with operator
\* and sensor gates, and hardware-enforced E-stop recovery.
EXTENDS Naturals

VARIABLES phase, boundsLoaded, safetyVerified, actuatorsMoving, estopLatched
vars == <<phase, boundsLoaded, safetyVerified, actuatorsMoving, estopLatched>>

Phases == {"stopped", "simulate", "armed", "playing", "holding", "estop"}

Init == /\ phase = "stopped"
        /\ boundsLoaded = FALSE
        /\ safetyVerified = FALSE
        /\ actuatorsMoving = FALSE
        /\ estopLatched = FALSE

\* Simulate runs virtual fields, media, and simulated agents in the 3D Scene
\* without arming or moving physical actuators.
StartSimulate == /\ phase = "stopped"
                 /\ phase' = "simulate"
                 /\ safetyVerified' = TRUE
                 /\ actuatorsMoving' = FALSE
                 /\ UNCHANGED <<boundsLoaded, estopLatched>>

StopSimulate == /\ phase = "simulate"
                /\ phase' = "stopped"
                /\ actuatorsMoving' = FALSE
                /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched>>

\* Arming loads the pinned Timeline's SafetyBounds onto every actuating Device
\* and verifies separation, geofence, and kinematic bounds. Refused if E-stop is latched.
ArmTimeline == /\ phase = "stopped"
               /\ ~estopLatched
               /\ phase' = "armed"
               /\ boundsLoaded' = TRUE
               /\ safetyVerified' = TRUE
               /\ actuatorsMoving' = FALSE
               /\ UNCHANGED <<estopLatched>>

DisarmTimeline == /\ phase = "armed"
                  /\ phase' = "stopped"
                  /\ actuatorsMoving' = FALSE
                  /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched>>

\* Operator calls GO: the TimelineClock advances live and armed actuators follow tracks.
CallGo == /\ phase = "armed"
          /\ boundsLoaded
          /\ safetyVerified
          /\ ~estopLatched
          /\ phase' = "playing"
          /\ actuatorsMoving' = TRUE
          /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched>>

\* Timeline reaches an operator or sensor gate and holds safely until released.
HitGate == /\ phase = "playing"
           /\ phase' = "holding"
           /\ actuatorsMoving' = FALSE
           /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched>>

\* Operator confirms GO or spatial sensor condition is met.
ReleaseGate == /\ phase = "holding"
               /\ boundsLoaded
               /\ safetyVerified
               /\ ~estopLatched
               /\ phase' = "playing"
               /\ actuatorsMoving' = TRUE
               /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched>>

\* Timeline finishes cleanly and disarms actuators.
FinishRun == /\ phase \in {"playing", "holding"}
             /\ phase' = "stopped"
             /\ actuatorsMoving' = FALSE
             /\ UNCHANGED <<boundsLoaded, safetyVerified, estopLatched>>

\* Any physical/virtual E-stop or local watchdog timeout halts motion and latches fault.
TriggerEstop == /\ phase \in {"armed", "playing", "holding"}
                /\ phase' = "estop"
                /\ actuatorsMoving' = FALSE
                /\ estopLatched' = TRUE
                /\ UNCHANGED <<boundsLoaded, safetyVerified>>

\* Clearing E-stop requires explicit operator action once actuators report safe;
\* always returns to stopped, never directly to playing.
ClearEstop == /\ phase = "estop"
              /\ phase' = "stopped"
              /\ actuatorsMoving' = FALSE
              /\ estopLatched' = FALSE
              /\ UNCHANGED <<boundsLoaded, safetyVerified>>

Next == \/ StartSimulate
        \/ StopSimulate
        \/ ArmTimeline
        \/ DisarmTimeline
        \/ CallGo
        \/ HitGate
        \/ ReleaseGate
        \/ FinishRun
        \/ TriggerEstop
        \/ ClearEstop

TypeOK == /\ phase \in Phases
          /\ boundsLoaded \in BOOLEAN
          /\ safetyVerified \in BOOLEAN
          /\ actuatorsMoving \in BOOLEAN
          /\ estopLatched \in BOOLEAN

\* Rule 1: Physical actuators never move unless playing, bounds loaded, safety verified, and E-stop clear.
NoMotionWithoutSafety == actuatorsMoving => (phase = "playing" /\ boundsLoaded /\ safetyVerified /\ ~estopLatched)

\* Rule 2: A latched E-stop never permits arming or live playback.
NoArmOrPlayWhenEstopLatched == estopLatched => phase \notin {"armed", "playing"}

\* Rule 3: Simulation never moves physical actuators.
SimulateNeverActuates == phase = "simulate" => ~actuatorsMoving

\* Rule 4: In E-stop, motion is stopped and the fault stays latched until cleared.
EstopHaltsAndLatches == phase = "estop" => (~actuatorsMoving /\ estopLatched)
====

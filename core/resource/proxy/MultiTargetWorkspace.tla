---- MODULE MultiTargetWorkspace ----
\* State machine for one Spacewave UI shell concurrently attaching to multiple
\* RuntimeTargets (e.g., local Mac daemon + remote forge/thumper/SkiffOS),
\* upgrading only same-machine attached targets to direct s4db ReadOnly reads.

EXTENDS Naturals

Targets == {"local", "remote"}
ConnPhases == {"detached", "connecting", "attached", "reconnecting"}
ReadPlanes == {"none", "srpc", "s4db_ro"}

VARIABLES conn, readPlane, activeView, localWriters
vars == <<conn, readPlane, activeView, localWriters>>

Init ==
  /\ conn = [t \in Targets |-> "detached"]
  /\ readPlane = [t \in Targets |-> "none"]
  /\ activeView = "none"
  /\ localWriters = 0

MountTarget(t) ==
  /\ t \in Targets
  /\ conn[t] = "detached"
  /\ conn' = [conn EXCEPT ![t] = "connecting"]
  /\ localWriters' = IF t = "local" THEN 1 ELSE localWriters
  /\ UNCHANGED <<readPlane, activeView>>

ConnectSucceed(t) ==
  /\ t \in Targets
  /\ conn[t] = "connecting"
  /\ conn' = [conn EXCEPT ![t] = "attached"]
  /\ readPlane' = [readPlane EXCEPT ![t] = IF t = "local" THEN "s4db_ro" ELSE "srpc"]
  /\ activeView' = IF activeView = "none" THEN t ELSE activeView
  /\ UNCHANGED localWriters

FocusTarget(t) ==
  /\ t \in Targets
  /\ conn[t] \in {"attached", "reconnecting"}
  /\ activeView # t
  /\ activeView' = t
  /\ UNCHANGED <<conn, readPlane, localWriters>>

TargetConnectionLost(t) ==
  /\ t \in Targets
  /\ conn[t] = "attached"
  /\ conn' = [conn EXCEPT ![t] = "reconnecting"]
  /\ readPlane' = [readPlane EXCEPT ![t] = "none"]
  /\ UNCHANGED <<activeView, localWriters>>

TargetReconnectSucceed(t) ==
  /\ t \in Targets
  /\ conn[t] = "reconnecting"
  /\ conn' = [conn EXCEPT ![t] = "attached"]
  /\ readPlane' = [readPlane EXCEPT ![t] = IF t = "local" THEN "s4db_ro" ELSE "srpc"]
  /\ UNCHANGED <<activeView, localWriters>>

FallbackLocalToSRPC ==
  /\ conn["local"] = "attached"
  /\ readPlane["local"] = "s4db_ro"
  /\ readPlane' = [readPlane EXCEPT !["local"] = "srpc"]
  /\ UNCHANGED <<conn, activeView, localWriters>>

UnmountTarget(t) ==
  /\ t \in Targets
  /\ conn[t] \in {"connecting", "attached", "reconnecting"}
  /\ conn' = [conn EXCEPT ![t] = "detached"]
  /\ readPlane' = [readPlane EXCEPT ![t] = "none"]
  /\ activeView' =
      IF activeView # t THEN activeView
      ELSE IF \E o \in Targets : o # t /\ conn[o] \in {"attached", "reconnecting"}
           THEN CHOOSE o \in Targets : o # t /\ conn[o] \in {"attached", "reconnecting"}
           ELSE "none"
  /\ UNCHANGED localWriters

Next ==
  \/ \E t \in Targets :
       MountTarget(t) \/ ConnectSucceed(t) \/ FocusTarget(t) \/
       TargetConnectionLost(t) \/ TargetReconnectSucceed(t) \/ UnmountTarget(t)
  \/ FallbackLocalToSRPC

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ conn \in [Targets -> ConnPhases]
  /\ readPlane \in [Targets -> ReadPlanes]
  /\ activeView \in Targets \cup {"none"}
  /\ localWriters \in 0..2

NoRemoteDirectDisk == readPlane["remote"] # "s4db_ro"
ReadPlaneRequiresAttached == \A t \in Targets : readPlane[t] # "none" => conn[t] = "attached"
ActiveViewIsMounted == activeView # "none" => conn[activeView] \in {"attached", "reconnecting"}
SingleLocalWriter == localWriters <= 1
====

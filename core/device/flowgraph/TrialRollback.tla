---- MODULE TrialRollback ----
\* Models device-local trial revision rollback for a Flowgraph Reconciler.
\* A Device applies a trial revision with a local deadline. If the Space
\* confirms the trial before the deadline, the trial becomes the new accepted
\* base. If the deadline passes without confirmation (including when the Device
\* is partitioned from the Space), the Device restores its accepted base
\* locally and reports the rollback once reconnected.

EXTENDS Naturals

VARIABLES
  spaceRev,        \* 1 = initial accepted, 2 = trial revision
  spaceConfirmed,  \* TRUE once the Space marks rev 2 confirmed
  connected,       \* TRUE when Device can observe Space state
  deviceState,     \* "accepted" | "trial" | "rolled_back"
  activeRev,       \* 1 or 2: revision currently applied on Device
  acceptedRev,     \* 1 or 2: last confirmed base revision held on Device
  deadlinePassed,  \* TRUE once local monotonic deadline has expired
  rollbackReported \* TRUE once Device reported a rollback after reconnecting

vars == <<spaceRev, spaceConfirmed, connected, deviceState, activeRev, acceptedRev, deadlinePassed, rollbackReported>>

Init ==
  /\ spaceRev = 1
  /\ spaceConfirmed = FALSE
  /\ connected = TRUE
  /\ deviceState = "accepted"
  /\ activeRev = 1
  /\ acceptedRev = 1
  /\ deadlinePassed = FALSE
  /\ rollbackReported = FALSE

\* Space publishes trial revision 2.
PublishTrial ==
  /\ spaceRev = 1
  /\ spaceRev' = 2
  /\ UNCHANGED <<spaceConfirmed, connected, deviceState, activeRev, acceptedRev, deadlinePassed, rollbackReported>>

\* Device observes an unconfirmed trial revision 2 while connected and applies it locally.
ApplyTrial ==
  /\ connected
  /\ spaceRev = 2
  /\ ~spaceConfirmed
  /\ acceptedRev < spaceRev
  /\ deviceState = "accepted"
  /\ ~deadlinePassed
  /\ deviceState' = "trial"
  /\ activeRev' = 2
  /\ UNCHANGED <<spaceRev, spaceConfirmed, connected, acceptedRev, deadlinePassed, rollbackReported>>

\* Network partition cuts Device off from Space (e.g. broken trial config).
Partition ==
  /\ connected
  /\ connected' = FALSE
  /\ UNCHANGED <<spaceRev, spaceConfirmed, deviceState, activeRev, acceptedRev, deadlinePassed, rollbackReported>>

\* Network reconnects after partition or rollback.
Reconnect ==
  /\ ~connected
  /\ connected' = TRUE
  /\ UNCHANGED <<spaceRev, spaceConfirmed, deviceState, activeRev, acceptedRev, deadlinePassed, rollbackReported>>

\* Space confirms trial revision 2 (only while Device is connected and running trial).
ConfirmTrial ==
  /\ connected
  /\ spaceRev = 2
  /\ deviceState = "trial"
  /\ ~deadlinePassed
  /\ ~spaceConfirmed
  /\ spaceConfirmed' = TRUE
  /\ UNCHANGED <<spaceRev, connected, deviceState, activeRev, acceptedRev, deadlinePassed, rollbackReported>>

\* Device observes confirmation before deadline and promotes trial to accepted.
AcceptTrial ==
  /\ connected
  /\ spaceConfirmed
  /\ deviceState = "trial"
  /\ ~deadlinePassed
  /\ deviceState' = "accepted"
  /\ acceptedRev' = 2
  /\ activeRev' = 2
  /\ UNCHANGED <<spaceRev, spaceConfirmed, connected, deadlinePassed, rollbackReported>>

\* Local deadline expires (works even while partitioned from Space).
ExpireDeadline ==
  /\ deviceState = "trial"
  /\ ~deadlinePassed
  /\ deadlinePassed' = TRUE
  /\ UNCHANGED <<spaceRev, spaceConfirmed, connected, deviceState, activeRev, acceptedRev, rollbackReported>>

\* Device rolls back locally to acceptedRev once deadline passes without acceptance.
LocalRollback ==
  /\ deviceState = "trial"
  /\ deadlinePassed
  /\ deviceState' = "rolled_back"
  /\ activeRev' = acceptedRev
  /\ UNCHANGED <<spaceRev, spaceConfirmed, connected, acceptedRev, deadlinePassed, rollbackReported>>

\* Device reports the rollback to the Space once reconnected.
ReportRollback ==
  /\ connected
  /\ deviceState = "rolled_back"
  /\ ~rollbackReported
  /\ rollbackReported' = TRUE
  /\ UNCHANGED <<spaceRev, spaceConfirmed, connected, deviceState, activeRev, acceptedRev, deadlinePassed>>

Next ==
  \/ PublishTrial
  \/ ApplyTrial
  \/ Partition
  \/ Reconnect
  \/ ConfirmTrial
  \/ AcceptTrial
  \/ ExpireDeadline
  \/ LocalRollback
  \/ ReportRollback

Spec == Init /\ [][Next]_vars

\* Safety invariants:
\* 1. An accepted Device always runs its acceptedRev.
AcceptedMatchesActive ==
  (deviceState = "accepted") => (activeRev = acceptedRev)

\* 2. A rolled-back Device always restored its acceptedRev (never left on trial 2).
RolledBackRestoredAccepted ==
  (deviceState = "rolled_back") => (activeRev = acceptedRev /\ acceptedRev = 1)

\* 3. Once accepted at rev 2, the Device never rolls back.
ConfirmedNeverRollsBack ==
  (acceptedRev = 2) => (deviceState = "accepted" /\ ~rollbackReported)

\* 4. Rollback is only reported after a rollback actually happened.
ReportOnlyAfterRollback ==
  rollbackReported => (deviceState = "rolled_back")

====

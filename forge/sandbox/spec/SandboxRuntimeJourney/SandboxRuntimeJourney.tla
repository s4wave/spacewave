---- MODULE SandboxRuntimeJourney ----
\* Models a reader's journey running a workload in Spacewave's unified
\* SandboxRuntime across Forge, Spacewave, and GLaDOS: requesting an isolation
\* floor and capabilities, waiting if no capable Device is free, reserving
\* WorkerCapacity under DevicePolicy consent, booting or restoring a
\* SandboxCheckpoint (failing closed on ABI mismatch), capturing checkpoints,
\* handling guest crashes with retained logs/last frame, and confirming
\* CleanupReceipt before crediting capacity back.
\*
\* Leaves out multi-sandbox scheduling contention across multiple Workers and
\* intra-kernel s4fs ring buffer details (covered by S4FSProtocol.tla).
EXTENDS Naturals

VARIABLES
  phase,
  policyAllowed,
  isolationMet,
  capacityReserved,
  runtimeActive,
  checkpointSaved,
  checkpointAbiMatch,
  cleanupConfirmed

vars == <<
  phase,
  policyAllowed,
  isolationMet,
  capacityReserved,
  runtimeActive,
  checkpointSaved,
  checkpointAbiMatch,
  cleanupConfirmed
>>

Phases == {
  "submitted",
  "waiting_capacity",
  "booting",
  "running",
  "snapshotting",
  "stopping",
  "failed",
  "stopped",
  "abi_mismatch"
}

Init ==
  /\ phase = "submitted"
  /\ policyAllowed = FALSE
  /\ isolationMet = FALSE
  /\ capacityReserved = FALSE
  /\ runtimeActive = FALSE
  /\ checkpointSaved = FALSE
  /\ checkpointAbiMatch = TRUE
  /\ cleanupConfirmed = FALSE

WaitForCapacity ==
  /\ phase = "submitted"
  /\ phase' = "waiting_capacity"
  /\ UNCHANGED <<policyAllowed, isolationMet, capacityReserved, runtimeActive, checkpointSaved, checkpointAbiMatch, cleanupConfirmed>>

CancelWhileWaiting ==
  /\ phase = "waiting_capacity"
  /\ phase' = "stopped"
  /\ UNCHANGED <<policyAllowed, isolationMet, capacityReserved, runtimeActive, checkpointSaved, checkpointAbiMatch, cleanupConfirmed>>

ReserveAndColdBoot ==
  /\ phase \in {"submitted", "waiting_capacity"}
  /\ phase' = "booting"
  /\ policyAllowed' = TRUE
  /\ isolationMet' = TRUE
  /\ capacityReserved' = TRUE
  /\ runtimeActive' = TRUE
  /\ checkpointAbiMatch' = TRUE
  /\ cleanupConfirmed' = FALSE
  /\ UNCHANGED <<checkpointSaved>>

BootReady ==
  /\ phase = "booting"
  /\ policyAllowed
  /\ isolationMet
  /\ capacityReserved
  /\ checkpointAbiMatch
  /\ phase' = "running"
  /\ UNCHANGED <<policyAllowed, isolationMet, capacityReserved, runtimeActive, checkpointSaved, checkpointAbiMatch, cleanupConfirmed>>

BootOrGuestCrash ==
  /\ phase \in {"booting", "running"}
  /\ phase' = "failed"
  /\ runtimeActive' = FALSE
  /\ cleanupConfirmed' = TRUE
  /\ capacityReserved' = FALSE
  /\ UNCHANGED <<policyAllowed, isolationMet, checkpointSaved, checkpointAbiMatch>>

StartSnapshot ==
  /\ phase = "running"
  /\ ~checkpointSaved
  /\ phase' = "snapshotting"
  /\ UNCHANGED <<policyAllowed, isolationMet, capacityReserved, runtimeActive, checkpointSaved, checkpointAbiMatch, cleanupConfirmed>>

FinishSnapshot ==
  /\ phase = "snapshotting"
  /\ phase' = "running"
  /\ checkpointSaved' = TRUE
  /\ UNCHANGED <<policyAllowed, isolationMet, capacityReserved, runtimeActive, checkpointAbiMatch, cleanupConfirmed>>

RequestStop ==
  /\ phase = "running"
  /\ phase' = "stopping"
  /\ UNCHANGED <<policyAllowed, isolationMet, capacityReserved, runtimeActive, checkpointSaved, checkpointAbiMatch, cleanupConfirmed>>

ConfirmCleanup ==
  /\ phase = "stopping"
  /\ phase' = "stopped"
  /\ runtimeActive' = FALSE
  /\ cleanupConfirmed' = TRUE
  /\ capacityReserved' = FALSE
  /\ UNCHANGED <<policyAllowed, isolationMet, checkpointSaved, checkpointAbiMatch>>

RestoreMatchingCheckpoint ==
  /\ phase = "stopped"
  /\ checkpointSaved
  /\ phase' = "booting"
  /\ policyAllowed' = TRUE
  /\ isolationMet' = TRUE
  /\ capacityReserved' = TRUE
  /\ runtimeActive' = TRUE
  /\ checkpointAbiMatch' = TRUE
  /\ cleanupConfirmed' = FALSE
  /\ UNCHANGED <<checkpointSaved>>

RestoreAbiMismatch ==
  /\ phase = "stopped"
  /\ checkpointSaved
  /\ phase' = "abi_mismatch"
  /\ checkpointAbiMatch' = FALSE
  /\ UNCHANGED <<policyAllowed, isolationMet, capacityReserved, runtimeActive, checkpointSaved, cleanupConfirmed>>

ColdBootDiskOnly ==
  /\ phase = "abi_mismatch"
  /\ checkpointSaved
  /\ phase' = "booting"
  /\ policyAllowed' = TRUE
  /\ isolationMet' = TRUE
  /\ capacityReserved' = TRUE
  /\ runtimeActive' = TRUE
  /\ checkpointAbiMatch' = TRUE
  /\ cleanupConfirmed' = FALSE
  /\ UNCHANGED <<checkpointSaved>>

AbortMismatchRestore ==
  /\ phase = "abi_mismatch"
  /\ phase' = "stopped"
  /\ checkpointAbiMatch' = TRUE
  /\ UNCHANGED <<policyAllowed, isolationMet, capacityReserved, runtimeActive, checkpointSaved, cleanupConfirmed>>

Done ==
  /\ phase \in {"stopped", "failed"}
  /\ ~runtimeActive
  /\ ~capacityReserved
  /\ UNCHANGED vars

Next ==
  \/ WaitForCapacity
  \/ CancelWhileWaiting
  \/ ReserveAndColdBoot
  \/ BootReady
  \/ BootOrGuestCrash
  \/ StartSnapshot
  \/ FinishSnapshot
  \/ RequestStop
  \/ ConfirmCleanup
  \/ RestoreMatchingCheckpoint
  \/ RestoreAbiMismatch
  \/ ColdBootDiskOnly
  \/ AbortMismatchRestore
  \/ Done

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ phase \in Phases
  /\ policyAllowed \in BOOLEAN
  /\ isolationMet \in BOOLEAN
  /\ capacityReserved \in BOOLEAN
  /\ runtimeActive \in BOOLEAN
  /\ checkpointSaved \in BOOLEAN
  /\ checkpointAbiMatch \in BOOLEAN
  /\ cleanupConfirmed \in BOOLEAN

\* Reader rules checked on every reachable state:
NoSilentIsolationDowngrade ==
  (phase \in {"booting", "running", "snapshotting"}) => isolationMet

PolicyAllowsBackend ==
  (phase \in {"booting", "running", "snapshotting"}) => policyAllowed

CapacityFencedUntilStopped ==
  runtimeActive => capacityReserved

StoppedMeansCleanedUp ==
  (phase \in {"stopped", "failed"}) => (~runtimeActive /\ ~capacityReserved)

CheckpointMatchesAbi ==
  (phase = "running") => checkpointAbiMatch
====

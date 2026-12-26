---------------------------- MODULE EvictRefused ----------------------------
\* Evict advances the durable epoch, checks one bounded batch, drops values,
\* then atomically deletes/moves queue entries. One entry models a metadata
\* slice: Go scans/probes 1,024 entries and commits at most 64 with retry on.
\* Store.writeFills reserves queue coverage before writing values while holding
\* fillMtx. Its queue commit may fail, its value write may fail, and a crash
\* may abandon the fill between either step. Evict takes fillMtx only around
\* its epoch advance: Start waits for an unfinished fill, and a fill may start
\* at any later point of the pass, reserving under the pass epoch, which the
\* pass neither visits nor deletes. A pass deletes only the older entry it
\* scanned. A fill with retry off keeps the former value-before-queue order
\* and takes no fillMtx; every pass takes it. The ordering assumes committed
\* metadata and values share their Volume's ordered commit/recovery contract, not
\* atomicity across the two transactions or durability of an ordered commit by
\* itself.
\* Block 3 starts absent with an upload that already observed it absent. A
\* cache fill restores it. With retry on, dropped clear queues the block in the
\* transaction that removes its marker, even if the fill restored the value
\* meanwhile; with retry off it does so only if the block is reserved. With
\* retry on no transaction queues a block whose marker stands. A marked fill, and
\* under either policy a refusal of a marked block, leaves a reservation
\* instead, and the marker's clear is the way back.
\* The policy changes at runtime: Toggle flips it up to MaxToggles times from
\* any StartRetry. A fill and a pass each keep the policy they sampled, while
\* the clear and the queueing of a fill also read the live one. reserved is the
\* pointer the store keeps for block 3, the only block marked after Init. It
\* names an old entry's key, so deleting that entry spares it while the marker
\* stands. RestoredCovered holds under every policy and every change of it.
\* It leaves out a retry-off fill between its value and its entry, and one that
\* failed there: that window is the former order's, marker or not.
\* Block 3's preexisting entry may be absent or at epoch zero. ClearDropped can interleave with the fill and pass. Normal
\* upload clear queues at the current epoch. Block 1 models a peer fill whose
\* placement lacks the remote copy. The caller always keeps block 4.
\* The Volume may drop the fill instead of storing it, as it drops a fill
\* whose refs it does not trust, leaving block 3 absent. With retry on, the
\* fill step then removes the entry it reserved, still under fillMtx, so the
\* epoch it reserved under is current; the removal may fail, leaving a surplus
\* entry for an absent value, which a later pass deletes. Retry off queues
\* only the stored fills. Outside the model: an ordinary put of block 3 that
\* lands after the drop, whose upload clear commits before the removal. The
\* removal then deletes the clear's entry and the resident block is never
\* evicted, a one-block cache leak that loses no data.
\* Producers: normal/ClearLocated upload clear and one cache/value-only fill
\* are modeled; ordinary puts, backfill, SetEnabled(false), epoch overflow,
\* upload I/O and provider scheduling are outside this bounded model. Current
\* marker/remote decisions stand for the existing probe semantics. Foreground
\* writes never take fillMtx; KV writer admission is not modeled. The pass
\* takes fillMtx before evictMtx and releases it after the epoch advance;
\* disable still takes only the latter. A map with
\* one entry per hash abstracts coverage, not cross-epoch multiplicity or byte
\* accounting. Marking a block that has an entry leaves the entry until a pass
\* visits it; only the index removes it at once.
EXTENDS Integers, FiniteSets
CONSTANTS StartRetry, MaxToggles
Blocks == {1, 2, 3, 4}
VARIABLES queue, local, remote, marked, epoch, phase, current, seen, refused,
          restarted, fillPhase, fillOutcome, retry, toggles, passRetry, sawMark,
          fillRetry, reserved
policy == <<retry, toggles>>
pass == <<epoch, phase, current, seen, refused, restarted, passRetry, sawMark>>
fill == <<fillPhase, fillOutcome, fillRetry>>
vars == <<queue, local, remote, marked, reserved, policy, pass, fill>>

Init == /\ \E old \in {-1, 0} : queue = [b \in Blocks |-> IF b = 3 THEN old ELSE 0]
        /\ local = Blocks \ {3} /\ remote = {2, 3, 4} /\ marked = {3}
        /\ epoch = 0 /\ phase = "idle" /\ current = 0
        /\ seen = {} /\ refused = {} /\ restarted = FALSE /\ fillPhase = "waiting"
        /\ fillOutcome = "none" /\ retry \in StartRetry /\ toggles = 0
        /\ passRetry = FALSE /\ sawMark = FALSE /\ fillRetry = FALSE
        /\ reserved = FALSE

Toggle == /\ toggles < MaxToggles /\ toggles' = toggles + 1 /\ retry' = ~retry
          /\ UNCHANGED <<queue, local, remote, marked, reserved, pass, fill>>

FillActive == fillPhase \in {"reserve", "write", "queue", "unqueue"}
FillStart == /\ fillPhase = "waiting" /\ fillRetry' = retry
             /\ fillPhase' = IF retry THEN "reserve" ELSE "write"
             /\ UNCHANGED <<queue, local, remote, marked, reserved, policy, pass,
                            fillOutcome>>
\* QueueFill queues block 3 at the epoch, or reserves it under its marker.
QueueFill(reserve) ==
  IF reserve /\ 3 \in marked
  THEN reserved' = TRUE /\ UNCHANGED queue
  ELSE /\ queue' = [queue EXCEPT ![3] = epoch]
       /\ reserved' = (reserved /\ 3 \in marked)
FillReserve == /\ fillPhase = "reserve" /\ QueueFill(TRUE) /\ fillPhase' = "write"
               /\ UNCHANGED <<local, remote, marked, policy, pass, fillOutcome,
                              fillRetry>>
\* The Volume stores the fill, or drops it and stores nothing.
FillWrite == /\ fillPhase = "write"
             /\ \/ /\ local' = local \cup {3} /\ fillOutcome' = "stored"
                   /\ fillPhase' = IF fillRetry THEN "done" ELSE "queue"
                \/ /\ 3 \notin local /\ fillOutcome' = "dropped"
                   /\ fillPhase' = IF fillRetry THEN "unqueue" ELSE "done"
                   /\ UNCHANGED local
             /\ UNCHANGED <<queue, remote, marked, reserved, policy, pass, fillRetry>>
\* The step removes a dropped fill's entry at the epoch it reserved under.
FillUnqueue == /\ fillPhase = "unqueue"
               /\ queue' = [queue EXCEPT ![3] = IF @ = epoch THEN -1 ELSE @]
               /\ fillPhase' = "done" /\ fillOutcome' = "unqueued"
               /\ UNCHANGED <<local, remote, marked, reserved, policy, pass,
                              fillRetry>>
FillQueue == /\ fillPhase = "queue" /\ QueueFill(retry) /\ fillPhase' = "done"
             /\ UNCHANGED <<local, remote, marked, policy, pass, fillOutcome,
                            fillRetry>>
\* Failed queue/value writes and crash discard only the unfinished step.
FillFail == /\ FillActive /\ fillPhase' = "done"
            /\ fillOutcome' = IF fillPhase = "queue" THEN "uncovered" ELSE fillOutcome
            /\ UNCHANGED <<queue, local, remote, marked, reserved, policy, pass,
                           fillRetry>>

\* The pass waits for a fill that holds fillMtx, whatever the policy is now.
Start == /\ phase = "idle" /\ epoch < 2 /\ ~(FillActive /\ fillRetry)
         /\ epoch' = epoch + 1 /\ phase' = "scan" /\ seen' = {} /\ restarted' = FALSE
         /\ passRetry' = retry
         /\ UNCHANGED <<queue, local, remote, marked, reserved, policy, current,
                        refused, sawMark, fill>>
Eligible == {b \in Blocks : queue[b] >= 0 /\ queue[b] < epoch}
Select == /\ phase = "scan" /\ Eligible # {}
          /\ \E b \in Eligible :
               /\ \A c \in Eligible : b <= c
               /\ current' = b /\ phase' = "check"
          /\ UNCHANGED <<queue, local, remote, marked, reserved, policy, epoch,
                         seen, refused, restarted, passRetry, sawMark, fill>>
Check == /\ phase = "check" /\ current \notin seen
         /\ seen' = seen \cup {current} /\ sawMark' = (current \in marked)
         /\ phase' = IF current \notin local THEN "cleanup"
                     ELSE IF current \in marked \/ current \notin remote
                          THEN "refuse"
                          ELSE IF current = 4 THEN "keep" ELSE "drop"
         /\ UNCHANGED <<queue, local, remote, marked, reserved, policy, epoch,
                        current, refused, restarted, passRetry, fill>>
\* DeleteEntry spares the reservation of a block whose marker stands.
DeleteEntry == reserved' = IF current = 3 /\ 3 \notin marked THEN FALSE ELSE reserved
Refuse == /\ phase = "refuse"
          /\ LET relies == passRetry \/ sawMark IN
             IF queue[current] >= epoch THEN UNCHANGED <<queue, reserved>>
             ELSE IF relies /\ current \in marked
                  THEN queue' = [queue EXCEPT ![current] = -1] /\ reserved' = TRUE
                  ELSE /\ queue' = [queue EXCEPT ![current] =
                                      IF relies THEN epoch ELSE -1]
                       /\ DeleteEntry
          /\ refused' = refused \cup {current} /\ phase' = "scan"
          /\ UNCHANGED <<local, remote, marked, policy, epoch, current, seen,
                         restarted, passRetry, sawMark, fill>>
Keep == /\ phase = "keep"
        /\ queue' = [queue EXCEPT ![current] = epoch] /\ phase' = "scan"
        /\ UNCHANGED <<local, remote, marked, reserved, policy, epoch, current,
                       seen, refused, restarted, passRetry, sawMark, fill>>
Drop == /\ phase = "drop" /\ current \in remote /\ current \notin marked
        /\ local' = local \ {current} /\ phase' = "cleanup"
        /\ UNCHANGED <<queue, remote, marked, reserved, policy, epoch, current,
                       seen, refused, restarted, passRetry, sawMark, fill>>
Cleanup == /\ phase = "cleanup"
           /\ queue' = [queue EXCEPT ![current] = IF @ >= epoch THEN @ ELSE -1]
           /\ DeleteEntry /\ phase' = "scan"
           /\ UNCHANGED <<local, remote, marked, policy, epoch, current, seen,
                          refused, restarted, passRetry, sawMark, fill>>
Finish == /\ phase = "scan" /\ Eligible = {} /\ phase' = "idle"
          /\ UNCHANGED <<queue, local, remote, marked, reserved, policy, epoch,
                         current, seen, refused, restarted, passRetry, sawMark,
                         fill>>
Restart == /\ phase \in {"check", "refuse", "keep", "drop", "cleanup"}
           /\ ~restarted /\ phase' = "scan" /\ seen' = {} /\ restarted' = TRUE
           /\ UNCHANGED <<queue, local, remote, marked, reserved, policy, epoch,
                          current, refused, passRetry, sawMark, fill>>

\* Normal upload clear records queue coverage in its marker-removal transaction.
ClearCause == /\ phase = "idle" /\ epoch = 1 /\ (remote # Blocks \/ marked # {})
              /\ remote' = Blocks /\ marked' = {} /\ reserved' = FALSE
              /\ queue' = [b \in Blocks |-> IF b \in marked THEN epoch ELSE queue[b]]
              /\ UNCHANGED <<local, policy, pass, fill>>
\* This clear used an absent read captured before the fill, not current local.
ClearDropped == /\ 3 \in marked /\ marked' = marked \ {3} /\ reserved' = FALSE
                /\ LET queues == retry \/ reserved IN
                   /\ queue' = [queue EXCEPT ![3] = IF queues THEN epoch ELSE @]
                   /\ fillOutcome' = IF queues /\ fillOutcome = "unqueued"
                                     THEN "requeued" ELSE fillOutcome
                /\ UNCHANGED <<local, remote, policy, pass, fillPhase, fillRetry>>
Done == /\ phase = "idle" /\ epoch = 2 /\ fillPhase = "done" /\ UNCHANGED vars
Next == Start \/ Select \/ Check \/ Refuse \/ Keep \/ Drop \/ Cleanup \/ Finish
        \/ Restart \/ ClearCause \/ ClearDropped \/ FillStart \/ FillReserve
        \/ FillWrite \/ FillUnqueue \/ FillQueue \/ FillFail \/ Toggle \/ Done
Spec == Init /\ [][Next]_vars
        /\ WF_vars(Select) /\ WF_vars(Check) /\ WF_vars(Refuse)
        /\ WF_vars(Keep) /\ WF_vars(Drop) /\ WF_vars(Cleanup) /\ WF_vars(Finish)
        /\ WF_vars(FillStart) /\ WF_vars(FillReserve) /\ WF_vars(FillWrite)
        /\ WF_vars(FillQueue) /\ WF_vars(FillUnqueue)
NoMissingCopyDropped == Blocks \ remote \subseteq local
CallerKept == 4 \in local /\ queue[4] >= 0
RefusedRetained == \A b \in (refused \cap local) \ marked : queue[b] >= 0
NoStrandedValue == \A b \in local \ marked : queue[b] >= 0
\* Once its marker clears, a restored block has an entry, even if the policy
\* changed at any point before.
RestoredCovered ==
  (3 \in local \ marked /\ fillPhase # "queue" /\ fillOutcome # "uncovered")
    => queue[3] >= 0
\* Once the passes end, a dropped fill whose removal ran leaves no entry: a
\* reservation the last pass could not see is gone, and an older one that
\* pass deleted. A clear after the removal queues a surplus entry for the
\* absent value, which a later pass deletes.
DropUnqueued ==
  (phase = "idle" /\ epoch = 2 /\ fillPhase = "done" /\ fillOutcome = "unqueued")
    => queue[3] < 0
PassCompletes == (phase # "idle") ~> (phase = "idle")
=============================================================================

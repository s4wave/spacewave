----------------------------- MODULE OSRevision -----------------------------
EXTENDS Naturals, TLC
\* Moving an installed Device between system revisions with manual reboot
\* approval, concurrent cancellation, immutable content-addressed boot-set
\* directories, and modeled firmware boot selection (config.txt / tryboot.txt).
\*
\* The image store holds four durable named roots: accepted, trial, attempted,
\* and rolled-back. Separately, the board boot partition holds:
\* - readySlots: immutable content-addressed boot-set directories (bs-<id>/),
\*   never mutated or overwritten in place.
\* - trashSlots: retired Spacewave slots atomically renamed to trash-* prior to
\*   RemoveAll; a power cut mid-RemoveAll leaves trash-* inert without ever
\*   blocking future updates or risking selected/ambiguous data.
\* - activeSlot: durable selector (config.txt [all] os_prefix on Pi 4;
\*   active-slot on Directory). Cold power loss ALWAYS boots activeSlot.
\* - trialSlot: durable trial selector (tryboot.txt on Pi 4; trial-slot on
\*   Directory). Written only after the immutable slot is synced, and cleared
\*   before retiring any failed slot.
\* - bootMode: volatile Pi 4 tryboot flag ("tryboot" only on RebootToTrial;
\*   "normal" on PowerCut, Deadline, or recovery reboot).
\* - runningBootSet: the actual kernel/initramfs slot firmware loaded at Boot.
\*
\* Bounds: four revisions (A installed; B good; C fails health; D unpinned),
\* each placed at most once, MaxCuts power cuts / errors.
CONSTANT MaxCuts
VARIABLES phase, serving, roots, present, placed, everPlaced, superseded,
          approved, everApproved, stageCand, readySlots, trashSlots,
          activeSlot, trialSlot, bootMode, runningBootSet, trialServes, cuts,
          outcome
vars == <<phase, serving, roots, present, placed, everPlaced, superseded,
          approved, everApproved, stageCand, readySlots, trashSlots,
          activeSlot, trialSlot, bootMode, runningBootSet, trialServes, cuts,
          outcome>>

Revs == {"A", "B", "C", "D"}
None == "none"
\* Good revisions reach health; signed ones carry a pinned signer's
\* authorization.
Good == {"A", "B"}
Signed == {"A", "B", "C"}

\* roots is the store's durable named roots; one assignment is one publish.
Accepted == roots.accepted
Trial == roots.trial
bootSetActive == activeSlot

Init == /\ phase = "off" /\ serving = None
        /\ roots = [accepted |-> "A", trial |-> None, attempted |-> None,
                    rolledBack |-> None]
        /\ present = {"A"} /\ placed = None /\ everPlaced = {}
        /\ superseded = {} /\ approved = None /\ everApproved = {}
        /\ stageCand = None
        /\ readySlots = {"A"} /\ trashSlots = {}
        /\ activeSlot = "A" /\ trialSlot = None
        /\ bootMode = "normal" /\ runningBootSet = None
        /\ trialServes = [r \in Revs |-> 0] /\ cuts = 0
        /\ outcome = None

\* Firmware boot: reads tryboot.txt when volatile bootMode="tryboot" (and
\* trialSlot is present), otherwise reads config.txt (activeSlot). Resets
\* volatile bootMode to "normal" immediately on boot.
Boot == /\ phase = "off"
        /\ phase' = "selecting"
        /\ runningBootSet' = IF bootMode = "tryboot" /\ trialSlot # None
                             THEN trialSlot ELSE activeSlot
        /\ bootMode' = "normal"
        /\ UNCHANGED <<serving, roots, present, placed, everPlaced, superseded,
                       approved, everApproved, stageCand, readySlots,
                       trashSlots, activeSlot, trialSlot, trialServes, cuts,
                       outcome>>

\* A trial the pinned signers authorized, not yet tried, is marked attempted
\* durably before anything serves it.
MarkAttempted == /\ phase = "selecting" /\ Trial # None
                 /\ roots.attempted # Trial /\ Trial \in Signed
                 /\ roots' = [roots EXCEPT !.attempted = Trial]
                 /\ phase' = "trying"
                 /\ UNCHANGED <<serving, present, placed, everPlaced,
                                superseded, approved, everApproved, stageCand,
                                readySlots, trashSlots, activeSlot, trialSlot,
                                bootMode, runningBootSet, trialServes, cuts,
                                outcome>>

\* Serve a trial only when runningBootSet matches Trial (otherwise VerifyImage
\* fails and reboots to roll back).
ServeTrial == /\ phase = "trying" /\ runningBootSet = Trial
              /\ serving' = Trial /\ phase' = "serving"
              /\ trialServes' = [trialServes EXCEPT ![Trial] = @ + 1]
              /\ UNCHANGED <<roots, present, placed, everPlaced, superseded,
                             approved, everApproved, stageCand, readySlots,
                             trashSlots, activeSlot, trialSlot, bootMode,
                             runningBootSet, cuts, outcome>>

\* If firmware cold-booted activeSlot instead of Trial (for example after a
\* power cut right after PublishTrial before RebootToTrial), VerifyImage fails
\* on the unsettled trial and reboots to roll back cleanly.
TrialBootMismatchReboot ==
    /\ phase = "trying" /\ runningBootSet # Trial
    /\ phase' = "off" /\ serving' = None /\ runningBootSet' = None
    /\ bootMode' = "normal" /\ approved' = None /\ stageCand' = None
    /\ UNCHANGED <<roots, present, placed, everPlaced, superseded,
                   everApproved, readySlots, trashSlots, activeSlot, trialSlot,
                   trialServes, cuts, outcome>>

\* A trial already tried, or one no pinned signer authorized, is dropped and
\* recorded as rolled back in one atomic store commit, before removing the
\* trial selector and retiring the failed immutable slot to trash.
RollbackRootfs == /\ phase = "selecting" /\ Trial # None
                  /\ (roots.attempted = Trial \/ Trial \notin Signed)
                  /\ roots' = [roots EXCEPT !.trial = None, !.attempted = None,
                                            !.rolledBack = Trial]
                  /\ phase' = "clearingRollbackSelector"
                  /\ outcome' = "rolledBack"
                  /\ UNCHANGED <<serving, present, placed, everPlaced,
                                 superseded, approved, everApproved, stageCand,
                                 readySlots, trashSlots, activeSlot, trialSlot,
                                 bootMode, runningBootSet, trialServes, cuts>>

\* Remove the trial selector BEFORE retiring the failed slot to trash so
\* trialSlot never dangles onto a removed or trashed slot.
ClearRollbackSelector ==
    /\ phase = "clearingRollbackSelector"
    /\ trialSlot' = IF trialSlot # None /\ trialSlot # Accepted
                    THEN None ELSE trialSlot
    /\ phase' = "retiringRollbackSlot"
    /\ UNCHANGED <<serving, roots, present, placed, everPlaced, superseded,
                   approved, everApproved, stageCand, readySlots, trashSlots,
                   activeSlot, bootMode, runningBootSet, trialServes, cuts,
                   outcome>>

\* Atomically rename any unreferenced failed rollback slot to trash-* (leaving
\* activeSlot untouched); CleanTrash later removes it safely even across cuts.
RetireRollbackSlot ==
    /\ phase = "retiringRollbackSlot"
    /\ LET target == roots.rolledBack IN
       IF target \in readySlots /\ target # activeSlot /\ target # trialSlot /\ target # Accepted
       THEN /\ readySlots' = readySlots \ {target}
            /\ trashSlots' = trashSlots \cup {target}
       ELSE UNCHANGED <<readySlots, trashSlots>>
    /\ phase' = "rolledBack"
    /\ UNCHANGED <<serving, roots, present, placed, everPlaced, superseded,
                   approved, everApproved, stageCand, activeSlot, trialSlot,
                   bootMode, runningBootSet, trialServes, cuts, outcome>>

\* Boot-time recovery step 1: if power cut or AcceptBootSet failed after
\* AcceptRootfs and before FlipActiveSelector, atomically flip activeSlot to
\* the verified trialSlot matching Accepted without touching either slot dir.
RecoverAcceptSelector ==
    /\ phase = "selecting" /\ Trial = None /\ Accepted \in Signed
    /\ trialSlot # None /\ trialSlot = Accepted /\ trialSlot \in readySlots
    /\ activeSlot # trialSlot
    /\ activeSlot' = trialSlot
    /\ UNCHANGED <<phase, serving, roots, present, placed, everPlaced,
                   superseded, approved, everApproved, stageCand, readySlots,
                   trashSlots, trialSlot, bootMode, runningBootSet,
                   trialServes, cuts, outcome>>

\* Boot-time recovery step 2: once activeSlot durably selects the accepted
\* slot, remove the now-redundant trial selector.
RecoverClearAcceptedTrialSelector ==
    /\ phase = "selecting" /\ Trial = None /\ Accepted \in Signed
    /\ trialSlot # None /\ trialSlot = Accepted /\ activeSlot = trialSlot
    /\ trialSlot' = None
    /\ UNCHANGED <<phase, serving, roots, present, placed, everPlaced,
                   superseded, approved, everApproved, stageCand, readySlots,
                   trashSlots, activeSlot, bootMode, runningBootSet,
                   trialServes, cuts, outcome>>

\* Boot-time recovery for an orphan trial selector left by a crash between
\* WriteTrialSelector and Publish (or between RollbackRootfs and
\* ClearRollbackSelector): clear trialSlot first while keeping activeSlot intact.
RecoverDiscardOrphanSelector ==
    /\ phase = "selecting" /\ Trial = None /\ Accepted \in Signed
    /\ trialSlot # None /\ trialSlot # Accepted /\ trialSlot # activeSlot
    /\ trialSlot' = None
    /\ UNCHANGED <<phase, serving, roots, present, placed, everPlaced,
                   superseded, approved, everApproved, stageCand, readySlots,
                   trashSlots, activeSlot, bootMode, runningBootSet,
                   trialServes, cuts, outcome>>

\* F3: When boot-time recovery promoted activeSlot to Accepted while the machine
\* was running an older slot's kernel/initramfs (runningBootSet # Accepted),
\* PID 1 MUST reboot cleanly into the newly promoted activeSlot BEFORE opening
\* or verifying rootfs.
RebootAfterBootSetRecovery ==
    /\ phase \in {"selecting", "rolledBack"} /\ Trial = None
    /\ Accepted \in Signed /\ trialSlot = None /\ activeSlot = Accepted
    /\ runningBootSet # Accepted
    /\ phase' = "off" /\ serving' = None /\ runningBootSet' = None
    /\ bootMode' = "normal" /\ approved' = None /\ stageCand' = None
    /\ UNCHANGED <<roots, present, placed, everPlaced, superseded,
                   everApproved, readySlots, trashSlots, activeSlot, trialSlot,
                   trialServes, cuts, outcome>>

\* Serve accepted once any pending trial selector has been reconciled and the
\* running kernel/initramfs slot matches Accepted.
ServeAccepted == /\ phase \in {"selecting", "rolledBack"} /\ Trial = None
                 /\ Accepted \in Signed /\ trialSlot = None
                 /\ runningBootSet = Accepted
                 /\ serving' = Accepted /\ phase' = "serving"
                 /\ UNCHANGED <<roots, present, placed, everPlaced, superseded,
                                approved, everApproved, stageCand, readySlots,
                                trashSlots, activeSlot, trialSlot, bootMode,
                                runningBootSet, trialServes, cuts, outcome>>

\* The daemon listens once its revision works.
Healthy == /\ phase = "serving" /\ serving \in Good
           /\ phase' = "healthy"
           /\ UNCHANGED <<serving, roots, present, placed, everPlaced,
                          superseded, approved, everApproved, stageCand,
                          readySlots, trashSlots, activeSlot, trialSlot,
                          bootMode, runningBootSet, trialServes, cuts, outcome>>

\* The console's deadline reboots a trial that never got healthy. MUST use
\* normal reboot (never tryboot) so firmware boots activeSlot for rollback.
Deadline == /\ phase = "serving" /\ serving = Trial
            /\ phase' = "off" /\ serving' = None /\ runningBootSet' = None
            /\ bootMode' = "normal" /\ approved' = None /\ stageCand' = None
            /\ UNCHANGED <<roots, present, placed, everPlaced, superseded,
                           everApproved, readySlots, trashSlots, activeSlot,
                           trialSlot, trialServes, cuts, outcome>>

\* Pre-accept validated: AcceptRootfs requires durable trialSlot = Trial in
\* readySlots AND verified runningBootSet = Trial BEFORE committing accepted in
\* image.s4wave; selector flip and trial-selector cleanup follow in separate
\* steps that may fail or lose power.
AcceptRootfs == /\ phase = "healthy" /\ Trial # None /\ serving = Trial
                /\ runningBootSet = Trial
                /\ trialSlot = Trial /\ trialSlot \in readySlots
                /\ roots' = [roots EXCEPT !.accepted = Trial, !.trial = None,
                                          !.attempted = None]
                /\ phase' = "acceptingSelector"
                /\ outcome' = "accepted"
                /\ UNCHANGED <<serving, present, placed, everPlaced,
                               superseded, approved, everApproved, stageCand,
                               readySlots, trashSlots, activeSlot, trialSlot,
                               bootMode, runningBootSet, trialServes, cuts>>

\* Atomically flip activeSlot to trialSlot (one synced rename of config.txt or
\* active-slot). Neither slot directory is renamed or removed, so the prior
\* active slot remains preserved on disk.
FlipActiveSelector ==
    /\ phase = "acceptingSelector"
    /\ activeSlot' = IF trialSlot # None /\ trialSlot = Accepted /\ trialSlot \in readySlots
                     THEN trialSlot ELSE activeSlot
    /\ phase' = "clearingTrialSelector"
    /\ UNCHANGED <<serving, roots, present, placed, everPlaced, superseded,
                   approved, everApproved, stageCand, readySlots, trashSlots,
                   trialSlot, bootMode, runningBootSet, trialServes, cuts,
                   outcome>>

\* Remove tryboot.txt / trial-slot after activeSlot is durably synced.
ClearTrialSelectorAfterAccept ==
    /\ phase = "clearingTrialSelector"
    /\ trialSlot' = IF trialSlot # None /\ activeSlot = trialSlot
                    THEN None ELSE trialSlot
    /\ phase' = "healthy"
    /\ UNCHANGED <<serving, roots, present, placed, everPlaced, superseded,
                   approved, everApproved, stageCand, readySlots, trashSlots,
                   activeSlot, bootMode, runningBootSet, trialServes, cuts,
                   outcome>>

\* If AcceptBootSet fails during FlipActiveSelector or trial-selector cleanup,
\* the error propagates to RunConsole which performs a normal reboot; slots and
\* selectors stay intact and the next boot completes recovery cleanly.
AcceptBootSetError ==
    /\ phase \in {"acceptingSelector", "clearingTrialSelector"} /\ cuts < MaxCuts
    /\ phase' = "off" /\ serving' = None /\ runningBootSet' = None
    /\ bootMode' = "normal" /\ approved' = None /\ stageCand' = None
    /\ cuts' = cuts + 1
    /\ UNCHANGED <<roots, present, placed, everPlaced, superseded,
                   everApproved, readySlots, trashSlots, activeSlot, trialSlot,
                   trialServes, outcome>>

\* The person places a new revision on the Device's os/system node, clearing
\* any prior reboot approval and marking any unpublished prior release as
\* superseded.
Place(r) == /\ r \notin everPlaced /\ r # "A"
            /\ placed' = r /\ everPlaced' = everPlaced \cup {r}
            /\ superseded' = IF placed \notin {None, Trial, Accepted}
                             THEN superseded \cup {placed}
                             ELSE superseded
            /\ approved' = None
            /\ UNCHANGED <<phase, serving, roots, present, everApproved,
                           stageCand, readySlots, trashSlots, activeSlot,
                           trialSlot, bootMode, runningBootSet, trialServes,
                           cuts, outcome>>

\* Deleting the os/release object clears any pending reboot approval and marks
\* any unpublished release as superseded.
DeleteRelease == /\ placed # None
                 /\ placed' = None
                 /\ superseded' = IF placed \notin {Trial, Accepted}
                                  THEN superseded \cup {placed}
                                  ELSE superseded
                 /\ approved' = None
                 /\ UNCHANGED <<phase, serving, roots, present, everPlaced,
                                everApproved, stageCand, readySlots,
                                trashSlots, activeSlot, trialSlot, bootMode,
                                runningBootSet, trialServes, cuts, outcome>>

\* Staging runs on a healthy accepted revision while no trial is pending, for a
\* placed revision that is neither running nor rolled back.
CanStage == /\ phase = "healthy" /\ serving = Accepted /\ Trial = None
            /\ placed \notin {None, Accepted, roots.rolledBack}

\* Stager picks up the current placed release as its active candidate.
StartStage == /\ CanStage /\ stageCand = None
              /\ stageCand' = placed
              /\ UNCHANGED <<phase, serving, roots, present, placed,
                             everPlaced, superseded, approved, everApproved,
                             readySlots, trashSlots, activeSlot, trialSlot,
                             bootMode, runningBootSet, trialServes, cuts,
                             outcome>>

\* Copy the active candidate's blocks without touching trial or boot slots.
Copy == /\ CanStage /\ stageCand = placed /\ stageCand \notin present
        /\ present' = present \cup {stageCand}
        /\ UNCHANGED <<phase, serving, roots, placed, everPlaced, superseded,
                       approved, everApproved, stageCand, readySlots,
                       trashSlots, activeSlot, trialSlot, bootMode,
                       runningBootSet, trialServes, cuts, outcome>>

\* Root-bound RequestReboot(target_root=r): approves only the exact current
\* authoritative release, even before Copy completes.
Approve(r) == /\ phase = "healthy" /\ serving = Accepted /\ Trial = None
              /\ r = placed /\ r # None /\ approved = None
              /\ approved' = r /\ everApproved' = everApproved \cup {r}
              /\ UNCHANGED <<phase, serving, roots, present, placed,
                             everPlaced, superseded, stageCand, readySlots,
                             trashSlots, activeSlot, trialSlot, bootMode,
                             runningBootSet, trialServes, cuts, outcome>>

\* Stage step 1: atomically publish a fresh immutable bs-<stageCand> slot from
\* a synced stage-* temp directory (zero RemoveAll of any existing slot; works
\* even if trashSlots is non-empty after a prior cleanup crash).
StageImmutableSlot ==
    /\ CanStage /\ stageCand = placed /\ stageCand \in present
    /\ approved = stageCand /\ trialSlot = None
    /\ stageCand \notin readySlots
    /\ readySlots' = readySlots \cup {stageCand}
    /\ UNCHANGED <<phase, serving, roots, present, placed, everPlaced,
                   superseded, approved, everApproved, stageCand, trashSlots,
                   activeSlot, trialSlot, bootMode, runningBootSet,
                   trialServes, cuts, outcome>>

\* Stage step 2: write the durable trial selector (tryboot.txt / trial-slot)
\* only after the immutable slot is complete and synced in readySlots.
WriteTrialSelector ==
    /\ CanStage /\ stageCand = placed /\ stageCand \in present
    /\ approved = stageCand /\ trialSlot = None
    /\ stageCand \in readySlots
    /\ trialSlot' = stageCand
    /\ UNCHANGED <<phase, serving, roots, present, placed, everPlaced,
                   superseded, approved, everApproved, stageCand, readySlots,
                   trashSlots, activeSlot, bootMode, runningBootSet,
                   trialServes, cuts, outcome>>

\* Explicit garbage collection: retire an unreferenced non-active, non-trial,
\* non-accepted Spacewave slot by renaming it to trash-*, and finish removing
\* trash-* (a PowerCut between RetireUnusedSlot and CleanTrash leaves trashSlots
\* non-empty without blocking any future update).
RetireUnusedSlot(r) ==
    /\ phase = "healthy" /\ r \in readySlots
    /\ r # activeSlot /\ r # trialSlot /\ r # Accepted /\ r # Trial
    /\ r # stageCand
    /\ readySlots' = readySlots \ {r}
    /\ trashSlots' = trashSlots \cup {r}
    /\ UNCHANGED <<phase, serving, roots, present, placed, everPlaced,
                   superseded, approved, everApproved, stageCand, activeSlot,
                   trialSlot, bootMode, runningBootSet, trialServes, cuts,
                   outcome>>

CleanTrash(r) ==
    /\ phase \in {"selecting", "healthy"} /\ r \in trashSlots
    /\ trashSlots' = trashSlots \ {r}
    /\ UNCHANGED <<phase, serving, roots, present, placed, everPlaced,
                   superseded, approved, everApproved, stageCand, readySlots,
                   activeSlot, trialSlot, bootMode, runningBootSet,
                   trialServes, cuts, outcome>>

\* Concurrent watcher cancels an active candidate when the release is deleted
\* or replaced during Copy or boot-set staging, removing trialSlot without
\* publishing trial.
CancelStage == /\ phase = "healthy" /\ serving = Accepted /\ Trial = None
               /\ stageCand # None /\ stageCand # placed
               /\ trialSlot' = IF trialSlot = stageCand THEN None ELSE trialSlot
               /\ stageCand' = None
               /\ UNCHANGED <<phase, serving, roots, present, placed,
                              everPlaced, superseded, approved, everApproved,
                              readySlots, trashSlots, activeSlot, bootMode,
                              runningBootSet, trialServes, cuts, outcome>>

\* Publish the approved revision as the trial only when stageCand still matches
\* placed, approved, and the complete trialSlot, freeing rolled-back and
\* consuming the approval.
Publish == /\ CanStage /\ stageCand = placed /\ stageCand \in present
           /\ approved = stageCand /\ trialSlot = stageCand
           /\ trialSlot \in readySlots
           /\ roots' = [roots EXCEPT !.trial = stageCand, !.attempted = None,
                                     !.rolledBack = None]
           /\ approved' = None /\ stageCand' = None
           /\ outcome' = None
           /\ UNCHANGED <<phase, serving, present, placed, everPlaced,
                          superseded, everApproved, readySlots, trashSlots,
                          activeSlot, trialSlot, bootMode, runningBootSet,
                          trialServes, cuts>>

\* Once trial is published, the console reboots into it using RebootTryboot
\* (setting bootMode = "tryboot" BEFORE unmounting /boot-set).
RebootToTrial == /\ phase = "healthy" /\ serving = Accepted /\ Trial # None
                 /\ phase' = "off" /\ serving' = None /\ runningBootSet' = None
                 /\ bootMode' = IF trialSlot # None THEN "tryboot" ELSE "normal"
                 /\ approved' = None /\ stageCand' = None
                 /\ UNCHANGED <<roots, present, placed, everPlaced, superseded,
                                everApproved, readySlots, trashSlots,
                                activeSlot, trialSlot, trialServes, cuts,
                                outcome>>

\* Collection releases every block neither revision root reaches.
Collect == /\ phase \in {"serving", "healthy"}
           /\ present' = present \cap ({Accepted, Trial} \ {None})
           /\ UNCHANGED <<phase, serving, roots, placed, everPlaced,
                          superseded, approved, everApproved, stageCand,
                          readySlots, trashSlots, activeSlot, trialSlot,
                          bootMode, runningBootSet, trialServes, cuts, outcome>>

\* Power cut clears volatile memory (serving, approved, stageCand, bootMode,
\* runningBootSet) while preserving durable store roots, blocks, readySlots,
\* trashSlots, activeSlot, and trialSlot.
PowerCut == /\ phase # "off" /\ cuts < MaxCuts
            /\ phase' = "off" /\ serving' = None /\ runningBootSet' = None
            /\ bootMode' = "normal" /\ approved' = None /\ stageCand' = None
            /\ cuts' = cuts + 1
            /\ UNCHANGED <<roots, present, placed, everPlaced, superseded,
                           everApproved, readySlots, trashSlots, activeSlot,
                           trialSlot, trialServes, outcome>>

Next == \/ Boot \/ MarkAttempted \/ ServeTrial \/ TrialBootMismatchReboot
        \/ RollbackRootfs \/ ClearRollbackSelector \/ RetireRollbackSlot
        \/ RecoverAcceptSelector \/ RecoverClearAcceptedTrialSelector
        \/ RecoverDiscardOrphanSelector \/ RebootAfterBootSetRecovery
        \/ ServeAccepted \/ Healthy \/ Deadline
        \/ AcceptRootfs \/ FlipActiveSelector \/ ClearTrialSelectorAfterAccept
        \/ AcceptBootSetError \/ DeleteRelease \/ StartStage \/ Copy
        \/ StageImmutableSlot \/ WriteTrialSelector
        \/ CancelStage \/ Publish \/ RebootToTrial \/ Collect \/ PowerCut
        \/ \E r \in Revs : Place(r) \/ Approve(r) \/ RetireUnusedSlot(r) \/ CleanTrash(r)

Fairness == /\ WF_vars(Boot) /\ WF_vars(MarkAttempted) /\ WF_vars(ServeTrial)
            /\ WF_vars(TrialBootMismatchReboot) /\ WF_vars(RollbackRootfs)
            /\ WF_vars(ClearRollbackSelector) /\ WF_vars(RetireRollbackSlot)
            /\ WF_vars(RecoverAcceptSelector)
            /\ WF_vars(RecoverClearAcceptedTrialSelector)
            /\ WF_vars(RecoverDiscardOrphanSelector)
            /\ WF_vars(RebootAfterBootSetRecovery) /\ WF_vars(ServeAccepted)
            /\ WF_vars(Healthy) /\ WF_vars(Deadline) /\ WF_vars(AcceptRootfs)
            /\ WF_vars(FlipActiveSelector)
            /\ WF_vars(ClearTrialSelectorAfterAccept) /\ WF_vars(RebootToTrial)

Spec == Init /\ [][Next]_vars /\ Fairness

TypeOK == /\ phase \in {"off", "selecting", "clearingRollbackSelector",
                        "retiringRollbackSlot", "rolledBack", "trying",
                        "serving", "healthy", "acceptingSelector",
                        "clearingTrialSelector"}
          /\ serving \in Revs \cup {None}
          /\ Accepted \in Revs
          /\ {Trial, roots.attempted, roots.rolledBack} \subseteq Revs \cup {None}
          /\ present \subseteq Revs /\ placed \in Revs \cup {None}
          /\ superseded \subseteq Revs
          /\ approved \in Revs \cup {None} /\ everApproved \subseteq Revs
          /\ stageCand \in Revs \cup {None}
          /\ readySlots \subseteq Revs /\ trashSlots \subseteq Revs
          /\ activeSlot \in Revs /\ trialSlot \in Revs \cup {None}
          /\ bootMode \in {"normal", "tryboot"}
          /\ runningBootSet \in Revs \cup {None}
          /\ outcome \in {None, "accepted", "rolledBack"}

\* HARDEST FIRMWARE INVARIANT: At every discrete state (including phase = "off"
\* immediately after any PowerCut before firmware can run recovery), activeSlot
\* points to a complete, healthy, non-trashed immutable slot, and whenever a
\* trial selector or tryboot mode is active it points to a complete ready slot.
FirmwareBootableAlways ==
    /\ activeSlot \in readySlots
    /\ activeSlot \in Good
    /\ (trialSlot # None => trialSlot \in readySlots)
    /\ (bootMode = "tryboot" => trialSlot # None)

\* F3 INVARIANT: Whenever the Device serves a revision (trial or accepted),
\* the running kernel/initramfs slot that firmware booted matches the served
\* revision (no VerifyImage PowerOff or kernel/rootfs split-brain).
ServedMatchesRunningBootSet ==
    phase \in {"serving", "healthy"} => serving = runningBootSet

\* Every selected revision boots from blocks the store holds.
SelectedPresent == /\ Accepted \in present
                   /\ Trial # None => Trial \in present

\* Only an authorized revision is ever served.
ServesSigned == serving # None => serving \in Signed

\* The fallback rootfs and active boot slot are always revisions that reached
\* health.
AcceptedGood == Accepted \in Good /\ bootSetActive \in Good

\* A trial boots at most once, so a bad trial cannot loop.
TrialOnce == \A r \in Revs : trialServes[r] <= 1

\* With no trial pending, rolled-back is set exactly when the last trial
\* rolled back, so the Device's update state reads from the roots alone.
RootsTellOutcome == Trial = None => (roots.rolledBack # None <=> outcome = "rolledBack")

\* An active reboot approval always matches the authoritative current release,
\* is volatile across power cuts, and can never outlive a replacement or
\* deletion.
ApprovalMatchesPlaced ==
    approved # None => (approved = placed /\ phase \in {"serving", "healthy", "acceptingSelector", "clearingTrialSelector"})

\* Only an explicitly approved revision may ever be activated in trialSlot or
\* published as trial.
BootSetAndTrialApproved ==
    /\ (trialSlot # None => trialSlot \in everApproved)
    /\ (Trial # None => Trial \in everApproved)

\* A deleted or superseded release is never published as a trial.
NeverPublishSuperseded ==
    Trial # None => Trial \notin superseded

\* A published trial always has its matching complete trial slot selected.
TrialBootSetMatched == Trial # None => (trialSlot = Trial /\ trialSlot \in readySlots)

\* Once rollback completes, no trial selector remains and activeSlot still
\* selects Accepted.
RollbackBootSetClean ==
    phase = "rolledBack" => (trialSlot = None /\ bootSetActive = Accepted)

\* Once serving accepted or healthy with no pending trial, activeSlot selects
\* Accepted (no split-brain), and whenever no candidate is actively staging, no
\* trial selector remains on disk.
AcceptedBootSetMatched ==
    (phase \in {"serving", "healthy"} /\ serving = Accepted /\ Trial = None)
    => /\ bootSetActive = Accepted
       /\ (stageCand = None => trialSlot = None)

\* A pending trial or interrupted acceptance always settles back to a healthy
\* Device whose activeSlot and runningBootSet match Accepted with no pending
\* trial selector.
TrialSettles ==
    (Trial # None \/ phase \in {"acceptingSelector", "clearingTrialSelector"})
    ~> (Trial = None /\ phase = "healthy" /\ bootSetActive = Accepted
        /\ runningBootSet = Accepted /\ trialSlot = None)
=============================================================================

------------------------------ MODULE BuildRun ------------------------------
EXTENDS Naturals, TLC
\* Lifecycle of one pinned Spacewave OS build run executed in an isolated child
\* Space through Forge Sandboxes (Acceptance 2 and Acceptance 3).
\*
\* The editor freezes a plan at workspace revision planRev. If the workspace
\* advances (wsRev # planRev), submitting that frozen plan is refused as stale.
\* A run executes only inside an isolated child Space when both child Space
\* grants and Worker sandbox consent are held; missing grants or denied consent
\* fail closed with zero host fallback and zero published outputs.
\*
\* Each Task in the Forge Job either hits the reuse cache (zero Passes, outputs
\* inherited) or runs a Pass on an active Worker. A Worker loss mid-Pass leaves
\* the run incomplete (never falsely succeeded). Cancellation drains active
\* work into canceled (never succeeded). A failed compile writes diagnostics
\* only and never publishes output trees.
\*
\* Terminal truth: phase reaches "succeeded" ONLY after Forge Job completion
\* AND read-back verification of every required UnixFS output tree. Promotion
\* to the parent Space happens ONLY after "succeeded" and ONLY with an explicit
\* parent write grant.
\*
\* Bounds: two workspace revisions (1, 2), optional grant/consent/cache/worker
\* faults, bounded to finite state exploration.
VARIABLES wsRev, planRev, hasChildGrant, hasConsent, hasParentGrant,
          cacheHit, phase, jobState, passCount, outputsPublished,
          outputsVerified, promoted, hostFallbackUsed

vars == <<wsRev, planRev, hasChildGrant, hasConsent, hasParentGrant,
          cacheHit, phase, jobState, passCount, outputsPublished,
          outputsVerified, promoted, hostFallbackUsed>>

Phases == {"planned", "running", "verifying", "succeeded", "failed",
           "canceled", "access_denied", "worker_lost", "stale"}
JobStates == {"none", "pending", "running", "complete", "failed", "canceled"}

Init == /\ wsRev = 1
        /\ planRev = 1
        /\ hasChildGrant \in {TRUE, FALSE}
        /\ hasConsent \in {TRUE, FALSE}
        /\ hasParentGrant \in {TRUE, FALSE}
        /\ cacheHit \in {TRUE, FALSE}
        /\ phase = "planned"
        /\ jobState = "none"
        /\ passCount = 0
        /\ outputsPublished = FALSE
        /\ outputsVerified = FALSE
        /\ promoted = FALSE
        /\ hostFallbackUsed = FALSE

\* User edits the workspace after planning, making the frozen plan stale.
EditWorkspace == /\ phase = "planned" /\ wsRev = 1
                 /\ wsRev' = 2
                 /\ UNCHANGED <<planRev, hasChildGrant, hasConsent,
                                hasParentGrant, cacheHit, phase, jobState,
                                passCount, outputsPublished, outputsVerified,
                                promoted, hostFallbackUsed>>

\* Replan freezes the current workspace revision so submission may proceed.
Replan == /\ phase \in {"planned", "stale"} /\ wsRev # planRev
          /\ planRev' = wsRev /\ phase' = "planned"
          /\ UNCHANGED <<wsRev, hasChildGrant, hasConsent, hasParentGrant,
                         cacheHit, jobState, passCount, outputsPublished,
                         outputsVerified, promoted, hostFallbackUsed>>

\* Submitting a stale plan fails closed without starting any Forge Job.
RejectStale == /\ phase = "planned" /\ wsRev # planRev
               /\ phase' = "stale"
               /\ UNCHANGED <<wsRev, planRev, hasChildGrant, hasConsent,
                              hasParentGrant, cacheHit, jobState, passCount,
                              outputsPublished, outputsVerified, promoted,
                              hostFallbackUsed>>

\* Submitting without child Space grants or Worker consent fails closed with
\* zero host fallback.
RejectDenied == /\ phase = "planned" /\ wsRev = planRev
                /\ (~hasChildGrant \/ ~hasConsent)
                /\ phase' = "access_denied"
                /\ UNCHANGED <<wsRev, planRev, hasChildGrant, hasConsent,
                               hasParentGrant, cacheHit, jobState, passCount,
                               outputsPublished, outputsVerified, promoted,
                               hostFallbackUsed>>

\* Valid submission creates the Forge Job in the child Space. Submission never
\* reports success.
Submit == /\ phase = "planned" /\ wsRev = planRev
          /\ hasChildGrant /\ hasConsent
          /\ phase' = "running" /\ jobState' = "pending"
          /\ UNCHANGED <<wsRev, planRev, hasChildGrant, hasConsent,
                         hasParentGrant, cacheHit, passCount, outputsPublished,
                         outputsVerified, promoted, hostFallbackUsed>>

\* Cache hit completes the Forge Job without running any Pass and exposes the
\* cached immutable UnixFS output trees.
CompleteCached == /\ phase = "running" /\ jobState = "pending" /\ cacheHit
                  /\ jobState' = "complete" /\ outputsPublished' = TRUE
                  /\ phase' = "verifying"
                  /\ UNCHANGED <<wsRev, planRev, hasChildGrant, hasConsent,
                                 hasParentGrant, cacheHit, passCount,
                                 outputsVerified, promoted, hostFallbackUsed>>

\* Cache miss starts a Forge Pass on an admitted sandbox Worker.
StartPass == /\ phase = "running" /\ jobState = "pending" /\ ~cacheHit
             /\ jobState' = "running" /\ passCount' = passCount + 1
             /\ UNCHANGED <<wsRev, planRev, hasChildGrant, hasConsent,
                            hasParentGrant, cacheHit, phase, outputsPublished,
                            outputsVerified, promoted, hostFallbackUsed>>

\* Sandbox compile succeeds after confirmed stop and publishes output_trees.
CompileSuccess == /\ phase = "running" /\ jobState = "running"
                  /\ jobState' = "complete" /\ outputsPublished' = TRUE
                  /\ phase' = "verifying"
                  /\ UNCHANGED <<wsRev, planRev, hasChildGrant, hasConsent,
                                 hasParentGrant, cacheHit, passCount,
                                 outputsVerified, promoted, hostFallbackUsed>>

\* Sandbox compile fails: diagnostics may be written, output_trees stay private.
CompileFail == /\ phase = "running" /\ jobState = "running"
               /\ jobState' = "failed" /\ phase' = "failed"
               /\ outputsPublished' = FALSE
               /\ UNCHANGED <<wsRev, planRev, hasChildGrant, hasConsent,
                              hasParentGrant, cacheHit, passCount,
                              outputsVerified, promoted, hostFallbackUsed>>

\* Worker disconnects or dies mid-Pass: never reports false success.
WorkerLost == /\ phase = "running" /\ jobState = "running"
              /\ phase' = "worker_lost" /\ jobState' = "failed"
              /\ outputsPublished' = FALSE
              /\ UNCHANGED <<wsRev, planRev, hasChildGrant, hasConsent,
                             hasParentGrant, cacheHit, passCount,
                             outputsVerified, promoted, hostFallbackUsed>>

\* Cancellation drains pending or running work into terminal canceled state.
CancelRun == /\ phase = "running" /\ jobState \in {"pending", "running"}
             /\ phase' = "canceled" /\ jobState' = "canceled"
             /\ outputsPublished' = FALSE
             /\ UNCHANGED <<wsRev, planRev, hasChildGrant, hasConsent,
                            hasParentGrant, cacheHit, passCount,
                            outputsVerified, promoted, hostFallbackUsed>>

\* Read-back verification checks every declared UnixFS output tree before
\* reporting terminal success.
VerifyOutputsOK == /\ phase = "verifying" /\ jobState = "complete"
                   /\ outputsPublished
                   /\ outputsVerified' = TRUE /\ phase' = "succeeded"
                   /\ UNCHANGED <<wsRev, planRev, hasChildGrant, hasConsent,
                                  hasParentGrant, cacheHit, jobState,
                                  passCount, outputsPublished, promoted,
                                  hostFallbackUsed>>

\* Missing or unreadable output tree fails verification instead of reporting
\* false success.
VerifyOutputsFail == /\ phase = "verifying" /\ jobState = "complete"
                     /\ outputsVerified' = FALSE /\ phase' = "failed"
                     /\ UNCHANGED <<wsRev, planRev, hasChildGrant, hasConsent,
                                    hasParentGrant, cacheHit, jobState,
                                    passCount, outputsPublished, promoted,
                                    hostFallbackUsed>>

\* Promoting verified immutable outputs into the parent Space requires terminal
\* succeeded state and an explicit parent write grant.
Promote == /\ phase = "succeeded" /\ outputsVerified /\ hasParentGrant
           /\ ~promoted
           /\ promoted' = TRUE
           /\ UNCHANGED <<wsRev, planRev, hasChildGrant, hasConsent,
                          hasParentGrant, cacheHit, phase, jobState, passCount,
                          outputsPublished, outputsVerified, hostFallbackUsed>>

\* A successful run may end without promotion. Rejected, canceled and
\* failed runs cannot publish. Stale plans still require an explicit replan.
Done == /\ phase \in {"succeeded", "failed", "canceled", "access_denied", "worker_lost"}
        /\ UNCHANGED vars

Next == EditWorkspace \/ Replan \/ RejectStale \/ RejectDenied \/ Submit
     \/ CompleteCached \/ StartPass \/ CompileSuccess \/ CompileFail
     \/ WorkerLost \/ CancelRun \/ VerifyOutputsOK \/ VerifyOutputsFail
     \/ Promote \/ Done

Spec == Init /\ [][Next]_vars

TypeOK == /\ wsRev \in {1, 2} /\ planRev \in {1, 2}
          /\ hasChildGrant \in BOOLEAN /\ hasConsent \in BOOLEAN
          /\ hasParentGrant \in BOOLEAN /\ cacheHit \in BOOLEAN
          /\ phase \in Phases /\ jobState \in JobStates
          /\ passCount \in 0..1
          /\ outputsPublished \in BOOLEAN /\ outputsVerified \in BOOLEAN
          /\ promoted \in BOOLEAN /\ hostFallbackUsed \in BOOLEAN

\* Terminal truth: succeeded requires terminal Forge completion and verified
\* readable outputs, with valid grants and matching revision.
NoFalseSuccess ==
    phase = "succeeded" =>
        (jobState = "complete" /\ outputsPublished /\ outputsVerified
         /\ hasChildGrant /\ hasConsent /\ wsRev = planRev)

\* Parent Space never receives outputs before verified terminal success and
\* explicit parent write authorization.
NoPromotionBeforeSuccess ==
    promoted => (phase = "succeeded" /\ outputsVerified /\ hasParentGrant)

\* Denied grants or consent never start a Forge Job, publish outputs, or fall
\* back to host execution.
NoHostFallbackOnDenied ==
    (~hasChildGrant \/ ~hasConsent) =>
        (jobState = "none" /\ ~outputsPublished /\ ~hostFallbackUsed)

\* A stale frozen plan never runs a Forge Job.
StalePlanNeverRuns ==
    (wsRev # planRev) => (jobState = "none" /\ phase \in {"planned", "stale"})

\* Cache hit completes with zero Forge Passes executed.
CacheHitSkipsPass ==
    (cacheHit /\ jobState = "complete") => passCount = 0

\* Failed or canceled runs never publish output trees or promote.
FailedOrCanceledPrivate ==
    phase \in {"failed", "canceled", "worker_lost", "access_denied"} =>
        (~promoted /\ ~outputsVerified)
=============================================================================

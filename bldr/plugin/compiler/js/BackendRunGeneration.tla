------------------------ MODULE BackendRunGeneration ------------------------
EXTENDS Naturals, FiniteSets

(* Models in-worker TypeScript backend run generations for one plugin.
   When a backend source file changes (and is not self-accepted at B1), the
   worker starts a new candidate run in a fresh module cache:
   - SDK-managed plugins (viewer SDK) start the candidate alongside the active
     run, atomically switch registrations from activeGen to candidateGen, and
     then abort the old run.
   - Non-SDK plugins stop the old run first and then start the new run.
   - A failed candidate start leaves the old run serving. *)

CONSTANTS MaxGen

VARIABLES
  latestGen,
  activeGen,
  candidateGen,
  candidateState,
  serving,
  sdkManaged

vars == <<latestGen, activeGen, candidateGen, candidateState, serving, sdkManaged>>

Init ==
  /\ latestGen = 1
  /\ activeGen = 1
  /\ candidateGen = 0
  /\ candidateState = "idle"
  /\ serving = {1}
  /\ sdkManaged \in BOOLEAN

(* A backend edit bumps latestGen when no later edit is already queued. *)
BackendEdit ==
  /\ latestGen < MaxGen
  /\ latestGen' = latestGen + 1
  /\ UNCHANGED <<activeGen, candidateGen, candidateState, serving, sdkManaged>>

(* SDK-managed plugin starts a candidate run alongside the active run. *)
StartCandidateSDK ==
  /\ sdkManaged
  /\ candidateState \in {"idle", "failed"}
  /\ activeGen < latestGen
  /\ candidateGen' = latestGen
  /\ candidateState' = "starting"
  /\ UNCHANGED <<latestGen, activeGen, serving, sdkManaged>>

(* Candidate finishes startup and is ready to activate. *)
CandidateReady ==
  /\ candidateState = "starting"
  /\ candidateState' = "ready"
  /\ UNCHANGED <<latestGen, activeGen, candidateGen, serving, sdkManaged>>

(* Candidate fails to start: the old run keeps serving undisturbed. *)
CandidateFail ==
  /\ candidateState = "starting"
  /\ candidateState' = "failed"
  /\ UNCHANGED <<latestGen, activeGen, candidateGen, serving, sdkManaged>>

(* Atomic generation switch in the viewer SDK replaces activeGen with
   candidateGen in one step, then aborts the old run. *)
SwitchGenerationSDK ==
  /\ sdkManaged
  /\ candidateState = "ready"
  /\ activeGen' = candidateGen
  /\ serving' = {candidateGen}
  /\ candidateGen' = 0
  /\ candidateState' = "idle"
  /\ UNCHANGED <<latestGen, sdkManaged>>

(* Non-SDK plugin stops the old run before starting the new run inside its worker. *)
StopOldNonSDK ==
  /\ ~sdkManaged
  /\ candidateState \in {"idle", "failed"}
  /\ activeGen < latestGen
  /\ serving # {}
  /\ serving' = {}
  /\ candidateGen' = latestGen
  /\ candidateState' = "starting"
  /\ UNCHANGED <<latestGen, activeGen, sdkManaged>>

(* Non-SDK candidate becomes the active serving run once ready. *)
ActivateNonSDK ==
  /\ ~sdkManaged
  /\ candidateState = "ready"
  /\ serving = {}
  /\ activeGen' = candidateGen
  /\ serving' = {candidateGen}
  /\ candidateGen' = 0
  /\ candidateState' = "idle"
  /\ UNCHANGED <<latestGen, sdkManaged>>

(* Non-SDK failed start restores activeGen if it was stopped, or keeps serving empty. *)
RecoverNonSDK ==
  /\ ~sdkManaged
  /\ candidateState = "failed"
  /\ serving = {}
  /\ serving' = {activeGen}
  /\ candidateGen' = 0
  /\ candidateState' = "idle"
  /\ UNCHANGED <<latestGen, activeGen, sdkManaged>>

Idle ==
  /\ activeGen = latestGen
  /\ candidateState = "idle"
  /\ UNCHANGED vars

Next ==
  \/ BackendEdit
  \/ StartCandidateSDK
  \/ CandidateReady
  \/ CandidateFail
  \/ SwitchGenerationSDK
  \/ StopOldNonSDK
  \/ ActivateNonSDK
  \/ RecoverNonSDK
  \/ Idle

Spec ==
  Init /\ [][Next]_vars
    /\ WF_vars(StartCandidateSDK)
    /\ WF_vars(SwitchGenerationSDK)
    /\ WF_vars(StopOldNonSDK)
    /\ WF_vars(ActivateNonSDK)
    /\ WF_vars(RecoverNonSDK)

TypeOK ==
  /\ latestGen \in 1..MaxGen
  /\ activeGen \in 1..MaxGen
  /\ candidateGen \in 0..MaxGen
  /\ candidateState \in {"idle", "starting", "ready", "failed"}
  /\ serving \subseteq 1..MaxGen
  /\ sdkManaged \in BOOLEAN

(* Two generations of one plugin's registrations never serve together. *)
AtMostOneGenerationServing ==
  Cardinality(serving) <= 1

(* For SDK-managed plugins, a failed start always leaves the old run serving. *)
SDKFailedStartKeepsOldServing ==
  (sdkManaged /\ candidateState = "failed") => (serving = {activeGen})

=============================================================================

------------------------- MODULE ResumeEffects -------------------------
EXTENDS Naturals, FiniteSets

(* Models FlowgraphRun preview, resume, effectful unknown receipts, and
   visit-count preservation (sdk/flowgraph/run/resume-preview.go, run.go,
   advance.go) for one pure Step, one effectful Step that may lose its reply,
   and one bounded loop Step.

   Safety properties checked:
   - PreviewMatchesResume: every Step that actually starts on Resume is in the
     set PreviewRerun computed for the exact same choices.
   - NoUnapprovedEffectRerun: the effectful Step never executes beyond its
     initial lost-reply attempt without an explicit APPROVE_RERUN decision.
   - VisitsMonotonic: visit counts never decrease across resumes.
   - BoundEnforced: a bounded loop never exceeds MaxVisits + extraVisits. *)

CONSTANTS MaxVisits, MaxExtra, MaxApprovals

Steps == {"pure", "effect", "loop"}

VARIABLES
  phase,         \* "paused" or "running"
  visits,        \* [Steps -> 0..(MaxVisits + MaxExtra)]
  extraVisits,   \* cumulative approved extra visits for "loop"
  receipt,       \* "none", "confirmed", or "unknown" for "effect"
  waiting,       \* subset of Steps that currently have ready arrivals
  paused,        \* subset of Steps currently parked in PausedBranches
  effectCalls,   \* total external invocations of "effect"
  approvedCount, \* total explicit APPROVE_RERUN grants for "effect"
  lastPreview,   \* subset of Steps predicted to RERUN by the latest Resume
  lastRan        \* subset of Steps actually activated since the latest Resume

vars == <<phase, visits, extraVisits, receipt, waiting, paused,
          effectCalls, approvedCount, lastPreview, lastRan>>

EffectiveLimit == MaxVisits + extraVisits

Init ==
  /\ phase = "paused"
  /\ visits = [s \in Steps |-> CASE s = "pure" -> 1
                                 [] s = "effect" -> 1
                                 [] s = "loop" -> MaxVisits]
  /\ extraVisits = 0
  /\ receipt = "unknown"
  /\ waiting = {"pure", "effect", "loop"}
  /\ paused = {"pure", "effect", "loop"}
  /\ effectCalls = 1
  /\ approvedCount = 0
  /\ lastPreview = {}
  /\ lastRan = {}

\* PreviewRerun computes the exact Steps that would rerun under effectDecision
\* ("none", "approve", "keep_paused") and grantedExtra visits for "loop".
PreviewRerun(effectDecision, grantedExtra) ==
  {s \in waiting :
    /\ (s # "loop" \/ visits["loop"] < EffectiveLimit + grantedExtra)
    /\ (s # "effect" \/ effectDecision # "keep_paused")}

\* RequiresApproval is TRUE when "effect" would rerun without explicit approval.
RequiresApproval(effectDecision, grantedExtra) ==
  "effect" \in PreviewRerun(effectDecision, grantedExtra) /\ effectDecision # "approve"

\* Resume transitions from paused under explicit choices. Refused calls leave
\* every state variable unchanged.
Resume(effectDecision, grantedExtra) ==
  /\ phase = "paused"
  /\ effectDecision \in {"none", "approve", "keep_paused"}
  /\ extraVisits + grantedExtra <= MaxExtra
  /\ ~RequiresApproval(effectDecision, grantedExtra)
  /\ (effectDecision # "approve" \/ approvedCount < MaxApprovals)
  /\ LET rerun == PreviewRerun(effectDecision, grantedExtra)
         held  == waiting \ rerun
         approvesEffect == ("effect" \in rerun) /\ (effectDecision = "approve")
     IN /\ extraVisits' = extraVisits + grantedExtra
        /\ paused' = held
        /\ phase' = IF rerun # {} THEN "running" ELSE "paused"
        /\ approvedCount' = IF approvesEffect THEN approvedCount + 1 ELSE approvedCount
        /\ lastPreview' = rerun
        /\ lastRan' = {}
        /\ UNCHANGED <<visits, receipt, waiting, effectCalls>>

\* Activate runs one ready unpaused Step during the running phase.
Activate(s) ==
  /\ phase = "running"
  /\ s \in waiting \ paused
  /\ (s # "loop" \/ visits["loop"] < EffectiveLimit)
  /\ visits' = [visits EXCEPT ![s] = @ + 1]
  /\ lastRan' = lastRan \cup {s}
  /\ IF s = "effect" THEN
       /\ effectCalls' = effectCalls + 1
       /\ \/ /\ receipt' = "confirmed"
             /\ waiting' = waiting \ {"effect"}
             /\ UNCHANGED paused
          \/ /\ receipt' = "unknown"
             /\ paused' = paused \cup {"effect"}
             /\ UNCHANGED waiting
     ELSE IF s = "loop" THEN
       /\ UNCHANGED <<receipt, waiting, effectCalls>>
       /\ paused' = IF visits["loop"] + 1 >= EffectiveLimit THEN paused \cup {"loop"} ELSE paused
     ELSE
       /\ waiting' = waiting \ {"pure"}
       /\ UNCHANGED <<receipt, paused, effectCalls>>
  /\ UNCHANGED <<phase, extraVisits, approvedCount, lastPreview>>

\* Settle returns the run to paused once no ready unpaused Step remains.
Settle ==
  /\ phase = "running"
  /\ waiting \ paused = {}
  /\ phase' = "paused"
  /\ UNCHANGED <<visits, extraVisits, receipt, waiting, paused,
                 effectCalls, approvedCount, lastPreview, lastRan>>

Next ==
  \/ \E d \in {"none", "approve", "keep_paused"}, g \in 0..MaxExtra : Resume(d, g)
  \/ \E s \in Steps : Activate(s)
  \/ Settle

Spec == Init /\ [][Next]_vars

\* Every Step activated after a Resume was predicted in PreviewRerun.
PreviewMatchesResume == lastRan \subseteq lastPreview

\* The effectful Step never executes beyond its initial lost-reply attempt
\* without an explicit APPROVE_RERUN decision for each additional attempt.
NoUnapprovedEffectRerun == effectCalls <= 1 + approvedCount

\* Loop visits never exceed MaxVisits + approved extraVisits.
BoundEnforced == visits["loop"] <= EffectiveLimit

\* Visit counts never drop below their initial values across resumes.
VisitsMonotonic ==
  /\ visits["pure"] >= 1
  /\ visits["effect"] >= 1
  /\ visits["loop"] >= MaxVisits
=============================================================================

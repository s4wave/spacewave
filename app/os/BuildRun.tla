---- MODULE BuildRun ----
\* The OS Editor's Build view: a run of the saved OS Config through the
\* Space's OS build service, from its plan to its verified outputs.
\*
\* The build service owns a run's phase and whether its outputs are
\* verified; build-run.ts mirrors them and owns the press in flight. The
\* editor (OSEditor.tla) owns the draft and only tells this view whether
\* the saved revision is unchanged. Plan needs that saved revision; Start
\* needs a plan of the current saved revision; a run reads Succeeded and
\* offers its images only once the service verified its outputs; an ended
\* run stays ended until a new plan replaces it. Without the build service
\* Plan stays off and the view says why. A person picks which verified
\* output tree the view shows, the images or a system source role; its
\* files and its copy describe only that tree, and a copy in flight keeps
\* its tree shown until it answers. The service fixes which trees a run may
\* copy when it plans the run; Copy is offered only for a granted tree.
\* BuildRun.mutants.json lists the refuted designs and the rule each breaks.

EXTENDS Naturals

People == {"writer", "reader"}
Buttons == {"plan", "start", "cancel", "promote"}

Runs == {"none", "planned", "running", "verifying", "succeeded", "failed",
         "canceled", "denied", "lost", "stale"}
Requests == {"none", "plan", "start", "cancel"}
Promotions == {"none", "promoting", "promoted", "failed"}
Artifacts == IF Roles THEN {"images", "role"} ELSE {"images"}

\* dirty: the draft differs from the saved revision. saving: a save is in
\* flight. run: the build service's phase of the run shown. verified: the
\* service verified that run's outputs. fresh: the run was planned for the
\* current saved revision. req: the plan, start or cancel press in flight.
\* promo: the copy of an output tree into the Space. art: the output tree
\* shown. pa: the tree the last copy press asked for.
CONSTANT RunApi \* the Space serves the OS build service
CONSTANT Roles  \* the run hands off system source outputs beside its images
CONSTANT Granted \* the trees the run's plan may copy into the Space
ASSUME Granted \subseteq Artifacts

VARIABLES dirty, saving, run, verified, fresh, req, promo, art, pa
vars == <<dirty, saving, run, verified, fresh, req, promo, art, pa>>

Writer(p) == p = "writer"
Ended == run \in {"succeeded", "failed", "canceled", "denied", "lost", "stale"}
\* Rank orders the phases the service moves a run through; it never moves
\* one back, so a snapshot of a lower rank is older than the one shown.
Rank(r) ==
  CASE r = "none" -> 0 [] r = "planned" -> 1 [] r = "running" -> 2
    [] r = "verifying" -> 3 [] OTHER -> 4
\* Keep is the run shown after a snapshot of phase s: an older one is dropped.
Keep(s) == IF Rank(s) < Rank(run) THEN run ELSE s
Verified == run = "succeeded" /\ verified
\* Busy holds Plan back: a press is in flight or the run is live, including
\* a success whose outputs are not verified yet.
Busy == req # "none" \/ run \in {"running", "verifying"}
        \/ (run = "succeeded" /\ ~verified)
Gate(p) == RunApi /\ Writer(p) /\ ~dirty /\ ~saving
Live(p) == RunApi /\ Writer(p) /\ req = "none"

\* The presses on screen, derived from the state alone.
Shown(p) ==
  (IF Gate(p) /\ ~Busy THEN {"plan"} ELSE {})
  \cup (IF Gate(p) /\ req = "none" /\ run = "planned" /\ fresh THEN {"start"} ELSE {})
  \cup (IF Live(p) /\ run \in {"running", "verifying"} THEN {"cancel"} ELSE {})
  \cup (IF Live(p) /\ Verified /\ art \in Granted /\ promo \in {"none", "failed"}
         THEN {"promote"} ELSE {})

\* What the build service accepts.
Allowed(p, b) ==
  CASE b = "plan" -> Gate(p) /\ req = "none"
    [] b = "start" -> Gate(p) /\ req = "none" /\ run = "planned" /\ fresh
    [] b = "cancel" -> Live(p) /\ run \in {"running", "verifying"}
    [] b = "promote" -> Live(p) /\ Verified /\ art \in Granted /\ promo # "promoting"
    [] OTHER -> FALSE

\* What the Build view says while a press is missing.
Hint(p) ==
  CASE ~RunApi -> "Build not available"
    [] ~Writer(p) -> "Read only"
    [] saving -> "Saving"
    [] dirty -> "Save the draft first"
    [] req = "plan" -> "Planning build"
    [] req = "start" -> "Starting build"
    [] req = "cancel" -> "Canceling build"
    [] run = "running" -> "Building"
    [] run \in {"verifying", "succeeded"} /\ ~verified -> "Verifying outputs"
    [] promo = "promoting" -> "Copying images"
    [] OTHER -> ""

Press(b) == b \in Shown("writer")

Init ==
  /\ dirty = FALSE /\ saving = FALSE
  /\ run = "none" /\ verified = FALSE /\ fresh = FALSE /\ req = "none"
  /\ promo = "none" /\ art = "images" /\ pa = "images"

\* The editor changes the draft or starts a save; a draft in flight keeps
\* the run shown.
EditDraft ==
  /\ ~saving /\ dirty' = ~dirty
  /\ UNCHANGED <<saving, run, verified, fresh, req, promo>>
  /\ UNCHANGED <<art, pa>>

SaveDraft ==
  /\ dirty /\ ~saving /\ saving' = TRUE
  /\ UNCHANGED <<dirty, run, verified, fresh, req, promo>>
  /\ UNCHANGED <<art, pa>>

\* A written save moves the saved revision past any plan; a refused one
\* keeps the draft and the plan.
SaveSettle ==
  /\ saving /\ saving' = FALSE
  /\ \/ dirty' = FALSE /\ fresh' = FALSE
     \/ UNCHANGED <<dirty, fresh>>
  /\ UNCHANGED <<run, verified, req, promo>>
  /\ UNCHANGED <<art, pa>>

\* Plan, Start and Cancel each send one request; a newer one waits.
Plan ==
  /\ Press("plan") /\ req' = "plan"
  /\ UNCHANGED <<dirty, saving, run, verified, fresh, promo>>
  /\ UNCHANGED <<art, pa>>

Start ==
  /\ Press("start") /\ req' = "start"
  /\ UNCHANGED <<dirty, saving, run, verified, fresh, promo>>
  /\ UNCHANGED <<art, pa>>

Cancel ==
  /\ Press("cancel") /\ req' = "cancel"
  /\ UNCHANGED <<dirty, saving, run, verified, fresh, promo>>
  /\ UNCHANGED <<art, pa>>

\* A plan is a new run of the saved revision, or a refusal that keeps the
\* run shown.
PlanAnswer ==
  /\ req = "plan" /\ req' = "none"
  /\ \/ run' = "planned" /\ verified' = FALSE /\ fresh' = TRUE /\ promo' = "none"
        /\ art' = "images" /\ pa' = "images"
     \/ UNCHANGED <<run, verified, fresh, promo, art, pa>>
  /\ UNCHANGED <<dirty, saving>>

\* A start answer may arrive after the watch saw the run move on or end;
\* the run keeps its later phase.
StartAnswer ==
  /\ req = "start" /\ req' = "none"
  /\ \/ run' = Keep("running")
     \/ run' = run
  /\ UNCHANGED <<dirty, saving, verified, fresh, promo>>
  /\ UNCHANGED <<art, pa>>

\* The cancel answer ends the press; the watch reports the canceled phase.
CancelAnswer ==
  /\ req = "cancel" /\ req' = "none"
  /\ UNCHANGED <<dirty, saving, run, verified, fresh, promo>>
  /\ UNCHANGED <<art, pa>>

\* The watch reports the service's next phase of a live run. Success may
\* come before verification; verification then follows.
Watch ==
  /\ \/ run = "planned" /\ run' \in {"running", "stale"} /\ verified' = FALSE
     \/ run = "running" /\ verified' = FALSE
        /\ run' \in {"verifying", "failed", "canceled", "denied", "lost"}
     \/ run = "verifying" /\ run' \in {"succeeded", "failed", "canceled"}
        /\ verified' \in BOOLEAN
     \/ run = "succeeded" /\ ~verified /\ run' = run /\ verified' = TRUE
  /\ UNCHANGED <<dirty, saving, fresh, req, promo>>
  /\ UNCHANGED <<art, pa>>

\* The watch delivers a snapshot older than the run shown, such as the
\* planned snapshot it sent before Start; the editor drops it.
LateSnapshot ==
  /\ \E s \in Runs \ {"none"} : Rank(s) < Rank(run) /\ run' = Keep(s)
  /\ UNCHANGED <<dirty, saving, verified, fresh, req, promo>>
  /\ UNCHANGED <<art, pa>>

\* Promote copies the verified output tree shown into the Space.
Promote ==
  /\ Press("promote") /\ promo' = "promoting" /\ pa' = art
  /\ UNCHANGED <<dirty, saving, run, verified, fresh, req, art>>

\* Anyone may switch the verified output tree shown, except while a copy
\* is in flight; the switch drops the shown tree's copy result.
ChooseArtifact ==
  /\ Verified /\ promo # "promoting" /\ \E a \in Artifacts \ {art} : art' = a
  /\ promo' = "none"
  /\ UNCHANGED <<dirty, saving, run, verified, fresh, req, pa>>

PromoteAnswer ==
  /\ promo = "promoting"
  /\ \E q \in {"promoted", "failed"} : promo' = q
  /\ UNCHANGED <<dirty, saving, run, verified, fresh, req>>
  /\ UNCHANGED <<art, pa>>

Next ==
  \/ EditDraft \/ SaveDraft \/ SaveSettle
  \/ Plan \/ Start \/ Cancel \/ PlanAnswer \/ StartAnswer \/ CancelAnswer
  \/ Watch \/ LateSnapshot \/ Promote \/ PromoteAnswer \/ ChooseArtifact

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

TypeOK ==
  /\ dirty \in BOOLEAN /\ saving \in BOOLEAN /\ run \in Runs
  /\ verified \in BOOLEAN /\ fresh \in BOOLEAN /\ req \in Requests
  /\ promo \in Promotions /\ art \in Artifacts /\ pa \in Artifacts

\* Plan and Start are offered only for the saved revision.
BuildOnlySaved == Shown("writer") \cap {"plan", "start"} # {} => ~dirty /\ ~saving
\* Start is offered only for a plan of the current saved revision.
StartOnlyFresh == "start" \in Shown("writer") => run = "planned" /\ fresh
\* The images are offered only from a run whose outputs the service verified.
PromoteOnlyVerified == "promote" \in Shown("writer") => Verified
\* Copy is offered only for a tree the run's plan granted.
PromoteOnlyGranted == "promote" \in Shown("writer") => art \in Granted
\* A copy's result is shown only beside the tree it copied.
CopyDescribesShown == promo # "none" => pa = art
\* Building stays off while the Space has no build service.
BuildNeedsRunApi == ~RunApi => Shown("writer") = {}
\* A reader never sees a press that changes a run.
ReaderOnlyReads == Shown("reader") = {}
\* A run only moves forward until a plan answer replaces it, so Start is
\* never offered again for a run that started.
PhasesOnlyAdvance ==
  [][Rank(run') >= Rank(run) \/ (req = "plan" /\ run' = "planned")]_vars
\* An ended run stays ended until a plan answer replaces it.
TerminalSticks ==
  [][Ended => run' = run \/ (req = "plan" /\ run' = "planned")]_vars
====

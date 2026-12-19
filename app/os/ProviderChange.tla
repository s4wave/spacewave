---- MODULE ProviderChange ----
\* One change of a Spacewave OS Config's base root or kernel provider in
\* Setup, from the change form to its save through the OS sources service.
\*
\* The World owns the saved revision; another writer may save at any time,
\* and the editor learns of it later. sources-model.ts owns the open change
\* and the revision it is fenced on. A change is previewed first; Apply is
\* offered only for a preview with no blocking error, of the saved revision
\* the editor knows, while the draft has no unsaved edits. Apply sends the
\* previewed revision as the fence, and the service refuses a save over any
\* other. ProviderChange.mutants.json lists the refuted designs.

EXTENDS Naturals

People == {"writer", "reader"}
Buttons == {"change", "preview", "apply", "repreview", "cancel"}
Steps == {"none", "form", "previewing", "previewed", "previewFailed",
          "applying", "applyFailed", "stale"}
Max == 2

\* svc: the Space serves the sources service. saved: the World's saved
\* revision. seen: the saved revision the editor knows. dirty: the draft
\* has unsaved edits. step: the open change. rev: the revision the change
\* is previewed and fenced on. blocked: its preview has a blocking error.
VARIABLES svc, saved, seen, dirty, step, rev, blocked
vars == <<svc, saved, seen, dirty, step, rev, blocked>>

Writer(p) == p = "writer"
Gate(p) == svc /\ Writer(p)
Applicable == step \in {"previewed", "applyFailed"} /\ ~blocked /\ ~dirty

\* The presses on screen, derived from the state alone.
Shown(p) ==
  (IF Gate(p) /\ ~dirty /\ step = "none" THEN {"change"} ELSE {})
  \cup (IF Gate(p) /\ step = "form" THEN {"preview"} ELSE {})
  \cup (IF Gate(p) /\ Applicable THEN {"apply"} ELSE {})
  \cup (IF Gate(p) /\ step \in {"stale", "previewFailed"} THEN {"repreview"} ELSE {})
  \cup (IF Gate(p) /\ step \notin {"none", "applying"} THEN {"cancel"} ELSE {})

\* What the editor accepts.
Allowed(p, b) ==
  CASE b = "change" -> Gate(p) /\ ~dirty /\ step = "none"
    [] b = "preview" -> Gate(p) /\ step = "form"
    [] b = "apply" -> Gate(p) /\ Applicable
    [] b = "repreview" -> Gate(p) /\ step \in {"stale", "previewFailed"}
    [] b = "cancel" -> Gate(p) /\ step \notin {"none", "applying"}
    [] OTHER -> FALSE

\* What Setup says while a press is missing.
Hint(p) ==
  CASE ~svc -> "Providers unavailable"
    [] ~Writer(p) -> "Read only"
    [] step = "previewing" -> "Previewing"
    [] step = "applying" -> "Saving provider"
    [] dirty -> "Save the draft first"
    [] OTHER -> ""

Press(b) == b \in Shown("writer")

Init ==
  /\ svc \in BOOLEAN /\ saved = 0 /\ seen = 0 /\ dirty = FALSE
  /\ step = "none" /\ rev = 0 /\ blocked = FALSE

\* Another writer saves the OS Config.
OtherSave ==
  /\ saved < Max /\ saved' = saved + 1
  /\ UNCHANGED <<svc, seen, dirty, step, rev, blocked>>

\* The editor learns the saved revision. A save in flight settles by its
\* own answer; a preview in flight restarts for the new revision; any
\* other change of an older revision is stale.
See ==
  /\ seen < saved /\ seen' = saved
  /\ IF step \in {"none", "form", "applying"} THEN UNCHANGED <<step, rev>>
     ELSE IF step = "previewing" THEN rev' = saved /\ UNCHANGED step
     ELSE step' = "stale" /\ rev' = saved
  /\ UNCHANGED <<svc, saved, dirty, blocked>>

\* The draft gains or drops unsaved edits.
Edit ==
  /\ step # "applying" /\ dirty' = ~dirty
  /\ UNCHANGED <<svc, saved, seen, step, rev, blocked>>

Change ==
  /\ Press("change") /\ step' = "form"
  /\ UNCHANGED <<svc, saved, seen, dirty, rev, blocked>>

Preview ==
  /\ (Press("preview") \/ Press("repreview"))
  /\ step' = "previewing" /\ rev' = seen
  /\ UNCHANGED <<svc, saved, seen, dirty, blocked>>

PreviewAnswer ==
  /\ step = "previewing"
  /\ \/ step' = "previewed" /\ blocked' \in BOOLEAN
     \/ step' = "previewFailed" /\ blocked' = FALSE
  /\ UNCHANGED <<svc, saved, seen, dirty, rev>>

Apply ==
  /\ Press("apply") /\ step' = "applying"
  /\ UNCHANGED <<svc, saved, seen, dirty, rev, blocked>>

\* The service saves over the fenced revision only, or refuses: a stale
\* fence, or another reason the person can retry. After a refusal the
\* editor reads the saved revision back, a typed number rather than the
\* refusal's words, so a change behind a newer save turns stale before
\* the World's watch reports it. If that read fails, the refusal's kind
\* decides, and a refusal once a newer save is known is stale.
ApplyAnswer ==
  /\ step = "applying"
  /\ \/ /\ rev = saved /\ saved < Max /\ saved' = saved + 1
        /\ step' = "none" /\ UNCHANGED <<seen, rev>>
     \/ /\ UNCHANGED saved /\ seen' = saved
        /\ IF rev = saved THEN step' = "applyFailed" /\ UNCHANGED rev
           ELSE rev' = saved /\ step' = "stale"
     \/ /\ UNCHANGED <<saved, seen>>
        /\ \/ rev # saved /\ step' = "stale" /\ rev' = seen
           \/ IF rev = seen THEN step' = "applyFailed" /\ UNCHANGED rev
              ELSE step' = "stale" /\ rev' = seen
  /\ UNCHANGED <<svc, dirty, blocked>>

\* The Space drops its sources service. A save in flight may still land,
\* but its answer is lost, so the change shows the save failed; a fresh
\* Apply after the service returns is fenced like any other, and a lost
\* save once a newer save is known is stale. A preview in flight fails.
\* Neither request is sent again on its own.
Drop ==
  /\ svc /\ svc' = FALSE
  /\ CASE step = "applying" /\ rev # seen -> step' = "stale" /\ rev' = seen
       [] step = "applying" -> step' = "applyFailed" /\ UNCHANGED rev
       [] step = "previewing" -> step' = "previewFailed" /\ UNCHANGED rev
       [] OTHER -> UNCHANGED <<step, rev>>
  /\ IF step = "applying" /\ rev = saved /\ saved < Max
       THEN saved' \in {saved, saved + 1}
       ELSE UNCHANGED saved
  /\ UNCHANGED <<seen, dirty, blocked>>

Restore ==
  /\ ~svc /\ svc' = TRUE
  /\ UNCHANGED <<saved, seen, dirty, step, rev, blocked>>

Cancel ==
  /\ Press("cancel") /\ step' = "none" /\ blocked' = FALSE
  /\ UNCHANGED <<svc, saved, seen, dirty, rev>>

Next ==
  \/ OtherSave \/ See \/ Edit \/ Change \/ Preview \/ PreviewAnswer
  \/ Apply \/ ApplyAnswer \/ Cancel \/ Drop \/ Restore

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

TypeOK ==
  /\ svc \in BOOLEAN /\ saved \in 0..Max /\ seen \in 0..saved
  /\ dirty \in BOOLEAN /\ step \in Steps /\ rev \in 0..Max
  /\ blocked \in BOOLEAN

\* Apply is offered only for a preview with no blocking error, while the
\* draft has no unsaved edits.
ApplyOnlyPreviewed ==
  "apply" \in Shown("writer") =>
    step \in {"previewed", "applyFailed"} /\ ~blocked /\ ~dirty
\* Apply is never offered for a preview of a revision older than the one
\* the editor knows.
ApplyOnlyCurrent == "apply" \in Shown("writer") => rev = seen
\* Changing a provider stays off while the Space has no sources service.
ChangeNeedsService == ~svc => Shown("writer") = {}
\* A reader never sees a press that changes a provider.
ReaderOnlyReads == Shown("reader") = {}
\* Saving shows only while the service that carries the save is there.
SaveNeedsService == step = "applying" => svc
\* A provider save lands only over the revision its change was previewed
\* for, never over a newer save it did not see.
NoOverwrite ==
  [][(step = "applying" /\ step' = "none") => rev = saved]_vars
====

---- MODULE SceneViewer ----
\* The Scene viewer as one person sees it. The Scene opens, its layers load
\* (a splat, the placed objects, a graph; one layer stands for each, since
\* each loads and fails on its own the same way), a person with the write
\* role picks the splat an empty Scene shows, and places a SpatialFrame on
\* the room: Place opens a picker of things not yet placed, or a form that
\* makes a new tag to place. Clicking a marker, or its row in the placed
\* things list, opens its object's viewer.
\* Another writer may delete the Scene or take the person's write role away
\* while the screen is open.
EXTENDS Naturals

People == {"me"}
Buttons == {"orbit", "open", "retry", "add", "place", "pick", "newtag", "create",
            "canceltag", "drop", "cancel", "retrysave", "discard"}

VARIABLES
  gl,     \* the browser can draw WebGL 2: ok or none
  scene,  \* the Scene object: loading, ready, gone (deleted by another writer)
  layer,  \* a layer: none (the Scene has none yet), loading, shown, failed
  role,   \* the person's role in the Space: writer or reader
  mode,   \* the tool: orbit, or placing (picking a spot for a new frame)
  save,   \* the placement write: idle, pending, failed
  picker  \* Place's picker: closed, list, or the new tag's form: editing,
          \* saving (the tag's write), failed
vars == <<gl, scene, layer, role, mode, save, picker>>

TypeOK ==
  /\ gl \in {"ok", "none"} /\ scene \in {"loading", "ready", "gone"}
  /\ layer \in {"none", "loading", "shown", "failed"} /\ role \in {"writer", "reader"}
  /\ mode \in {"orbit", "placing"} /\ save \in {"idle", "pending", "failed"}
  /\ picker \in {"closed", "list", "editing", "saving", "failed"}

Drawing == gl = "ok" /\ scene = "ready"

\* The buttons on screen, derived from the state alone.
Shown(p) ==
  IF ~Drawing THEN {}
  ELSE (IF layer = "shown" THEN {"orbit"} ELSE {})
    \cup (IF layer \in {"loading", "shown"} /\ mode = "orbit" THEN {"open"} ELSE {})
    \cup (IF layer = "failed" THEN {"retry"} ELSE {})
    \cup (IF role = "writer" /\ layer \in {"none", "failed"} THEN {"add"} ELSE {})
    \cup (IF role = "writer" /\ layer = "shown" /\ mode = "orbit" /\ save = "idle" THEN {"place"} ELSE {})
    \cup (IF picker = "list" THEN {"pick", "newtag"} ELSE {})
    \cup (IF picker \in {"editing", "failed"} THEN {"create", "canceltag"} ELSE {})
    \cup (IF mode = "placing" THEN {"drop", "cancel"} ELSE {})
    \cup (IF save = "failed" THEN {"discard"} \cup
           (IF role = "writer" THEN {"retrysave"} ELSE {}) ELSE {})

\* The rule the World applies: only a writer's layer, tag or placement is
\* stored. Orbit, opening an object, retrying a read, cancelling and
\* discarding change nothing stored.
Allowed(p, b) ==
  b \in {"add", "place", "pick", "newtag", "create", "drop", "retrysave"} => role = "writer"

\* What the screen says when it has nothing to press.
Hint(p) ==
  IF gl = "none" THEN "This browser cannot draw 3D"
  ELSE IF scene = "loading" THEN "Opening the Scene"
  ELSE IF scene = "gone" THEN "This Scene was deleted"
  ELSE IF layer = "loading" THEN "Loading the splat"
  ELSE IF layer = "none" THEN "This Scene has no splat yet"
  ELSE IF picker = "saving" THEN "Creating the tag"
  ELSE ""

Init ==
  /\ gl \in {"ok", "none"} /\ scene = "loading" /\ layer = "none"
  /\ role \in {"writer", "reader"} /\ mode = "orbit" /\ save = "idle"
  /\ picker = "closed"

Press(b) == b \in Shown("me")
\* The Scene opens with or without a splat layer to load.
SceneOpens == scene = "loading" /\ scene' = "ready" /\ layer' \in {"none", "loading"}
  /\ UNCHANGED <<gl, role, mode, save, picker>>
\* Another writer deletes the Scene; the open tool closes with it.
SceneDeleted == scene # "gone" /\ scene' = "gone" /\ mode' = "orbit"
  /\ picker' = "closed" /\ UNCHANGED <<gl, layer, role, save>>
LayerLoads == scene = "ready" /\ layer = "loading" /\ layer' = "shown"
  /\ UNCHANGED <<gl, scene, role, mode, save, picker>>
LayerFails == scene = "ready" /\ layer = "loading" /\ layer' = "failed"
  /\ UNCHANGED <<gl, scene, role, mode, save, picker>>
\* Picking a splat writes the layer to the Scene and loads it at once; a
\* failed write fails the layer the same way a failed read does, and Retry
\* repeats whichever failed.
Add == Press("add") /\ layer' = "loading"
  /\ UNCHANGED <<gl, scene, role, mode, save, picker>>
Retry == Press("retry") /\ layer' = "loading"
  /\ UNCHANGED <<gl, scene, role, mode, save, picker>>
\* Place opens the picker, or closes it with the form in it; a tag whose
\* write was in flight is made but not placed, and the list offers it.
Place == Press("place") /\ picker' = (IF picker = "closed" THEN "list" ELSE "closed")
  /\ UNCHANGED <<gl, scene, layer, role, mode, save>>
Pick == Press("pick") /\ picker' = "closed" /\ mode' = "placing"
  /\ UNCHANGED <<gl, scene, layer, role, save>>
NewTag == Press("newtag") /\ picker' = "editing"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save>>
\* Create writes the tag; once the World has it, the tool places it.
Create == Press("create") /\ picker' = "saving"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save>>
CancelTag == Press("canceltag") /\ picker' = "list"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save>>
TagCreated == picker = "saving" /\ role = "writer" /\ picker' = "closed" /\ mode' = "placing"
  /\ UNCHANGED <<gl, scene, layer, role, save>>
TagRefused == picker = "saving" /\ picker' = "failed"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save>>
Cancel == Press("cancel") /\ mode' = "orbit"
  /\ UNCHANGED <<gl, scene, layer, role, save, picker>>
\* Dropping writes the frame; its marker shows at once and stays until the
\* World watch shows the write or the write fails.
Drop == Press("drop") /\ mode' = "orbit" /\ save' = "pending"
  /\ UNCHANGED <<gl, scene, layer, role, picker>>
Saved == save = "pending" /\ role = "writer" /\ save' = "idle"
  /\ UNCHANGED <<gl, scene, layer, role, mode, picker>>
\* The write fails: the network, a deleted Scene, or a role taken away.
Rejected == save = "pending" /\ save' = "failed"
  /\ UNCHANGED <<gl, scene, layer, role, mode, picker>>
RetrySave == Press("retrysave") /\ save' = "pending"
  /\ UNCHANGED <<gl, scene, layer, role, mode, picker>>
Discard == Press("discard") /\ save' = "idle"
  /\ UNCHANGED <<gl, scene, layer, role, mode, picker>>
\* Another writer changes the person's role. Losing the write role closes the
\* placing tool and the picker, since their writes could no longer succeed;
\* a tag whose write was in flight is not placed.
Demoted == role = "writer" /\ role' = "reader" /\ mode' = "orbit" /\ picker' = "closed"
  /\ UNCHANGED <<gl, scene, layer, save>>
Promoted == role = "reader" /\ role' = "writer"
  /\ UNCHANGED <<gl, scene, layer, mode, save, picker>>

Next ==
  \/ SceneOpens \/ SceneDeleted \/ LayerLoads \/ LayerFails \/ Retry \/ Add
  \/ Place \/ Pick \/ NewTag \/ Create \/ CancelTag \/ TagCreated \/ TagRefused
  \/ Cancel \/ Drop \/ Saved \/ Rejected \/ RetrySave \/ Discard
  \/ Demoted \/ Promoted

Spec == Init /\ [][Next]_vars /\ WF_vars(SceneOpens) /\ WF_vars(Saved \/ Rejected)
  /\ WF_vars(TagCreated \/ TagRefused)

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* A browser without WebGL shows the reason and no controls.
NoGLShowsNothing == gl = "none" => Shown("me") = {}
\* A failed layer always offers Retry while the Scene draws.
FailedLayerHasRetry == Drawing /\ layer = "failed" => "retry" \in Shown("me")

\* A placement in flight always ends saved or failed.
SaveSettles == save = "pending" ~> save # "pending"
\* A tag's write in flight always ends placing it, refused, or closed.
TagSettles == picker = "saving" ~> picker # "saving"
====

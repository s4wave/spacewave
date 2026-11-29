---- MODULE SceneViewer ----
\* The Scene viewer as one person sees it. The Scene opens, its layers load
\* (a splat, the placed objects, a graph; one layer stands for each, since
\* each loads and fails on its own the same way), a person with the write
\* role picks the splat an empty Scene shows, and places a SpatialFrame on
\* the room. Another writer may delete the Scene or take the person's write
\* role away while the screen is open.
EXTENDS Naturals

People == {"me"}
Buttons == {"orbit", "retry", "add", "place", "drop", "cancel", "retrysave", "discard"}

VARIABLES
  gl,     \* the browser can draw WebGL 2: ok or none
  scene,  \* the Scene object: loading, ready, gone (deleted by another writer)
  layer,  \* a layer: none (the Scene has none yet), loading, shown, failed
  role,   \* the person's role in the Space: writer or reader
  mode,   \* the tool: orbit, or placing (picking a spot for a new frame)
  save    \* the placement write: idle, pending, failed
vars == <<gl, scene, layer, role, mode, save>>

TypeOK ==
  /\ gl \in {"ok", "none"} /\ scene \in {"loading", "ready", "gone"}
  /\ layer \in {"none", "loading", "shown", "failed"} /\ role \in {"writer", "reader"}
  /\ mode \in {"orbit", "placing"} /\ save \in {"idle", "pending", "failed"}

Drawing == gl = "ok" /\ scene = "ready"

\* The buttons on screen, derived from the state alone.
Shown(p) ==
  IF ~Drawing THEN {}
  ELSE (IF layer = "shown" THEN {"orbit"} ELSE {})
    \cup (IF layer = "failed" THEN {"retry"} ELSE {})
    \cup (IF role = "writer" /\ layer \in {"none", "failed"} THEN {"add"} ELSE {})
    \cup (IF role = "writer" /\ layer = "shown" /\ mode = "orbit" /\ save = "idle" THEN {"place"} ELSE {})
    \cup (IF mode = "placing" THEN {"drop", "cancel"} ELSE {})
    \cup (IF save = "failed" THEN {"discard"} \cup
           (IF role = "writer" THEN {"retrysave"} ELSE {}) ELSE {})

\* The rule the World applies: only a writer's layer or placement is stored.
\* Orbit, retrying a read, cancelling and discarding change nothing stored.
Allowed(p, b) == b \in {"add", "place", "drop", "retrysave"} => role = "writer"

\* What the screen says when it has nothing to press.
Hint(p) ==
  IF gl = "none" THEN "This browser cannot draw 3D"
  ELSE IF scene = "loading" THEN "Opening the Scene"
  ELSE IF scene = "gone" THEN "This Scene was deleted"
  ELSE IF layer = "loading" THEN "Loading the splat"
  ELSE IF layer = "none" THEN "This Scene has no splat yet"
  ELSE ""

Init ==
  /\ gl \in {"ok", "none"} /\ scene = "loading" /\ layer = "none"
  /\ role \in {"writer", "reader"} /\ mode = "orbit" /\ save = "idle"

Press(b) == b \in Shown("me")
\* The Scene opens with or without a splat layer to load.
SceneOpens == scene = "loading" /\ scene' = "ready" /\ layer' \in {"none", "loading"}
  /\ UNCHANGED <<gl, role, mode, save>>
\* Another writer deletes the Scene; the open tool closes with it.
SceneDeleted == scene # "gone" /\ scene' = "gone" /\ mode' = "orbit"
  /\ UNCHANGED <<gl, layer, role, save>>
LayerLoads == scene = "ready" /\ layer = "loading" /\ layer' = "shown"
  /\ UNCHANGED <<gl, scene, role, mode, save>>
LayerFails == scene = "ready" /\ layer = "loading" /\ layer' = "failed"
  /\ UNCHANGED <<gl, scene, role, mode, save>>
\* Picking a splat writes the layer to the Scene and loads it at once; a
\* failed write fails the layer the same way a failed read does, and Retry
\* repeats whichever failed.
Add == Press("add") /\ layer' = "loading"
  /\ UNCHANGED <<gl, scene, role, mode, save>>
Retry == Press("retry") /\ layer' = "loading"
  /\ UNCHANGED <<gl, scene, role, mode, save>>
Place == Press("place") /\ mode' = "placing"
  /\ UNCHANGED <<gl, scene, layer, role, save>>
Cancel == Press("cancel") /\ mode' = "orbit"
  /\ UNCHANGED <<gl, scene, layer, role, save>>
\* Dropping writes the frame; its marker shows at once and stays until the
\* World watch shows the write or the write fails.
Drop == Press("drop") /\ mode' = "orbit" /\ save' = "pending"
  /\ UNCHANGED <<gl, scene, layer, role>>
Saved == save = "pending" /\ role = "writer" /\ save' = "idle"
  /\ UNCHANGED <<gl, scene, layer, role, mode>>
\* The write fails: the network, a deleted Scene, or a role taken away.
Rejected == save = "pending" /\ save' = "failed"
  /\ UNCHANGED <<gl, scene, layer, role, mode>>
RetrySave == Press("retrysave") /\ save' = "pending"
  /\ UNCHANGED <<gl, scene, layer, role, mode>>
Discard == Press("discard") /\ save' = "idle"
  /\ UNCHANGED <<gl, scene, layer, role, mode>>
\* Another writer changes the person's role. Losing the write role closes the
\* placing tool, since its drop could no longer succeed.
Demoted == role = "writer" /\ role' = "reader" /\ mode' = "orbit"
  /\ UNCHANGED <<gl, scene, layer, save>>
Promoted == role = "reader" /\ role' = "writer"
  /\ UNCHANGED <<gl, scene, layer, mode, save>>

Next ==
  \/ SceneOpens \/ SceneDeleted \/ LayerLoads \/ LayerFails \/ Retry \/ Add
  \/ Place \/ Cancel \/ Drop \/ Saved \/ Rejected \/ RetrySave \/ Discard
  \/ Demoted \/ Promoted

Spec == Init /\ [][Next]_vars /\ WF_vars(SceneOpens) /\ WF_vars(Saved \/ Rejected)

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* A browser without WebGL shows the reason and no controls.
NoGLShowsNothing == gl = "none" => Shown("me") = {}
\* A failed layer always offers Retry while the Scene draws.
FailedLayerHasRetry == Drawing /\ layer = "failed" => "retry" \in Shown("me")

\* A placement in flight always ends saved or failed.
SaveSettles == save = "pending" ~> save # "pending"
====

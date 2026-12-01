---- MODULE SceneViewer ----
\* The Scene viewer as one person sees it. The Scene opens, its layers load
\* (the splat and the placed objects; one layer stands for both, since each
\* loads and fails on its own the same way), a person with the write role
\* picks the splat an empty Scene shows, and places a SpatialFrame on
\* the room: Place opens a picker of things not yet placed, or a form that
\* makes a new tag to place. Clicking a marker, or its row in the placed
\* things list, opens its object's viewer. A writer adds a graph layer of
\* chosen World objects and the quads between them, and drags a node to pin
\* it where it is dropped; the pin is one write, like a placement.
\* A Scene whose root frame is anchored on the Earth lets the person zoom out
\* from the room to the globe and back with the same controls, with no mode
\* to switch. Another writer may delete the Scene, take the person's write
\* role away, or anchor or unanchor the root while the screen is open. A
\* failed read of the Scene says nothing about whether it exists, so it is
\* its own state with Retry, never the deleted one.
EXTENDS Naturals

People == {"me"}
Buttons == {"orbit", "open", "retry", "add", "place", "pick", "newtag", "create",
            "canceltag", "drop", "cancel", "retrysave", "discard", "addgraph",
            "retrygraph", "drag", "retrypin", "discardpin", "globe", "retryscene"}

VARIABLES
  gl,     \* the browser can draw WebGL 2: ok or none
  scene,  \* the Scene object: loading, ready, gone (deleted by another writer),
          \* failed (its read failed)
  layer,  \* a layer: none (the Scene has none yet), loading, shown, failed
  role,   \* the person's role in the Space: writer or reader
  mode,   \* the tool: orbit, or placing (picking a spot for a new frame)
  save,   \* the placement write: idle, pending, failed
  picker, \* Place's picker: closed, list, or the new tag's form: editing,
          \* saving (the tag's write), failed
  graph,  \* the graph layer: none, loading, shown, failed
  pin,    \* a dragged node's pin write: idle, pending, failed
  anchor  \* the root frame's place on the Earth: none or set
vars == <<gl, scene, layer, role, mode, save, picker, graph, pin, anchor>>

TypeOK ==
  /\ gl \in {"ok", "none"} /\ scene \in {"loading", "ready", "gone", "failed"}
  /\ layer \in {"none", "loading", "shown", "failed"} /\ role \in {"writer", "reader"}
  /\ mode \in {"orbit", "placing"} /\ save \in {"idle", "pending", "failed"}
  /\ picker \in {"closed", "list", "editing", "saving", "failed"}
  /\ graph \in {"none", "loading", "shown", "failed"} /\ pin \in {"idle", "pending", "failed"}
  /\ anchor \in {"none", "set"}

Drawing == gl = "ok" /\ scene = "ready"

\* The buttons on screen, derived from the state alone.
Shown(p) ==
  IF ~Drawing THEN (IF gl = "ok" /\ scene = "failed" THEN {"retryscene"} ELSE {})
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
    \cup (IF role = "writer" /\ graph = "none" THEN {"addgraph"} ELSE {})
    \cup (IF graph = "failed" THEN {"retrygraph"} ELSE {})
    \cup (IF role = "writer" /\ graph = "shown" /\ mode = "orbit" /\ pin = "idle" THEN {"drag"} ELSE {})
    \cup (IF pin = "failed" THEN {"discardpin"} \cup
           (IF role = "writer" THEN {"retrypin"} ELSE {}) ELSE {})
    \cup (IF anchor = "set" THEN {"globe"} ELSE {})

\* The rule the World applies: only a writer's layer, tag, placement or pin
\* is stored. Orbit, opening an object, retrying a read, cancelling and
\* discarding change nothing stored. The globe draws only around a root
\* frame with a place on the Earth.
Allowed(p, b) ==
  /\ b \in {"add", "place", "pick", "newtag", "create", "drop", "retrysave",
            "addgraph", "drag", "retrypin"} => role = "writer"
  /\ b = "globe" => anchor = "set"

\* What the screen says when it has nothing to press.
Hint(p) ==
  IF gl = "none" THEN "This browser cannot draw 3D"
  ELSE IF scene = "loading" THEN "Opening the Scene"
  ELSE IF scene = "gone" THEN "Object not found"
  ELSE IF scene = "failed" THEN "Could not read the Scene"
  ELSE IF layer = "loading" THEN "Loading the splat"
  ELSE IF layer = "none" THEN "This Scene has no splat yet"
  ELSE IF picker = "saving" THEN "Creating the tag"
  ELSE ""

Init ==
  /\ gl \in {"ok", "none"} /\ scene = "loading" /\ layer = "none"
  /\ role \in {"writer", "reader"} /\ mode = "orbit" /\ save = "idle"
  /\ picker = "closed" /\ graph = "none" /\ pin = "idle" /\ anchor = "none"

Press(b) == b \in Shown("me")
\* The Scene opens with or without a splat layer to load.
SceneOpens == scene = "loading" /\ scene' = "ready" /\ layer' \in {"none", "loading"}
  /\ graph' \in {"none", "loading"} /\ anchor' \in {"none", "set"}
  /\ UNCHANGED <<gl, role, mode, save, picker, pin>>
\* Another writer deletes the Scene; the open tool closes with it. Only a
\* read that answers can show the deletion.
SceneDeleted == scene \in {"loading", "ready"} /\ scene' = "gone" /\ mode' = "orbit"
  /\ picker' = "closed" /\ UNCHANGED <<gl, layer, role, save, graph, pin, anchor>>
\* The Scene's read fails as it opens; the screen offers Retry, which reads it
\* again. A read that fails after the Scene opened shows the same screen and
\* keeps the open tools for the reopen; the spec leaves that path out, since
\* the tools' states across a reopen take it past the chart's state budget,
\* and FailedSceneHasRetry depends on the Scene's state alone.
SceneFails == scene = "loading" /\ scene' = "failed"
  /\ UNCHANGED <<gl, layer, role, mode, save, picker, graph, pin, anchor>>
RetryScene == Press("retryscene") /\ scene' = "loading"
  /\ UNCHANGED <<gl, layer, role, mode, save, picker, graph, pin, anchor>>
LayerLoads == scene = "ready" /\ layer = "loading" /\ layer' = "shown"
  /\ UNCHANGED <<gl, scene, role, mode, save, picker, graph, pin, anchor>>
LayerFails == scene = "ready" /\ layer = "loading" /\ layer' = "failed"
  /\ UNCHANGED <<gl, scene, role, mode, save, picker, graph, pin, anchor>>
\* Picking a splat writes the layer to the Scene and loads it at once; a
\* failed write fails the layer the same way a failed read does, and Retry
\* repeats whichever failed.
Add == Press("add") /\ layer' = "loading"
  /\ UNCHANGED <<gl, scene, role, mode, save, picker, graph, pin, anchor>>
Retry == Press("retry") /\ layer' = "loading"
  /\ UNCHANGED <<gl, scene, role, mode, save, picker, graph, pin, anchor>>
\* Place opens the picker, or closes it with the form in it; a tag whose
\* write was in flight is made but not placed, and the list offers it.
Place == Press("place") /\ picker' = (IF picker = "closed" THEN "list" ELSE "closed")
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, graph, pin, anchor>>
Pick == Press("pick") /\ picker' = "closed" /\ mode' = "placing"
  /\ UNCHANGED <<gl, scene, layer, role, save, graph, pin, anchor>>
NewTag == Press("newtag") /\ picker' = "editing"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, graph, pin, anchor>>
\* Create writes the tag; once the World has it, the tool places it.
Create == Press("create") /\ picker' = "saving"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, graph, pin, anchor>>
CancelTag == Press("canceltag") /\ picker' = "list"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, graph, pin, anchor>>
TagCreated == picker = "saving" /\ role = "writer" /\ picker' = "closed" /\ mode' = "placing"
  /\ UNCHANGED <<gl, scene, layer, role, save, graph, pin, anchor>>
TagRefused == picker = "saving" /\ picker' = "failed"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, graph, pin, anchor>>
Cancel == Press("cancel") /\ mode' = "orbit"
  /\ UNCHANGED <<gl, scene, layer, role, save, picker, graph, pin, anchor>>
\* Dropping writes the frame; its marker shows at once and stays until the
\* World watch shows the write or the write fails.
Drop == Press("drop") /\ mode' = "orbit" /\ save' = "pending"
  /\ UNCHANGED <<gl, scene, layer, role, picker, graph, pin, anchor>>
Saved == save = "pending" /\ role = "writer" /\ save' = "idle"
  /\ UNCHANGED <<gl, scene, layer, role, mode, picker, graph, pin, anchor>>
\* The write fails: the network, a deleted Scene, or a role taken away.
Rejected == save = "pending" /\ save' = "failed"
  /\ UNCHANGED <<gl, scene, layer, role, mode, picker, graph, pin, anchor>>
RetrySave == Press("retrysave") /\ save' = "pending"
  /\ UNCHANGED <<gl, scene, layer, role, mode, picker, graph, pin, anchor>>
Discard == Press("discard") /\ save' = "idle"
  /\ UNCHANGED <<gl, scene, layer, role, mode, picker, graph, pin, anchor>>
\* Another writer changes the person's role. Losing the write role closes the
\* placing tool and the picker, since their writes could no longer succeed;
\* a tag whose write was in flight is not placed.
Demoted == role = "writer" /\ role' = "reader" /\ mode' = "orbit" /\ picker' = "closed"
  /\ UNCHANGED <<gl, scene, layer, save, graph, pin, anchor>>
Promoted == role = "reader" /\ role' = "writer"
  /\ UNCHANGED <<gl, scene, layer, mode, save, picker, graph, pin, anchor>>

\* Add graph writes a graph layer of the chosen sources and loads it; a
\* failed write fails it as a failed read does.
AddGraph == Press("addgraph") /\ graph' = "loading"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, picker, pin, anchor>>
RetryGraph == Press("retrygraph") /\ graph' = "loading"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, picker, pin, anchor>>
GraphLoads == scene = "ready" /\ graph = "loading" /\ graph' = "shown"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, picker, pin, anchor>>
GraphFails == scene = "ready" /\ graph = "loading" /\ graph' = "failed"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, picker, pin, anchor>>
\* Dropping a dragged node writes its pin; the node stays where it was
\* dropped until the World watch shows the pin or the write fails.
Drag == Press("drag") /\ pin' = "pending"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, picker, graph, anchor>>
PinSaved == pin = "pending" /\ role = "writer" /\ pin' = "idle"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, picker, graph, anchor>>
PinRefused == pin = "pending" /\ pin' = "failed"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, picker, graph, anchor>>
RetryPin == Press("retrypin") /\ pin' = "pending"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, picker, graph, anchor>>
\* Discard returns the node to the layout.
DiscardPin == Press("discardpin") /\ pin' = "idle"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, picker, graph, anchor>>

\* Another writer anchors the root frame on the Earth, or clears its anchor;
\* the camera stays where it is, and the globe comes or goes around it.
Anchored == scene = "ready" /\ anchor' = "set"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, picker, graph, pin>>
Unanchored == scene = "ready" /\ anchor' = "none"
  /\ UNCHANGED <<gl, scene, layer, role, mode, save, picker, graph, pin>>

Next ==
  \/ SceneOpens \/ SceneDeleted \/ SceneFails \/ RetryScene \/ LayerLoads \/ LayerFails \/ Retry \/ Add
  \/ Place \/ Pick \/ NewTag \/ Create \/ CancelTag \/ TagCreated \/ TagRefused
  \/ Cancel \/ Drop \/ Saved \/ Rejected \/ RetrySave \/ Discard
  \/ Demoted \/ Promoted
  \/ AddGraph \/ RetryGraph \/ GraphLoads \/ GraphFails
  \/ Drag \/ PinSaved \/ PinRefused \/ RetryPin \/ DiscardPin
  \/ Anchored \/ Unanchored

Spec == Init /\ [][Next]_vars /\ WF_vars(SceneOpens) /\ WF_vars(Saved \/ Rejected)
  /\ WF_vars(TagCreated \/ TagRefused) /\ WF_vars(PinSaved \/ PinRefused)

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* A browser without WebGL shows the reason and no controls.
NoGLShowsNothing == gl = "none" => Shown("me") = {}
\* A failed read of the Scene always offers Retry.
FailedSceneHasRetry == gl = "ok" /\ scene = "failed" => "retryscene" \in Shown("me")
\* A failed layer always offers Retry while the Scene draws.
FailedLayerHasRetry == Drawing /\ layer = "failed" => "retry" \in Shown("me")
\* A failed graph always offers Retry, and a failed pin always offers Discard.
FailedGraphHasRetry == Drawing /\ graph = "failed" => "retrygraph" \in Shown("me")
FailedPinHasDiscard == Drawing /\ pin = "failed" => "discardpin" \in Shown("me")

\* A placement in flight always ends saved or failed.
SaveSettles == save = "pending" ~> save # "pending"
\* A tag's write in flight always ends placing it, refused, or closed.
TagSettles == picker = "saving" ~> picker # "saving"
\* A pin in flight always ends saved or failed.
PinSettles == pin = "pending" ~> pin # "pending"
====

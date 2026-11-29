---- MODULE SceneEntity ----
\* One tracked object in a Scene, as a viewer sees it. A detector on a Device
\* sends the object's poses on a track; a recorder stores them as history. The
\* viewer subscribes while the transport reports the Device up, plays live
\* poses, notices when the Device leaves or returns or the track ends, and can
\* scrub to a past time that the stored history covers or misses.
EXTENDS Naturals

VARIABLES
  dev,    \* the detector's Device: up or down
  track,  \* the viewer's subscription: connecting, open, or ended
  fresh,  \* a live pose arrived within the last second
  known,  \* what the viewer's transport reports about the Device: up or down
  clock,  \* the Scene's clock: live or scrub
  at,     \* the scrubbed time: covered by stored history, or a gap
  view    \* what the viewer shows
vars == <<dev, track, fresh, known, clock, at, view>>

Views == {"connecting", "live", "stale", "ended", "offline", "history", "gap"}

TypeOK ==
  /\ dev \in {"up", "down"} /\ track \in {"connecting", "open", "ended"}
  /\ fresh \in BOOLEAN /\ known \in {"up", "down"}
  /\ clock \in {"live", "scrub"} /\ at \in {"covered", "gap"} /\ view \in Views

Init ==
  /\ dev = "up" /\ track = "connecting" /\ fresh = FALSE /\ known = "up"
  /\ clock = "live" /\ at = "covered" /\ view = "connecting"

\* What a live clock shows from the viewer's knowledge. An open track with no
\* pose in the last second holds the last pose, or the stored placement.
LiveView(k, tr, f) ==
  IF k = "down" THEN "offline"
  ELSE IF tr = "connecting" THEN "connecting"
  ELSE IF tr = "ended" THEN "ended"
  ELSE IF f THEN "live" ELSE "stale"

\* Show v on a live clock; a scrubbing clock keeps the stored view.
Show(v) == view' = (IF clock = "live" THEN v ELSE view)

\* The Device admits the subscription while the transport reports it up.
Open == track = "connecting" /\ known = "up" /\ dev = "up"
  /\ track' = "open" /\ Show(LiveView(known, "open", fresh))
  /\ UNCHANGED <<dev, fresh, known, clock, at>>
\* A pose arrives on the open track.
Arrive == track = "open" /\ dev = "up" /\ fresh' = TRUE
  /\ Show(LiveView(known, track, TRUE))
  /\ UNCHANGED <<dev, track, known, clock, at>>
\* A second passes with no pose.
Stall == fresh /\ fresh' = FALSE
  /\ Show(LiveView(known, track, FALSE))
  /\ UNCHANGED <<dev, track, known, clock, at>>
\* The Device stops serving the track, or refuses it, while its link stays.
\* The viewer does not retry in a loop: the Device's next change resubscribes.
Ends == track = "open" /\ track' = "ended" /\ fresh' = FALSE
  /\ Show(LiveView(known, "ended", FALSE))
  /\ UNCHANGED <<dev, known, clock, at>>
DeviceSleeps == dev = "up" /\ dev' = "down"
  /\ UNCHANGED <<track, fresh, known, clock, at, view>>
DeviceWakes == dev = "down" /\ dev' = "up"
  /\ UNCHANGED <<track, fresh, known, clock, at, view>>
\* The transport reports that the Device left or came back. Either way the
\* viewer drops its subscription and, once the Device is up, subscribes again.
Notice == known # dev /\ known' = dev /\ track' = "connecting" /\ fresh' = FALSE
  /\ Show(LiveView(dev, "connecting", FALSE))
  /\ UNCHANGED <<dev, clock, at>>
\* The Device's object changes while it stays up, such as its node coming
\* back; an ended track subscribes again.
Revise == track = "ended" /\ known = "up" /\ track' = "connecting"
  /\ Show(LiveView(known, "connecting", FALSE))
  /\ UNCHANGED <<dev, fresh, known, clock, at>>
\* The person drags the time bar back. The bar is drawn over stored history,
\* so leaving live lands on a stored time.
Back == clock = "live" /\ clock' = "scrub" /\ at' = "covered" /\ view' = "history"
  /\ UNCHANGED <<dev, track, fresh, known>>
\* While looking back, the person moves along the time bar.
Scrub(p) == clock = "scrub" /\ at # p /\ at' = p
  /\ view' = (IF p = "covered" THEN "history" ELSE "gap")
  /\ UNCHANGED <<dev, track, fresh, known, clock>>
\* The person presses Live. The view waits for the next live pose, since the
\* playout buffer needs one before it can play.
PressLive == clock = "scrub" /\ clock' = "live" /\ fresh' = FALSE
  /\ view' = LiveView(known, track, FALSE)
  /\ UNCHANGED <<dev, track, known, at>>

Next ==
  \/ Open \/ Arrive \/ Stall \/ Ends \/ DeviceSleeps \/ DeviceWakes
  \/ Notice \/ Revise \/ Back \/ \E p \in {"covered", "gap"} : Scrub(p)
  \/ PressLive

Spec == Init /\ [][Next]_vars /\ WF_vars(Open) /\ WF_vars(Arrive) /\ WF_vars(Notice)

\* A position shown as live is less than a second old, from an open track.
LiveIsFresh == view = "live" => fresh /\ track = "open"
\* The view says offline only after the transport reports the Device gone.
OfflineOnlyWhenGone == view = "offline" => known = "down"
\* A live clock tells the person why nothing moves: offline, connecting,
\* ended, or stale.
LiveExplains == clock = "live" => view = LiveView(known, track, fresh)
\* While scrubbing, the view shows stored history or a gap, never live poses.
ScrubShowsStore == clock = "scrub" => view \in {"history", "gap"}
\* A scrubbed position comes from stored history that covers the time.
HistoryIsStored == view = "history" => at = "covered"
\* A time the recorder missed shows as a gap.
GapShown == clock = "scrub" /\ at = "gap" => view = "gap"

\* A live clock with the Device up comes to live poses, unless the track
\* ends and waits for the Device's next change.
LiveReturns == (clock = "live" /\ dev = "up")
  ~> (view = "live" \/ clock = "scrub" \/ dev = "down" \/ track = "ended")
====

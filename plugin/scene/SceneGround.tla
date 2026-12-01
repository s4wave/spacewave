---- MODULE SceneGround ----
\* The provider's ground around a Scene whose root frame has a place on the
\* Earth, as the person viewing it sees it. Anchoring the root asks Spacewave
\* Cloud for a globe session. The cloud opens one, counted against the
\* account's daily allowance, whose provider tiles draw the ground; or refuses
\* it, because the account has no Spacewave Cloud, the globe is switched off,
\* or the plan lacks it; or refuses it until the next day's allowance; or
\* fails. An open session ends after its hours. Drawn tiles stay drawn, and no
\* more are read, while the allowance waits, after a failure and after the
\* session ends, until a refusal or clearing the anchor drops them. Another
\* writer may anchor or clear the root at any time.
EXTENDS Naturals

People == {"me"}
Buttons == {"globe", "reopen"}

VARIABLES
  anchor, \* the root frame's place on the Earth: none or set
  ground, \* the session: off (no anchor), opening (the request), shown,
          \* none (refused), limit (today's sessions are spent), failed,
          \* expired (the session's hours ended)
  drawn   \* provider tiles are on screen
vars == <<anchor, ground, drawn>>

TypeOK ==
  /\ anchor \in {"none", "set"}
  /\ ground \in {"off", "opening", "shown", "none", "limit", "failed", "expired"}
  /\ drawn \in BOOLEAN

\* The presses on screen, derived from the state alone. Zooming out to the
\* globe is the canvas itself.
Shown(p) ==
  (IF anchor = "set" THEN {"globe"} ELSE {})
    \cup (IF ground \in {"failed", "expired"} THEN {"reopen"} ELSE {})

\* The globe draws only around a root with a place on the Earth, and only such
\* a root opens a session.
Allowed(p, b) == anchor = "set"

\* What the screen says while the ground waits or is missing.
Hint(p) ==
  IF ground = "opening" THEN "Opening the globe"
  ELSE IF ground = "none" THEN "No globe, and why"
  ELSE IF ground = "limit" THEN "No globe until the allowance returns"
  ELSE IF anchor = "none" THEN "No place on the Earth"
  ELSE ""

Init == anchor \in {"none", "set"} /\ ground = (IF anchor = "set" THEN "opening" ELSE "off")
  /\ drawn = FALSE

\* Another writer anchors or clears the root. Clearing it ends the session
\* and drops its tiles.
Anchored == anchor = "none" /\ anchor' = "set" /\ ground' = "opening" /\ UNCHANGED drawn
Unanchored == anchor = "set" /\ anchor' = "none" /\ ground' = "off" /\ drawn' = FALSE

\* The session request answers.
Opens == ground = "opening" /\ ground' = "shown" /\ drawn' = TRUE /\ UNCHANGED anchor
Refused == ground = "opening" /\ ground' = "none" /\ drawn' = FALSE /\ UNCHANGED anchor
Limited == ground = "opening" /\ ground' = "limit" /\ UNCHANGED <<anchor, drawn>>
Fails == ground = "opening" /\ ground' = "failed" /\ UNCHANGED <<anchor, drawn>>
\* The session's hours end; its tiles stay drawn.
Expires == ground = "shown" /\ ground' = "expired" /\ UNCHANGED <<anchor, drawn>>
\* The next day's allowance arrives, at the time the refusal named.
LimitEnds == ground = "limit" /\ ground' = "opening" /\ UNCHANGED <<anchor, drawn>>
\* Reopen spends another session of the day's allowance.
Reopen == "reopen" \in Shown("me") /\ Allowed("me", "reopen")
  /\ ground' = "opening" /\ UNCHANGED <<anchor, drawn>>

Next ==
  \/ Anchored \/ Unanchored \/ Opens \/ Refused \/ Limited \/ Fails
  \/ Expires \/ LimitEnds \/ Reopen

Spec == Init /\ [][Next]_vars /\ WF_vars(Opens \/ Refused \/ Limited \/ Fails)

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* A failed or ended session always offers Reopen.
EndedHasReopen == ground \in {"failed", "expired"} => "reopen" \in Shown("me")
\* Only an anchored root has a session or drawn tiles.
OnlyAnchored == anchor = "none" => ground = "off" /\ ~drawn
\* While the ground waits or is missing, the screen says why. NobodyIsStuck
\* cannot see this, because an anchored root always shows the globe press.
GroundSaysWhy == ground \in {"opening", "none", "limit"} => Hint("me") # ""
\* A refused account sees no provider tiles.
RefusedDrawsNothing == ground = "none" => ~drawn
\* A request always answers, unless the anchor is cleared first.
Settles == ground = "opening" ~> ground # "opening"
====

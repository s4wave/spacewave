---- MODULE ShellHistoryButtons ----
EXTENDS Naturals
\* Back and forward on the shell's header row. The desktop app has no browser
\* toolbar, so the shell draws the pair at the right end of its top-right tab
\* strip. The pair walks the window's session history, the same stack the
\* browser's own buttons walk, so a browser shell draws nothing. A shell
\* embedded in another app's tab has a memory navigation with no window
\* history, and its host owns the window's, so it draws nothing either.
\*
\* A button is disabled at its end of the stack. A runtime without the
\* Navigation API cannot read either end, so both stay enabled there and a
\* press past an end does nothing, as in a browser.

\* desktop: the desktop app's root shell. browser: the root shell in a browser
\* tab. embedded: a shell mounted inside another app's tab, on either runtime.
People == {"desktop", "browser", "embedded"}

Buttons == {"back", "forward"}

\* The longest stack the model explores.
MaxDepth == 3

VARIABLES
  depth,   \* entries in the window's session history
  index,   \* the current entry, 1-based
  readable \* the runtime reports canGoBack and canGoForward
vars == <<depth, index, readable>>

TypeOK ==
  /\ depth \in 1..MaxDepth
  /\ index \in 1..depth
  /\ readable \in BOOLEAN

CanBack == ~readable \/ index > 1
CanForward == ~readable \/ index < depth

\* The enabled buttons each person sees.
Shown(p) ==
  IF p # "desktop" THEN {}
  ELSE (IF CanBack THEN {"back"} ELSE {}) \cup (IF CanForward THEN {"forward"} ELSE {})

\* The window's history accepts a traversal at any entry; one past an end is
\* a no-op the browser also allows.
Allowed(p, b) == p = "desktop"

\* With no enabled button, the disabled arrows (desktop) or the browser's own
\* toolbar (browser) or the host shell's arrows (embedded) say where history is.
Hint(p) ==
  CASE p = "desktop" -> "disabled arrows at the ends of history"
    [] p = "browser" -> "the browser's own back and forward"
    [] OTHER -> "the host shell's back and forward"

Init ==
  /\ depth = 1
  /\ index = 1
  /\ readable \in BOOLEAN

\* A link, a tab switch, or a typed path pushes an entry and drops forward.
Navigate ==
  /\ index < MaxDepth
  /\ depth' = index + 1
  /\ index' = index + 1
  /\ UNCHANGED readable

Back ==
  /\ "back" \in Shown("desktop")
  /\ index' = IF index > 1 THEN index - 1 ELSE index
  /\ UNCHANGED <<depth, readable>>

Forward ==
  /\ "forward" \in Shown("desktop")
  /\ index' = IF index < depth THEN index + 1 ELSE index
  /\ UNCHANGED <<depth, readable>>

Next == Navigate \/ Back \/ Forward

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* With readable history, an enabled button always moves the current entry.
EnabledButtonsMove ==
  readable =>
    /\ ("back" \in Shown("desktop") => index > 1)
    /\ ("forward" \in Shown("desktop") => index < depth)

\* Only the desktop root shell draws the pair.
OnlyDesktopDraws == \A p \in People \ {"desktop"} : Shown(p) = {}
====

---- MODULE PromptBar ----
\* The prompt bar: a message field over a row of presses, with a menu of
\* sources that opens on an @ word and a menu of commands on a / word. The
\* caller owns the draft, the send and the run, as SessionViewer.tla models
\* them; the bar owns only its menu: which word it completes, the row it
\* highlights, and whether Escape dismissed it.
\*
\* The menu is derived from the draft's last word, never stored, so it
\* cannot outlive its word. Enter picks the highlighted row while a menu is
\* open and otherwise sends; Shift+Enter starts a new line, which is typing.
\* PromptBar.mutants.json lists the refuted designs and the rule each breaks.

People == {"person"}
Buttons == {"type", "pick", "dismiss", "send", "stop"}

\* draft: the field, as the caller holds it: empty, text, or text ending in
\* an @ word or a / word. rows: whether the open word matches any row.
\* dismissed: Escape closed the menu for the word being typed. cmd: the
\* caller's send in flight. run: the reply, idle, running, or stopping
\* after Stop.
VARIABLES draft, rows, dismissed, cmd, run
vars == <<draft, rows, dismissed, cmd, run>>

Drafts == {"empty", "text", "atWord", "slashWord"}

\* WordMenu is the menu the draft's last word asks for.
WordMenu ==
  CASE draft = "atWord" -> "sources"
    [] draft = "slashWord" -> "commands"
    [] OTHER -> "none"

\* Menu is the menu on screen. A send in flight locks the field, which
\* closes its menu.
Menu == IF cmd = "sending" \/ dismissed THEN "none" ELSE WordMenu

\* The presses on screen, derived from the state alone. Send shows while
\* the draft holds text and nothing is in flight, as SessionViewer's send.
Shown(p) ==
  (IF cmd = "none" THEN {"type"} ELSE {})
  \cup (IF Menu # "none" /\ rows = "some" THEN {"pick"} ELSE {})
  \cup (IF Menu # "none" THEN {"dismiss"} ELSE {})
  \cup (IF draft # "empty" /\ cmd = "none" THEN {"send"} ELSE {})
  \cup (IF run = "running" THEN {"stop"} ELSE {})

\* What the bar and its caller accept: a pick needs a matching row on an
\* open menu, a send a draft and no send in flight, a stop a running reply.
Allowed(p, b) ==
  CASE b = "pick" -> Menu # "none" /\ rows = "some"
    [] b = "dismiss" -> Menu # "none"
    [] b = "send" -> draft # "empty" /\ cmd = "none"
    [] b = "stop" -> run = "running"
    [] OTHER -> TRUE

\* What the bar says while nothing can be pressed.
Hint(p) == IF cmd = "sending" THEN "Sending" ELSE ""

Press(b) == b \in Shown("person")

Init ==
  /\ draft = "empty" /\ rows = "some" /\ dismissed = FALSE
  /\ cmd = "none" /\ run = "idle"

\* Typing changes the draft's last word; a new word reopens a dismissed
\* menu, and whether it matches any row is the catalog's business.
Type ==
  /\ Press("type")
  /\ draft' \in Drafts /\ rows' \in {"some", "none"}
  /\ dismissed' = FALSE
  /\ UNCHANGED <<cmd, run>>

\* A pick replaces the word with the row's name and a space, so the draft
\* ends in plain text and the menu closes.
Pick ==
  /\ Press("pick")
  /\ draft' = "text" /\ dismissed' = FALSE
  /\ UNCHANGED <<rows, cmd, run>>

\* Escape closes the menu and leaves the word as typed.
Dismiss ==
  /\ Press("dismiss")
  /\ dismissed' = TRUE
  /\ UNCHANGED <<draft, rows, cmd, run>>

\* Send hands the draft to the caller, which holds it until it settles.
Send == Press("send") /\ cmd' = "sending" /\ UNCHANGED <<draft, rows, dismissed, run>>

\* The caller settles the send: accepted clears the draft and starts a
\* reply, or steers the running one; rejected keeps the draft for an edit.
SendEnds ==
  /\ cmd = "sending" /\ cmd' = "none"
  /\ \/ draft' = "empty" /\ dismissed' = FALSE
        /\ run' = (IF run = "idle" THEN "running" ELSE run)
     \/ UNCHANGED <<draft, dismissed, run>>
  /\ UNCHANGED rows

Stop == Press("stop") /\ run' = "stopping" /\ UNCHANGED <<draft, rows, dismissed, cmd>>

\* The reply ends on its own or after Stop; a Stop that did not take
\* leaves it running.
Work ==
  /\ run # "idle"
  /\ \/ run' = "idle"
     \/ run = "stopping" /\ run' = "running"
  /\ UNCHANGED <<draft, rows, dismissed, cmd>>

Next == Type \/ Pick \/ Dismiss \/ Send \/ SendEnds \/ Stop \/ Work

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

TypeOK ==
  /\ draft \in Drafts /\ rows \in {"some", "none"} /\ dismissed \in BOOLEAN
  /\ cmd \in {"none", "sending"}
  /\ run \in {"idle", "running", "stopping"}

\* A menu shows only for the word that asks for it, never after the word
\* is gone.
MenuOnlyOnItsWord == Menu # "none" => Menu = WordMenu
\* Nothing in the field changes while its send is in flight.
LockedWhileSending == cmd = "sending" => Shown("person") \cap {"type", "pick", "send"} = {}
\* Stop shows only on a running reply that is not already stopping.
StopOnlyWhileRunning == "stop" \in Shown("person") => run = "running"
\* Escape always closes an open menu.
MenuDismissable == Menu # "none" => "dismiss" \in Shown("person")
====

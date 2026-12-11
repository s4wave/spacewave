---- MODULE ShortcutsEditor ----
\* The keyboard shortcuts tab, followed through one command's row. A person's
\* keys live in two stores they own: their account's keymap, which follows
\* them to every device, and this device's keymap, which wins here. The screen
\* never asks which store first: an edit goes to the account when it accepts
\* writes and to the device otherwise, and "Only on this device" moves the
\* next edit to the device.
\*
\* The device write is local and cannot fail. The account write is a compare
\* and swap on the account's keymap: it is pending, then lands or fails, and
\* the row keeps its old keys until it lands.
\*
\* One other command already answers to the contested key in the same place.
\* Recording that key asks who gets it. Two commands that tie on a key both
\* stay listed, and pressing the key shows a chooser instead of running
\* neither.
CONSTANT Who  \* "member": signed in, the account keymap accepts writes.
              \* "cloud": signed in, the account keymap is read-only here.
              \* "guest": no session; only this device's keymap exists.

People == {Who}
Writable == Who = "member"
SignedIn == Who \in {"member", "cloud"}

Buttons == {"change", "remove", "reset", "resetAll", "deviceOnly", "cancel",
            "take", "keepBoth", "tryAnother", "retry", "saveOnDevice",
            "discard"}
Edits == {"set", "take", "both", "remove", "reset", "resetAll"}

VARIABLES
  mode,       \* "list", "recording" or "conflict" for this row
  src,        \* where the row's keys come from: "default", "account", "device"
  has,        \* whether the row has any key at all
  contested,  \* who answers the contested key: "other", "mine" or "both"
  deviceOnly, \* the next edit goes to this device's keymap
  write,      \* the account write: "idle", "pending" or "failed"
  attempt     \* the edit the account write carries, "none" when idle
vars == <<mode, src, has, contested, deviceOnly, write, attempt>>

\* Target is the store the next edit writes.
Target == IF Writable /\ ~deviceOnly THEN "account" ELSE "device"

\* CanReset holds when a store this person can write holds the row's keys.
CanReset == src = "device" \/ (src = "account" /\ Writable)

Shown(p) ==
  IF write = "pending" THEN {}
  ELSE IF write = "failed" THEN {"retry", "saveOnDevice", "discard"}
  ELSE CASE mode = "recording" -> {"cancel"}
         [] mode = "conflict" -> {"take", "keepBoth", "tryAnother", "cancel"}
         [] OTHER ->
              {"change"}
              \cup (IF has THEN {"remove"} ELSE {})
              \cup (IF CanReset THEN {"reset", "resetAll"} ELSE {})
              \cup (IF Writable THEN {"deviceOnly"} ELSE {})

\* The stores' own rule: the device keymap takes every write, and the account
\* keymap takes writes only from a session it is writable in.
Allowed(p, b) ==
  CASE b \in {"change", "remove", "take", "keepBoth"} ->
         Target = "device" \/ Writable
    [] b \in {"reset", "resetAll"} -> CanReset
    [] b \in {"retry", "deviceOnly"} -> Writable
    [] OTHER -> TRUE

\* What the row says to a person with nothing to press.
Hint(p) == IF write = "pending" THEN "Saving to your account" ELSE ""

Init ==
  /\ mode = "list" /\ has = TRUE /\ contested = "other"
  /\ src \in (IF SignedIn THEN {"default", "account"} ELSE {"default"})
  /\ deviceOnly = FALSE /\ write = "idle" /\ attempt = "none"

\* Apply is what an edit does to the row once its store has it.
Apply(e, store) ==
  CASE e = "set" -> src' = store /\ has' = TRUE /\ UNCHANGED contested
    [] e = "take" -> src' = store /\ has' = TRUE /\ contested' = "mine"
    [] e = "both" -> src' = store /\ has' = TRUE /\ contested' = "both"
    [] e = "remove" -> src' = store /\ has' = FALSE /\ contested' = "other"
    [] OTHER -> src' = "default" /\ has' = TRUE /\ contested' = "other"

\* Save sends an edit to its store. A device edit lands at once.
Save(e) ==
  /\ mode' = "list" /\ UNCHANGED deviceOnly
  /\ IF Target = "account" \/ (e \in {"reset", "resetAll"} /\ src = "account")
     THEN write' = "pending" /\ attempt' = e /\ UNCHANGED <<src, has, contested>>
     ELSE Apply(e, "device") /\ UNCHANGED <<write, attempt>>

Press(b) ==
  /\ b \in Shown(Who)
  /\ CASE b = "change" ->
            mode' = "recording"
            /\ UNCHANGED <<src, has, contested, deviceOnly, write, attempt>>
       [] b = "tryAnother" ->
            mode' = "recording"
            /\ UNCHANGED <<src, has, contested, deviceOnly, write, attempt>>
       [] b = "cancel" ->
            mode' = "list"
            /\ UNCHANGED <<src, has, contested, deviceOnly, write, attempt>>
       [] b = "deviceOnly" ->
            deviceOnly' = ~deviceOnly
            /\ UNCHANGED <<mode, src, has, contested, write, attempt>>
       [] b = "take" -> Save("take")
       [] b = "keepBoth" -> Save("both")
       [] b = "remove" -> Save("remove")
       [] b = "reset" -> Save("reset")
       [] b = "resetAll" -> Save("resetAll")
       [] b = "retry" ->
            write' = "pending"
            /\ UNCHANGED <<mode, src, has, contested, deviceOnly, attempt>>
       [] b = "saveOnDevice" ->
            Apply(attempt, "device") /\ write' = "idle" /\ attempt' = "none"
            /\ UNCHANGED <<mode, deviceOnly>>
       [] OTHER -> \* discard
            write' = "idle" /\ attempt' = "none"
            /\ UNCHANGED <<mode, src, has, contested, deviceOnly>>

\* The person presses a key nobody else answers to.
RecordFree == mode = "recording" /\ write = "idle" /\ Save("set")
\* The person presses the contested key.
RecordTaken ==
  /\ mode = "recording" /\ write = "idle" /\ mode' = "conflict"
  /\ UNCHANGED <<src, has, contested, deviceOnly, write, attempt>>

\* The account takes the write, or refuses it: offline, or changed elsewhere.
WriteLands ==
  /\ write = "pending" /\ Apply(attempt, "account")
  /\ write' = "idle" /\ attempt' = "none" /\ UNCHANGED <<mode, deviceOnly>>
WriteFails ==
  /\ write = "pending" /\ write' = "failed"
  /\ UNCHANGED <<mode, src, has, contested, deviceOnly, attempt>>

\* Another device changes the account keymap while the tab is open. A device
\* exception here keeps winning, so the row moves only when the account or the
\* default held its keys.
ChangedElsewhere ==
  /\ SignedIn /\ src # "device"
  /\ \E s \in {"default", "account"}, h \in BOOLEAN :
       /\ <<s, h>> # <<src, has>> /\ (s = "default" => h)
       /\ src' = s /\ has' = h
  /\ contested' = "other"
  /\ UNCHANGED <<mode, deviceOnly, write, attempt>>

Next ==
  \/ \E b \in Buttons : Press(b)
  \/ RecordFree \/ RecordTaken \/ WriteLands \/ WriteFails \/ ChangedElsewhere

S == INSTANCE Surface WITH Actions <- Buttons, Next <- Hint
EveryShownActionWorks == S!EveryShownActionWorks
NobodyIsStuck == S!NobodyIsStuck

\* Only a person whose account accepts writes ever waits on one.
OnlyWritableAccountsWait == write # "idle" => Writable
\* An account write always carries the edit it would apply.
WriteCarriesItsEdit == (write = "idle") <=> (attempt = "none")
\* A row that says its keys are the default has keys.
DefaultHasKeys == src = "default" => has
\* A row with no key answers no key.
NoKeyNoClaim == ~has => contested = "other"
\* A recording or a conflict question can always be left.
RecorderCanBeLeft ==
  (mode # "list" /\ write = "idle") => "cancel" \in Shown(Who)
====

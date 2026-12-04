--------------------------- MODULE PluginStatus ---------------------------
EXTENDS Naturals

\* One RPC watches one loader value. The loader can remove it and start its
\* successor while a status frame is blocked. At most that in-flight frame
\* can still be sent; releasing the reference does not wait for that write.
CONSTANT AdoptReplacement
VARIABLES live, selected, held, pending, sent, phase
vars == <<live, selected, held, pending, sent, phase>>

Init == /\ live = 1
        /\ selected = 0
        /\ held = FALSE
        /\ pending = 0
        /\ sent = 0
        /\ phase = "waiting"

Select == /\ phase = "waiting"
          /\ live # 0
          /\ selected' = live
          /\ held' = TRUE
          /\ phase' = "running"
          /\ UNCHANGED <<live, pending, sent>>

Read == /\ phase = "running"
        /\ pending = 0
        /\ pending' = selected
        /\ UNCHANGED <<live, selected, held, sent, phase>>

Send == /\ pending # 0
        /\ sent' = pending
        /\ pending' = 0
        /\ UNCHANGED <<live, selected, held, phase>>

Remove == /\ live = 1
          /\ live' = 2
          /\ phase' = IF phase = "running" /\ ~AdoptReplacement
                      THEN "fenced" ELSE phase
          /\ UNCHANGED <<selected, held, pending, sent>>

Adopt == /\ AdoptReplacement
         /\ phase = "running"
         /\ live # selected
         /\ pending = 0
         /\ pending' = live
         /\ UNCHANGED <<live, selected, held, sent, phase>>

Cancel == /\ phase \in {"waiting", "running"}
          /\ phase' = "fenced"
          /\ UNCHANGED <<live, selected, held, pending, sent>>

Release == /\ phase = "fenced"
           /\ held
           /\ held' = FALSE
           /\ UNCHANGED <<live, selected, pending, sent, phase>>

Finish == /\ phase = "fenced"
          /\ ~held
          /\ pending = 0
          /\ phase' = "done"
          /\ UNCHANGED <<live, selected, held, pending, sent>>

Next == Select \/ Read \/ Send \/ Remove \/ Adopt \/ Cancel \/ Release \/ Finish
Spec == Init /\ [][Next]_vars /\ WF_vars(Release)

OwnStatus == /\ pending \in {0, selected}
             /\ sent \in {0, selected}
ReleaseDoesNotWaitForSend == (phase = "fenced") ~> ~held
=============================================================================

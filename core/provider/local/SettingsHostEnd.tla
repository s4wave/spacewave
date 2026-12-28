---------------------------- MODULE SettingsHostEnd ----------------------------
EXTENDS Naturals
CONSTANT MaxMounts
VARIABLES placed, mount, live, failed, seen, watching, enabled, queued, uploaded, removed
vars == <<placed, mount, live, failed, seen, watching, enabled, queued, uploaded, removed>>

(* A block store follows its placement in the account settings while the
   settings' own mount can end under it: on a restart, a retry, or the account's
   stop. An ended mount shows an empty state for good. A mount can also fail before
   it serves any state, and the account then retries it. The account's transport
   follows its sessions with the same watch, and stops for good when the watch
   ends. The store keeps a queue of
   written blocks that its backend lacks, and drops the queue when the settings
   take its placement away, since its disk then holds every block for good.

   placed    the settings place the store on its backend
   mount     number of the newest settings mount, which is live, failed or ended
   failed    the newest mount failed, and its result is an error
   seen      number of the mount the store watches
   watching  the watch runs
   enabled   the store queues and uploads its writes
   queued    a written block waits for its upload
   uploaded  the backend holds the block
   removed   the settings took the placement away while the block waited *)
Init == /\ placed = TRUE /\ mount = 1 /\ live = TRUE /\ failed = FALSE /\ seen = 1
        /\ watching = TRUE
        /\ enabled = TRUE /\ queued = TRUE /\ uploaded = FALSE /\ removed = FALSE

(* The settings change through a live mount, as an operation of the account. *)
Unplace == /\ live /\ placed
           /\ placed' = FALSE
           /\ removed' = ~uploaded
           /\ UNCHANGED <<mount, live, failed, seen, watching, enabled, queued, uploaded>>

EndMount == /\ live
            /\ live' = FALSE
            /\ UNCHANGED <<placed, mount, failed, seen, watching, enabled, queued, uploaded, removed>>

StartMount == /\ ~live /\ mount < MaxMounts
              /\ mount' = mount + 1 /\ live' = TRUE /\ failed' = FALSE
              /\ UNCHANGED <<placed, seen, watching, enabled, queued, uploaded, removed>>

(* A mount that fails serves no state. The last one of the bound succeeds. *)
FailMount == /\ ~live /\ mount + 1 < MaxMounts
             /\ mount' = mount + 1 /\ failed' = TRUE
             /\ UNCHANGED <<placed, live, seen, watching, enabled, queued, uploaded, removed>>

(* The store applies what its watch shows. The mount it watches is live only
   while it is the newest and has not ended. *)
Watching == watching /\ seen = mount /\ live
Apply(p) == /\ enabled # p
            /\ enabled' = p
            /\ queued' = (queued /\ p)
            /\ UNCHANGED <<placed, mount, live, failed, seen, watching, uploaded, removed>>
ReadLive == Watching /\ Apply(placed)
ReadEnded == FALSE

(* A watch whose mount ended waits for the next one, past those that fail. *)
Follow == /\ watching /\ live /\ seen < mount
          /\ seen' = mount
          /\ UNCHANGED <<placed, mount, live, failed, watching, enabled, queued, uploaded, removed>>
MeetFailure == FALSE

Upload == /\ enabled /\ queued
          /\ queued' = FALSE /\ uploaded' = TRUE
          /\ UNCHANGED <<placed, mount, live, failed, seen, watching, enabled, removed>>

Next == \/ Unplace \/ EndMount \/ StartMount \/ FailMount
        \/ ReadLive \/ ReadEnded \/ Follow \/ MeetFailure \/ Upload
Spec == Init /\ [][Next]_vars
        /\ WF_vars(ReadLive) /\ WF_vars(Follow) /\ WF_vars(StartMount)

(* The queue forgets a block only once the backend holds it, or once the
   settings really took the placement away. *)
QueueKeepsBlock == queued \/ uploaded \/ removed
(* No failed mount ends the watch, and the transport with it. *)
WatchRuns == watching
(* The store still learns of a change made through a later mount. *)
FollowsSettings == [](~placed /\ live /\ mount = MaxMounts => <>(~enabled \/ ~live))
=============================================================================

---------------------------- MODULE SettingsHostEnd ----------------------------
EXTENDS Naturals
CONSTANT MaxMounts
VARIABLES placed, mount, live, seen, enabled, queued, uploaded, removed
vars == <<placed, mount, live, seen, enabled, queued, uploaded, removed>>

(* A block store follows its placement in the account settings while the
   settings' own mount can end under it: on a restart, a retry, or the account's
   stop. An ended mount shows an empty state for good. The store keeps a queue of
   written blocks that its backend lacks, and drops the queue when the settings
   take its placement away, since its disk then holds every block for good.

   placed    the settings place the store on its backend
   mount     number of the newest settings mount, which is live or has ended
   seen      number of the mount the store watches
   enabled   the store queues and uploads its writes
   queued    a written block waits for its upload
   uploaded  the backend holds the block
   removed   the settings took the placement away while the block waited *)
Init == /\ placed = TRUE /\ mount = 1 /\ live = TRUE /\ seen = 1
        /\ enabled = TRUE /\ queued = TRUE /\ uploaded = FALSE /\ removed = FALSE

(* The settings change through a live mount, as an operation of the account. *)
Unplace == /\ live /\ placed
           /\ placed' = FALSE
           /\ removed' = ~uploaded
           /\ UNCHANGED <<mount, live, seen, enabled, queued, uploaded>>

EndMount == /\ live
            /\ live' = FALSE
            /\ UNCHANGED <<placed, mount, seen, enabled, queued, uploaded, removed>>

StartMount == /\ ~live /\ mount < MaxMounts
              /\ mount' = mount + 1 /\ live' = TRUE
              /\ UNCHANGED <<placed, seen, enabled, queued, uploaded, removed>>

(* The store applies what its watch shows. The mount it watches is live only
   while it is the newest and has not ended. *)
Watching == seen = mount /\ live
Apply(p) == /\ enabled # p
            /\ enabled' = p
            /\ queued' = (queued /\ p)
            /\ UNCHANGED <<placed, mount, live, seen, uploaded, removed>>
ReadLive == Watching /\ Apply(placed)
ReadEnded == FALSE

(* A watch whose mount ended waits for the next one. *)
Follow == /\ live /\ seen < mount
          /\ seen' = mount
          /\ UNCHANGED <<placed, mount, live, enabled, queued, uploaded, removed>>

Upload == /\ enabled /\ queued
          /\ queued' = FALSE /\ uploaded' = TRUE
          /\ UNCHANGED <<placed, mount, live, seen, enabled, removed>>

Next == Unplace \/ EndMount \/ StartMount \/ ReadLive \/ ReadEnded \/ Follow \/ Upload
Spec == Init /\ [][Next]_vars
        /\ WF_vars(ReadLive) /\ WF_vars(Follow) /\ WF_vars(StartMount)

(* The queue forgets a block only once the backend holds it, or once the
   settings really took the placement away. *)
QueueKeepsBlock == queued \/ uploaded \/ removed
(* The store still learns of a change made through a later mount. *)
FollowsSettings == [](~placed /\ live /\ mount = MaxMounts => <>(~enabled \/ ~live))
=============================================================================

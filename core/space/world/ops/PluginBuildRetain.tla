--------------------------- MODULE PluginBuildRetain ---------------------------
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS Retain, Enabled, MaxBroken, RemoteWriter, MaxUnlinks

(* Models which plugin builds a Space keeps when it sets a build retain count
   (SpaceSettings.plugin_build_retain), for one plugin on one platform and
   build type. Platforms and build types are independent groups in the code
   (SupersededManifests), so one group shows every interleaving.

   A build is linked while the plugin host object has a manifest edge to it.
   World GC frees an unlinked build's blocks later. A running worker reads its
   build lazily from the Space bucket and holds no GC root
   (bldr/plugin/host/scheduler/execute-plugin.go), so a running build that is
   unlinked and freed can no longer serve reads.

   Writers and readers, found from source:
   - Deploy: DeployManifests (core/resource/space/deploy.go) links the build,
     repins it when the plugin is pinned (InstallSpacePlugin), then prunes in
     the same transaction when the Space sets a retain count.
   - LocalPinRead/LocalPinWrite: spacewave plugin rollback reads the pins in a
     read transaction, then calls AddSpacePlugin, which runs InstallSpacePlugin
     in its own write transaction (core/resource/space/settings.go). The same
     shape covers --manifest-key and any AddSpacePlugin caller on this device.
     A write built on an earlier admission of this device is refused if that
     admission did not apply (core/space/world/last-write.go), so this
     device's writes apply in order on the state they read.
   - PruneCli: spacewave plugin prune --apply runs rounds, each planning and
     unlinking in one write transaction (PrunePluginBuildRounds), at the
     Space's own count: it refuses --keep, so it unlinks nothing in a Space
     that sets no count.
   - RemotePin*/RemotePrune* (RemoteWriter): another member's device writes
     settings or prunes from a snapshot that replay applies after later local
     writes. Replay applies a settings write verbatim (SetSpaceSettingsOp) and
     a prune as the edge and object deletes its author recorded.
   - SchedRead/SchedStart: this device's scheduler selects from one World
     snapshot, then starts the build. A pinned plugin runs its first usable
     pin and no other build: lookupPinned (core/plugin/space/plugin-loads.go)
     skips a pin whose build is gone. An unpinned plugin runs its newest
     usable build. This device approves the builds it deploys
     (approveDeployedRoots), so every build is admitted here.
   - GC: World GC frees the blocks of an unlinked build.
   Every prune, a deploy's, a CLI round or another member's, unlinks at most
   MaxPluginBuildUnlinks (MaxUnlinks) builds per transaction, taken in object
   key order, and leaves the rest linked for a later prune.
   Left out:
   - Other devices' schedulers: approval is device-local, so a device that has
     not approved the newer Retain builds runs an older one the prune removes.
     That is why the retain count is a per-Space opt-in.
   - UnlinkMissingStartupManifests unlinks only builds whose blocks are
     already gone. It can leave a dangling pin as RemotePrune does, which
     InstallProceeds covers.
   - Forge retainBuild, StoreManifest, bundles and imports add builds and pins
     without pruning: a Deploy that unlinks less keeps a superset.
   - Catalog followers in other Spaces select the newest build, which
     NewestKept protects. A catalog pin of a specific key is invisible here.

   Abstraction and bounds:
   - Rev lists the builds in deploy order. checkManifestSetSupersedes refuses
     a revision below one the Space holds, so revisions never decrease. It
     also refuses a second build at a held revision, but Forge builds, imports
     and StoreManifest link builds without that check, so builds 2 and 3
     share revision 2 and the model covers ties.
   - A deploy may be broken on this device (startup fails). MaxBroken bounds
     how many: the prune keeps a working build only while fewer than Retain of
     the newest revisions are broken.
   - Object keys are content hashes, so key order is unrelated to revision and
     a capped prune may unlink any MaxUnlinks of the superseded builds.
     MaxUnlinks = 1 stops every prune of two or more superseded builds at the
     cap. *)

Rev == <<1, 2, 2, 3, 4>>
Builds == 1..Len(Rev)

VARIABLES next, linked, freed, pins, broken, sel, running, lpin, rpin,
          rprune, rplan
vars == <<next, linked, freed, pins, broken, sel, running, lpin, rpin,
          rprune, rplan>>

Deployed == 1..(next - 1)
Range(s) == {s[i] : i \in 1..Len(s)}
RevsOf(L) == {Rev[b] : b \in L}

\* KeptRevs(L) are the newest Retain distinct revisions among the builds L.
KeptRevs(L) == {r \in RevsOf(L) : Cardinality({x \in RevsOf(L) : x > r}) < Retain}

\* Superseded(L, P) is SupersededManifests: the builds outside the newest
\* Retain revisions that no pin P protects.
Superseded(L, P) == {b \in L : Rev[b] \notin KeptRevs(L) /\ b \notin P}

\* Capped(S) are the sets one prune may unlink from the superseded builds S:
\* MaxUnlinks of them, or all of them when fewer remain.
Capped(S) ==
  {U \in SUBSET S :
     Cardinality(U) = IF Cardinality(S) < MaxUnlinks THEN Cardinality(S) ELSE MaxUnlinks}

\* Pruned(L, P) are the sets of builds one prune may unlink: a capped part of
\* the superseded builds when the Space sets a retain count, and none when it
\* keeps every build.
Pruned(L, P) == IF Enabled THEN Capped(Superseded(L, P)) ELSE {{}}

\* InstallProceeds(p, L) is whether InstallSpacePlugin can proceed with the
\* earlier pins p while L is linked. It drops an earlier pin whose build is
\* gone instead of failing.
InstallProceeds(p, L) == TRUE

\* Repin(b, p, L) is InstallSpacePlugin: b first, then the first earlier pin
\* that is not b and is still linked. One platform keeps one predecessor.
Repin(b, p, L) ==
  LET rest == SelectSeq(p, LAMBDA x : x # b /\ x \in L)
  IN IF rest = <<>> THEN <<b>> ELSE <<b, Head(rest)>>

Usable == linked \ broken
Newest(S) == {b \in S : \A c \in S : Rev[c] <= Rev[b]}
FirstPin(p, S) ==
  LET q == SelectSeq(p, LAMBDA x : x \in S)
  IN IF q = <<>> THEN {} ELSE {Head(q)}
Selection == IF pins # <<>> THEN FirstPin(pins, Usable) ELSE Newest(Usable)

Init == /\ next = 1
        /\ linked = {}
        /\ freed = {}
        /\ pins = <<>>
        /\ broken = {}
        /\ sel = 0
        /\ running = 0
        /\ lpin = 0
        /\ rpin = <<>>
        /\ rprune = FALSE
        /\ rplan = {}

\* DeployManifests: link the build, repin a pinned plugin, then prune with the
\* pins the repin left, all in one transaction.
Deploy ==
  /\ next <= Len(Rev)
  /\ LET b == next
         L == linked \cup {b}
         P == IF pins = <<>> THEN pins ELSE Repin(b, pins, L)
     IN /\ pins = <<>> \/ InstallProceeds(pins, L)
        /\ \E S \in Pruned(L, Range(P)) : linked' = L \ S
        /\ pins' = P
        /\ next' = next + 1
        /\ \E isBroken \in BOOLEAN :
             broken' = IF isBroken /\ Cardinality(broken) < MaxBroken
                         THEN broken \cup {b} ELSE broken
  /\ UNCHANGED <<freed, sel, running, lpin, rpin, rprune, rplan>>

\* One round of spacewave plugin prune --apply: plan and unlink in one
\* transaction.
PruneCli ==
  /\ \E S \in Pruned(linked, Range(pins)) : linked' = linked \ S
  /\ UNCHANGED <<next, freed, pins, broken, sel, running, lpin, rpin, rprune, rplan>>

\* plugin rollback reads the pins (or takes --manifest-key) in a read
\* transaction.
LocalPinRead ==
  /\ lpin = 0
  /\ \E t \in linked : lpin' = t
  /\ UNCHANGED <<next, linked, freed, pins, broken, sel, running, rpin, rprune, rplan>>

\* AddSpacePlugin: InstallSpacePlugin resolves the new pin in its own write
\* transaction and fails when its build is gone.
LocalPinWrite ==
  /\ lpin # 0
  /\ pins' = IF lpin \in linked /\ InstallProceeds(pins, linked)
               THEN Repin(lpin, pins, linked) ELSE pins
  /\ lpin' = 0
  /\ UNCHANGED <<next, linked, freed, broken, sel, running, rpin, rprune, rplan>>

\* Another member computes new settings from its snapshot.
RemotePinRead ==
  /\ RemoteWriter
  /\ rpin = <<>>
  /\ \E t \in linked : rpin' = Repin(t, pins, linked)
  /\ UNCHANGED <<next, linked, freed, pins, broken, sel, running, lpin, rprune, rplan>>

\* Replay writes that member's settings verbatim.
RemotePinWrite ==
  /\ rpin # <<>>
  /\ pins' = rpin
  /\ rpin' = <<>>
  /\ UNCHANGED <<next, linked, freed, broken, sel, running, lpin, rprune, rplan>>

\* Another member plans a prune from its snapshot.
RemotePruneRead ==
  /\ RemoteWriter
  /\ ~rprune
  /\ rprune' = TRUE
  /\ \E S \in Pruned(linked, Range(pins)) : rplan' = S
  /\ UNCHANGED <<next, linked, freed, pins, broken, sel, running, lpin, rpin>>

\* Replay applies that member's recorded edge and object deletes.
RemotePruneWrite ==
  /\ rprune
  /\ linked' = linked \ rplan
  /\ rprune' = FALSE
  /\ rplan' = {}
  /\ UNCHANGED <<next, freed, pins, broken, sel, running, lpin, rpin>>

\* The scheduler selects from one World snapshot.
SchedRead ==
  /\ sel = 0
  /\ \E b \in Selection : sel' = b
  /\ UNCHANGED <<next, linked, freed, pins, broken, running, lpin, rpin, rprune, rplan>>

\* The scheduler starts the selected build. A build whose blocks are gone
\* fails to start and the running build stays.
SchedStart ==
  /\ sel # 0
  /\ running' = IF sel \in freed THEN running ELSE sel
  /\ sel' = 0
  /\ UNCHANGED <<next, linked, freed, pins, broken, lpin, rpin, rprune, rplan>>

\* World GC frees an unlinked build's blocks.
GC ==
  /\ \E b \in Deployed \ (linked \cup freed) : freed' = freed \cup {b}
  /\ UNCHANGED <<next, linked, pins, broken, sel, running, lpin, rpin, rprune, rplan>>

\* Every deploy ran and no reader or writer is mid-step.
Done ==
  /\ next > Len(Rev)
  /\ lpin = 0
  /\ rpin = <<>>
  /\ ~rprune
  /\ sel = 0
  /\ UNCHANGED vars

Next == \/ Deploy
        \/ PruneCli
        \/ LocalPinRead
        \/ LocalPinWrite
        \/ RemotePinRead
        \/ RemotePinWrite
        \/ RemotePruneRead
        \/ RemotePruneWrite
        \/ SchedRead
        \/ SchedStart
        \/ GC
        \/ Done

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ next \in 1..(Len(Rev) + 1)
  /\ linked \subseteq Builds
  /\ freed \subseteq Builds
  /\ broken \subseteq Builds
  /\ sel \in 0..Len(Rev)
  /\ running \in 0..Len(Rev)
  /\ lpin \in 0..Len(Rev)
  /\ Len(pins) <= 2 /\ Range(pins) \subseteq Builds
  /\ Len(rpin) <= 2 /\ Range(rpin) \subseteq Builds
  /\ rprune \in BOOLEAN
  /\ rplan \subseteq Builds

\* GC frees only unlinked builds.
NoFreedLinked == linked \cap freed = {}

\* A Space without a retain count keeps every build it was given.
DisabledKeepsAll == ~Enabled => linked = Deployed

\* Every build at one of the newest Retain revisions ever deployed stays
\* linked, so the scheduler's choice and its fallback stay readable.
NewestKept == \A b \in Deployed : Rev[b] \in KeptRevs(Deployed) => b \in linked

\* With only this device writing, every pin names a linked build, so rollback
\* and the pinned selection always resolve.
PinsLinked == Range(pins) \subseteq linked

\* A pin to a build that is gone never stops the next deploy.
DeployNotWedged == next <= Len(Rev) => ENABLED Deploy

\* When the running build's blocks are freed, a usable build is linked for the
\* scheduler to move to.
RunningUsable == running \in freed => Usable # {}

=============================================================================

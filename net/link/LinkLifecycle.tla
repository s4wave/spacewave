--------------------------- MODULE LinkLifecycle ---------------------------
\* Lifecycle of the links between one local peer and one reachable remote peer
\* through the EstablishLinkWithPeer directive (establish-link.go), the
\* transport controller that resolves and mounts links
\* (net/transport/controller), and the greedy hold-open controller
\* (hold-open/).
\*
\* holders counts external strong references to the directive: callers of
\* EstablishLinkWithPeer and the establish controller. inst is the directive
\* instance: "live" has a strong reference, "dying" runs the UnrefDisposeDur
\* timer, and "none" is disposed (or never created). A new strong reference
\* revives a dying instance; disposal runs the dispose callbacks, which close
\* a mounted link whose session is still registered.
\*
\* phys is the physical link the resolver's dialer owns: "dialing", "open"
\* (connected), or "closed". mountPending is HandleLinkEstablished not yet
\* applied by mountLink (it may run asynchronously under HoldLockMaybeAsync);
\* lossPending is HandleLinkLost not yet applied by removeLink. mounted is the
\* link's entry in the controller indexes; session is its dispose callback.
\* A flush (flushEstablishedLink) removes the entry, cancels the session,
\* ends unreferenced demand (CloseIfUnreferenced), restarts the dialer and
\* closes the link. The accept loop of a mounted link exits once the link is
\* closed and unregisters the entry if it is still current
\* (removeExitedLink). HandleLinkLost may run before mountLink registers the
\* link, so Lost can find no entry and the accept loop removes it later.
\*
\* vals is the link value the resolver emitted to the directive. With
\* HoldOpen the hold-open handler sets holding on the first value and adds a
\* non-weak reference asynchronously (rigid "pending" -> "held"), keeping it
\* only while holding; the last value removal or the disposal clears holding
\* and releases the reference asynchronously (rigid "dropping").
\*
\* The hold-open controller is itself a holder: with HoldOpen a link stays
\* open until its path closes, so the unheld-close property is checked in the
\* LinkLifecycle-noholdopen configuration. The peers are reachable, so a dial succeeds; RemoteCloses bounds path or
\* remote closures and MaxAcquire bounds re-acquisitions. Multiple
\* transports, link replacement under one UUID, stream dispatch, peer
\* authorization and dial backoff are omitted.
EXTENDS Naturals

CONSTANTS HoldOpen, MaxAcquire, RemoteCloses

VARIABLES holders, acquires, inst, phys, mountPending, lossPending, mounted,
          session, vals, holding, rigid, closes
vars == <<holders, acquires, inst, phys, mountPending, lossPending, mounted,
          session, vals, holding, rigid, closes>>

TypeOK == /\ holders \in 0..1 /\ acquires \in 0..MaxAcquire
          /\ inst \in {"none", "live", "dying"}
          /\ phys \in {"none", "dialing", "open", "closed"}
          /\ mountPending \in BOOLEAN /\ lossPending \in BOOLEAN
          /\ mounted \in BOOLEAN /\ session \in BOOLEAN
          /\ vals \in 0..1 /\ holding \in BOOLEAN
          /\ rigid \in {"none", "pending", "held", "dropping"}
          /\ closes \in 0..RemoteCloses

Init == /\ holders = 0 /\ acquires = 0 /\ inst = "none" /\ phys = "none"
        /\ mountPending = FALSE /\ lossPending = FALSE /\ mounted = FALSE
        /\ session = FALSE /\ vals = 0 /\ holding = FALSE /\ rigid = "none"
        /\ closes = RemoteCloses

\* The instance state once the strong references other than one being
\* removed are counted.
Unreferenced(h, r) == h = 0 /\ r \notin {"held", "dropping"}

\* A caller adds a strong reference: a new instance or a revived dying one.
Acquire == /\ holders = 0 /\ acquires < MaxAcquire
           /\ holders' = 1 /\ acquires' = acquires + 1 /\ inst' = "live"
           /\ UNCHANGED <<phys, mountPending, lossPending, mounted, session,
                          vals, holding, rigid, closes>>

\* The caller releases its reference; with no other strong reference the
\* unref dispose timer starts.
Release == /\ holders = 1 /\ holders' = 0
           /\ inst' = IF rigid = "held" THEN inst ELSE "dying"
           /\ UNCHANGED <<acquires, phys, mountPending, lossPending, mounted,
                          session, vals, holding, rigid, closes>>

\* The resolver dials while the instance exists and the peer has no entry.
Dial == /\ inst # "none" /\ phys = "none" /\ ~mounted /\ ~mountPending
        /\ phys' = "dialing"
        /\ UNCHANGED <<holders, acquires, inst, mountPending, lossPending,
                       mounted, session, vals, holding, rigid, closes>>

\* The peer is reachable: the dial connects and the transport reports it.
DialOk == /\ phys = "dialing" /\ inst # "none"
          /\ phys' = "open" /\ mountPending' = TRUE
          /\ UNCHANGED <<holders, acquires, inst, lossPending, mounted,
                         session, vals, holding, rigid, closes>>

\* Disposal cancels the resolver and its dial.
DialAbort == /\ phys = "dialing" /\ inst = "none" /\ phys' = "none"
             /\ UNCHANGED <<holders, acquires, inst, mountPending,
                            lossPending, mounted, session, vals, holding,
                            rigid, closes>>

\* mountLink registers the link. newEstablishedLink adds and releases its own
\* reference, so an unreferenced instance it creates starts dying at once.
Mount == /\ mountPending
         /\ mountPending' = FALSE /\ mounted' = TRUE /\ session' = TRUE
         /\ inst' = IF inst = "none" THEN "dying" ELSE inst
         /\ UNCHANGED <<holders, acquires, phys, lossPending, vals, holding,
                        rigid, closes>>

\* The resolver emits the mounted link; the hold-open handler starts holding.
EmitValue == /\ inst # "none" /\ mounted /\ vals = 0
             /\ vals' = 1
             /\ holding' = HoldOpen
             /\ rigid' = IF HoldOpen /\ rigid = "none" THEN "pending" ELSE rigid
             /\ UNCHANGED <<holders, acquires, inst, phys, mountPending,
                            lossPending, mounted, session, closes>>

\* The hold-open goroutine stores its reference only while still holding; a
\* disposed instance hands back a released reference.
RigidStore == /\ rigid = "pending"
              /\ IF holding /\ inst # "none"
                    THEN rigid' = "held" /\ inst' = "live"
                    ELSE rigid' = "none" /\ UNCHANGED inst
              /\ UNCHANGED <<holders, acquires, phys, mountPending,
                             lossPending, mounted, session, vals, holding,
                             closes>>

\* The released hold-open reference leaves an unreferenced instance dying.
RigidRelease == /\ rigid = "dropping" /\ rigid' = "none"
                /\ inst' = IF inst = "live" /\ holders = 0 THEN "dying" ELSE inst
                /\ UNCHANGED <<holders, acquires, phys, mountPending,
                               lossPending, mounted, session, vals, holding,
                               closes>>

\* The path or the remote peer closes the link, which reports it lost.
RemoteClose == /\ phys = "open" /\ closes > 0
               /\ closes' = closes - 1
               /\ phys' = "closed" /\ lossPending' = TRUE
               /\ UNCHANGED <<holders, acquires, inst, mountPending, mounted,
                              session, vals, holding, rigid>>

\* flushEstablishedLink with no other link to the peer. Removing the value
\* ends the hold; CloseIfUnreferenced disposes an unreferenced instance.
Flush == /\ mounted' = FALSE /\ session' = FALSE /\ vals' = 0
         /\ holding' = FALSE
         /\ rigid' = IF rigid = "held" THEN "dropping" ELSE rigid
         /\ inst' = IF Unreferenced(holders, rigid) THEN "none" ELSE inst
         /\ phys' = IF phys = "dialing" THEN phys ELSE "none"

\* HandleLinkLost reaches removeLink, which flushes a registered entry.
Lost == /\ lossPending /\ lossPending' = FALSE
        /\ IF mounted
              THEN Flush
              ELSE UNCHANGED <<mounted, session, vals, holding, rigid, inst, phys>>
        /\ UNCHANGED <<holders, acquires, mountPending, closes>>

\* The accept loop of a closed mounted link exits and unregisters its entry.
PumpExit == /\ mounted /\ phys = "closed" /\ ~lossPending
            /\ Flush
            /\ UNCHANGED <<holders, acquires, mountPending, lossPending, closes>>

\* The unref dispose timer fires: the instance is removed, the hold-open
\* handler releases, and the dispose callback closes a mounted link.
Expire == /\ inst = "dying"
          /\ inst' = "none" /\ vals' = 0 /\ holding' = FALSE
          /\ rigid' = IF rigid = "held" THEN "dropping" ELSE rigid
          /\ IF session /\ phys = "open"
                THEN phys' = "closed" /\ lossPending' = TRUE
                ELSE UNCHANGED <<phys, lossPending>>
          /\ UNCHANGED <<holders, acquires, mountPending, mounted, session,
                         closes>>

System == Dial \/ DialOk \/ DialAbort \/ Mount \/ EmitValue \/ RigidStore
          \/ RigidRelease \/ Lost \/ PumpExit \/ Expire
Next == Acquire \/ Release \/ RemoteClose \/ System

Spec == /\ Init /\ [][Next]_vars
        /\ WF_vars(Dial) /\ WF_vars(DialOk) /\ WF_vars(DialAbort)
        /\ WF_vars(Mount) /\ WF_vars(EmitValue) /\ WF_vars(RigidStore)
        /\ WF_vars(RigidRelease) /\ WF_vars(Lost) /\ WF_vars(PumpExit)
        /\ WF_vars(Expire)

\* A disposed instance carries no link value.
DisposedHasNoValue == inst = "none" => vals = 0

\* The hold-open reference is kept only while the handler holds.
RigidOnlyWhileHolding == rigid = "held" => holding /\ inst # "none"

\* A stored hold-open reference keeps the instance live.
RigidKeepsLive == rigid = "held" => inst = "live"

\* A live instance has a strong reference; without one it is dying.
LiveIsReferenced == inst = "live" => holders = 1 \/ rigid \in {"held", "dropping"}

\* A referenced instance is never disposed.
HeldIsLive == holders = 1 => inst = "live"

\* Two reachable peers link while anyone holds the directive.
HeldPeersLink ==
    holders = 1 ~> (holders = 0 \/ (mounted /\ phys = "open"))

\* With no hold-open controller, a link nobody holds closes.
UnheldLinkCloses ==
    (holders = 0 /\ phys = "open") ~> (holders = 1 \/ phys # "open")

=============================================================================

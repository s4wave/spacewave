---- MODULE ThemeLifecycle ----
\* Theme selection lifecycle across host and a bridged plugin viewer:
\* covers rapid repeated switches, out-of-order delivery during handshake,
\* last-writer-wins revision gating, invalid-patch rejection, and reconnects.

EXTENDS Naturals

VARIABLES hostRev, viewerPhase, viewerRev, pending, lastRejected

vars == <<hostRev, viewerPhase, viewerRev, pending, lastRejected>>

Revs == 1..3

TypeOK ==
    /\ hostRev \in Revs
    /\ viewerPhase \in {"connecting", "ready", "closed"}
    /\ viewerRev \in 0..3
    /\ pending \subseteq Revs
    /\ lastRejected \in BOOLEAN

Init ==
    /\ hostRev = 1
    /\ viewerPhase = "connecting"
    /\ viewerRev = 0
    /\ pending = {1}
    /\ lastRejected = FALSE

\* Host applies a valid theme change (up to rev 3) and queues it for the viewer.
SelectValidTheme ==
    /\ viewerPhase # "closed"
    /\ hostRev < 3
    /\ hostRev' = hostRev + 1
    /\ pending' = pending \union {hostRev + 1}
    /\ lastRejected' = FALSE
    /\ UNCHANGED <<viewerPhase, viewerRev>>

\* Invalid theme selection is rejected before touching host or viewer state.
RejectInvalidPatch ==
    /\ viewerPhase = "ready"
    /\ lastRejected = FALSE
    /\ lastRejected' = TRUE
    /\ UNCHANGED <<hostRev, viewerPhase, viewerRev, pending>>

\* Viewer receives any queued revision (possibly out of order) and applies it
\* only if newer than viewerRev (last-writer-wins). First delivery reveals pane.
DeliverUpdate ==
    /\ viewerPhase \in {"connecting", "ready"}
    /\ pending # {}
    /\ \E r \in pending:
        /\ pending' = pending \ {r}
        /\ viewerRev' = IF r > viewerRev THEN r ELSE viewerRev
        /\ viewerPhase' = "ready"
    /\ lastRejected' = FALSE
    /\ UNCHANGED hostRev

\* Viewer closes; queued updates are discarded.
CloseViewer ==
    /\ viewerPhase = "ready"
    /\ viewerPhase' = "closed"
    /\ pending' = {}
    /\ lastRejected' = FALSE
    /\ UNCHANGED <<hostRev, viewerRev>>

\* Viewer reconnects; host sends current snapshot before reveal.
ReconnectViewer ==
    /\ viewerPhase = "closed"
    /\ viewerPhase' = "connecting"
    /\ viewerRev' = 0
    /\ pending' = {hostRev}
    /\ lastRejected' = FALSE
    /\ UNCHANGED hostRev

Next ==
    \/ SelectValidTheme
    \/ RejectInvalidPatch
    \/ DeliverUpdate
    \/ CloseViewer
    \/ ReconnectViewer

\* Rules the reader agrees to:
NoUnstyledReveal ==
    viewerPhase = "ready" => viewerRev >= 1

ViewerNeverAheadOfHost ==
    viewerRev <= hostRev

SettledMatchesHost ==
    (viewerPhase = "ready" /\ pending = {}) => viewerRev = hostRev

====

--------------------------- MODULE FrontendSession ---------------------------
EXTENDS Naturals

(* Models the Bldr frontend development session protocol between the retained
   Vite compiler server and one browser page across snapshots, ordered updates,
   sequence gaps, 64-message backlogs (bounded to MaxBacklog=2), disconnects,
   in-place entrypoint list updates, and compiler session replacements.

   In Phase 11 (with session-free shared-package facades), a sequence gap,
   backlog overflow, reconnect, or new compiler session triggers an in-document
   graph resync (F3) that rebinds facades from the active session's shims and
   remounts bound views. Only a missing required export name reloads the
   document (F4). *)

CONSTANTS MaxSession, MaxSeq, MaxGraph, MaxEntrypoints, MaxBacklog

VARIABLES
  serverSession,
  serverSeq,
  serverGraph,
  serverEntrypoints,
  clientState,
  clientSession,
  clientSeq,
  clientGraph,
  clientEntrypoints,
  clientShimStale,
  streamOpen,
  backlog

vars == <<
  serverSession, serverSeq, serverGraph, serverEntrypoints,
  clientState, clientSession, clientSeq, clientGraph, clientEntrypoints,
  clientShimStale, streamOpen, backlog
>>

Init ==
  /\ serverSession = 1
  /\ serverSeq = 0
  /\ serverGraph = 0
  /\ serverEntrypoints = 1
  /\ clientState = "connecting"
  /\ clientSession = 0
  /\ clientSeq = 0
  /\ clientGraph = 0
  /\ clientEntrypoints = 0
  /\ clientShimStale = FALSE
  /\ streamOpen = FALSE
  /\ backlog = 0

(* Initial Watch snapshot on a fresh document or after reconnect. *)
Snapshot ==
  /\ clientState = "connecting"
  /\ IF clientSession = 0 THEN
       /\ clientSession' = serverSession
       /\ clientSeq' = serverSeq
       /\ clientGraph' = serverGraph
       /\ clientEntrypoints' = serverEntrypoints
       /\ clientShimStale' = FALSE
       /\ clientState' = "live"
       /\ streamOpen' = TRUE
       /\ backlog' = 0
     ELSE IF clientSession # serverSession THEN
       (* New compiler session resyncs facades and bound views in the same document. *)
       /\ clientState' = "resyncing"
       /\ streamOpen' = FALSE
       /\ backlog' = 0
       /\ UNCHANGED <<clientSession, clientSeq, clientGraph, clientEntrypoints, clientShimStale>>
     ELSE IF clientSeq = serverSeq THEN
       /\ clientEntrypoints' = serverEntrypoints
       /\ clientState' = "live"
       /\ streamOpen' = TRUE
       /\ backlog' = 0
       /\ UNCHANGED <<clientSession, clientSeq, clientGraph, clientShimStale>>
     ELSE
       (* Missed updates while disconnected trigger in-document graph resync. *)
       /\ clientState' = "resyncing"
       /\ streamOpen' = FALSE
       /\ backlog' = 0
       /\ UNCHANGED <<clientSession, clientSeq, clientGraph, clientEntrypoints, clientShimStale>>
  /\ UNCHANGED <<serverSession, serverSeq, serverGraph, serverEntrypoints>>

(* A source file edit advances serverSeq and serverGraph. *)
SourceEdit ==
  /\ serverSeq < MaxSeq
  /\ serverGraph < MaxGraph
  /\ serverSeq' = serverSeq + 1
  /\ serverGraph' = serverGraph + 1
  /\ clientShimStale' \in IF clientSession = serverSession THEN {clientShimStale, TRUE} ELSE {clientShimStale}
  /\ IF streamOpen /\ backlog < MaxBacklog THEN
       /\ backlog' = backlog + 1
       /\ UNCHANGED <<streamOpen, clientState>>
     ELSE IF streamOpen THEN
       (* Backlog exceeded: server drops stream, page resyncs in place. *)
       /\ streamOpen' = FALSE
       /\ backlog' = 0
       /\ clientState' = "resyncing"
     ELSE
       /\ UNCHANGED <<streamOpen, backlog, clientState>>
  /\ UNCHANGED <<serverSession, serverEntrypoints, clientSession, clientSeq, clientGraph, clientEntrypoints>>

(* Entrypoint list change in bldr.star applies in the same session without reload. *)
EntrypointUpdate ==
  /\ serverSeq < MaxSeq
  /\ serverEntrypoints < MaxEntrypoints
  /\ serverSeq' = serverSeq + 1
  /\ serverEntrypoints' = serverEntrypoints + 1
  /\ IF streamOpen /\ backlog < MaxBacklog THEN
       /\ backlog' = backlog + 1
       /\ UNCHANGED <<streamOpen, clientState>>
     ELSE IF streamOpen THEN
       /\ streamOpen' = FALSE
       /\ backlog' = 0
       /\ clientState' = "resyncing"
     ELSE
       /\ UNCHANGED <<streamOpen, backlog, clientState>>
  /\ UNCHANGED <<serverSession, serverGraph, clientSession, clientSeq, clientGraph, clientEntrypoints, clientShimStale>>

(* Ordered delivery of queued updates while live. *)
DeliverOrdered ==
  /\ clientState = "live"
  /\ streamOpen
  /\ backlog > 0
  /\ clientSession = serverSession
  /\ clientSeq < serverSeq
  /\ clientSeq' = serverSeq
  /\ clientGraph' = serverGraph
  /\ clientEntrypoints' = serverEntrypoints
  /\ backlog' = 0
  /\ UNCHANGED <<serverSession, serverSeq, serverGraph, serverEntrypoints, clientState, clientSession, clientShimStale, streamOpen>>

(* A sequence gap on a live stream triggers resync instead of document reload. *)
ObserveGap ==
  /\ clientState = "live"
  /\ streamOpen
  /\ backlog > 0
  /\ clientState' = "resyncing"
  /\ streamOpen' = FALSE
  /\ backlog' = 0
  /\ UNCHANGED <<serverSession, serverSeq, serverGraph, serverEntrypoints, clientSession, clientSeq, clientGraph, clientEntrypoints, clientShimStale>>

(* Network or devtool stream drop moves the client back to connecting. *)
Disconnect ==
  /\ clientState = "live"
  /\ streamOpen
  /\ streamOpen' = FALSE
  /\ backlog' = 0
  /\ clientState' = "connecting"
  /\ UNCHANGED <<serverSession, serverSeq, serverGraph, serverEntrypoints, clientSession, clientSeq, clientGraph, clientEntrypoints, clientShimStale>>

(* Graph resync rebinds facades from the active session's shims and re-imports
   bound views in the same document. Only a missing required export reloads. *)
Resync ==
  /\ clientState = "resyncing"
  /\ IF clientShimStale THEN
       /\ clientState' = "reloading"
       /\ UNCHANGED <<clientSession, clientSeq, clientGraph, clientEntrypoints, clientShimStale, streamOpen, backlog>>
     ELSE
       /\ clientSession' = serverSession
       /\ clientSeq' = serverSeq
       /\ clientGraph' = serverGraph
       /\ clientEntrypoints' = serverEntrypoints
       /\ clientState' = "live"
       /\ streamOpen' = TRUE
       /\ backlog' = 0
       /\ UNCHANGED <<clientShimStale>>
  /\ UNCHANGED <<serverSession, serverSeq, serverGraph, serverEntrypoints>>

(* Vite config edit or compiler crash replaces the session with a new session ID. *)
SessionReplace ==
  /\ serverSession < MaxSession
  /\ serverSession' = serverSession + 1
  /\ serverSeq' = 0
  /\ streamOpen' = FALSE
  /\ backlog' = 0
  /\ clientState' = IF clientState = "live" THEN "connecting" ELSE clientState
  /\ UNCHANGED <<serverGraph, serverEntrypoints, clientSession, clientSeq, clientGraph, clientEntrypoints, clientShimStale>>

(* Document reload resets the browser realm and attaches to the current session. *)
ReloadDocument ==
  /\ clientState = "reloading"
  /\ clientSession' = serverSession
  /\ clientSeq' = serverSeq
  /\ clientGraph' = serverGraph
  /\ clientEntrypoints' = serverEntrypoints
  /\ clientShimStale' = FALSE
  /\ clientState' = "live"
  /\ streamOpen' = TRUE
  /\ backlog' = 0
  /\ UNCHANGED <<serverSession, serverSeq, serverGraph, serverEntrypoints>>

(* Idle allows a converged system to remain stable once edits stop. *)
Idle ==
  /\ clientState = "live"
  /\ streamOpen
  /\ backlog = 0
  /\ clientSession = serverSession
  /\ clientSeq = serverSeq
  /\ UNCHANGED vars

Next ==
  \/ Snapshot
  \/ SourceEdit
  \/ EntrypointUpdate
  \/ DeliverOrdered
  \/ ObserveGap
  \/ Disconnect
  \/ Resync
  \/ SessionReplace
  \/ ReloadDocument
  \/ Idle

Spec ==
  Init /\ [][Next]_vars
    /\ WF_vars(Snapshot)
    /\ WF_vars(DeliverOrdered)
    /\ WF_vars(Resync)
    /\ WF_vars(ReloadDocument)

TypeOK ==
  /\ serverSession \in 1..MaxSession
  /\ serverSeq \in 0..MaxSeq
  /\ serverGraph \in 0..MaxGraph
  /\ serverEntrypoints \in 1..MaxEntrypoints
  /\ clientState \in {"connecting", "live", "resyncing", "reloading"}
  /\ clientSession \in 0..MaxSession
  /\ clientSeq \in 0..MaxSeq
  /\ clientGraph \in 0..MaxGraph
  /\ clientEntrypoints \in 0..MaxEntrypoints
  /\ clientShimStale \in BOOLEAN
  /\ streamOpen \in BOOLEAN
  /\ backlog \in 0..MaxBacklog

(* A live page attached to the current session never observes a future sequence. *)
LiveSeqBounded ==
  (clientState = "live" /\ clientSession = serverSession) => (clientSeq <= serverSeq)

(* Once caught up on an open stream, the page matches the server's graph and entrypoints. *)
CaughtUpMatchesServer ==
  (clientState = "live" /\ streamOpen /\ backlog = 0 /\ clientSession = serverSession /\ clientSeq = serverSeq)
    => (clientGraph = serverGraph /\ clientEntrypoints = serverEntrypoints)

(* Every page eventually converges to the server's current graph and entrypoints. *)
EventuallyConverges ==
  <>(clientState = "live" /\ clientSession = serverSession /\ clientGraph = serverGraph /\ clientEntrypoints = serverEntrypoints)

=============================================================================

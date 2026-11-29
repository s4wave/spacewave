---- MODULE PeerAcceptance ----
EXTENDS Naturals, TLC
(* One mount, one candidate, and up to two concurrent accepted writes. Version
   covers state, history and cloud obligations, including acknowledgment alone.
   Preparation includes verification, remote access and storage delta encoding.
   Persistence may fail with an unknown outcome; the mount then stops writing.
   A pinned advertisement waits for its captured commit, never a later write.
   The transport rechecks current authority after that wait and on every page. *)
CONSTANT CandidateReadable
VARIABLES phase, version, captured, writer, verifiedUnderWriter, live,
          cancelled, readable, persisted, visible, history, obligations,
          commitBase, accepted, position, durable, advertised, badSend, badCancel
vars == <<phase, version, captured, writer, verifiedUnderWriter, live,
          cancelled, readable, persisted, visible, history, obligations,
          commitBase, accepted, position, durable, advertised, badSend, badCancel>>
Phases == {"Captured", "Preparing", "Prepared", "Committing", "Accepted",
           "Stale", "Revoked", "OutcomeUnknown"}
Init ==
 /\ phase = "Captured" /\ version = 0 /\ captured = 0 /\ writer = FALSE
 /\ verifiedUnderWriter = FALSE /\ live = TRUE /\ cancelled = FALSE
 /\ readable = TRUE /\ persisted = 0 /\ visible = 0 /\ history = 0
 /\ obligations = 0 /\ commitBase = 0 /\ accepted = FALSE
 /\ position = 0 /\ durable = 0 /\ advertised = FALSE
 /\ badSend = FALSE /\ badCancel = FALSE
Prepare ==
 /\ phase = "Captured" /\ phase' = "Preparing"
 /\ verifiedUnderWriter' = writer
 /\ UNCHANGED <<version, captured, writer, live, cancelled, readable,
      persisted, visible, history, obligations, commitBase, accepted,
      position, durable, advertised, badSend, badCancel>>
Prepared ==
 /\ phase = "Preparing" /\ phase' = "Prepared"
 /\ UNCHANGED <<version, captured, writer, verifiedUnderWriter, live,
      cancelled, readable, persisted, visible, history, obligations,
      commitBase, accepted, position, durable, advertised, badSend, badCancel>>
Concurrent ==
 /\ ~writer /\ live /\ version < 2
 /\ version' = version + 1
 /\ persisted' = persisted + 1 /\ visible' = persisted + 1
 /\ history' = persisted + 1 /\ obligations' = persisted + 1
 /\ UNCHANGED <<phase, captured, writer, verifiedUnderWriter, live,
      cancelled, readable, commitBase, accepted, position, durable,
      advertised, badSend, badCancel>>
Revoke ==
 /\ ~writer /\ readable /\ version < 2 /\ readable' = FALSE
 /\ version' = version + 1 /\ persisted' = persisted + 1
 /\ visible' = persisted + 1 /\ history' = persisted + 1
 /\ obligations' = persisted + 1
 /\ UNCHANGED <<phase, captured, writer, verifiedUnderWriter, live,
      cancelled, commitBase,
      accepted, position, durable, advertised, badSend, badCancel>>
Cancel ==
 /\ ~writer /\ ~cancelled /\ cancelled' = TRUE
 /\ UNCHANGED <<phase, version, captured, writer, verifiedUnderWriter, live,
      readable, persisted, visible, history, obligations, commitBase,
      accepted, position, durable, advertised, badSend, badCancel>>
Close ==
 /\ ~writer /\ live /\ live' = FALSE
 /\ UNCHANGED <<phase, version, captured, writer, verifiedUnderWriter,
      cancelled, readable, persisted, visible, history, obligations,
      commitBase, accepted, position, durable, advertised, badSend, badCancel>>
Commit ==
 /\ phase = "Prepared" /\ live /\ ~cancelled
 /\ phase' = IF captured = version THEN "Committing" ELSE "Stale"
 /\ writer' = (captured = version) /\ commitBase' = version
 /\ UNCHANGED <<version, captured, verifiedUnderWriter, live, cancelled,
      readable, persisted, visible, history, obligations, accepted,
      position, durable, advertised, badSend, badCancel>>
Accept ==
 /\ phase = "Committing"
 /\ phase' = IF CandidateReadable THEN "Accepted" ELSE "Revoked"
 /\ writer' = FALSE /\ accepted' = TRUE
 /\ readable' = readable /\ CandidateReadable
 /\ version' = version + 1 /\ persisted' = persisted + 1
 /\ history' = persisted + 1 /\ obligations' = persisted + 1
 /\ visible' = persisted + 1 /\ position' = persisted + 1
 /\ badCancel' = cancelled
 /\ UNCHANGED <<captured, verifiedUnderWriter, live, cancelled,
      commitBase, durable, advertised, badSend>>
Unknown ==
 /\ phase = "Committing" /\ phase' = "OutcomeUnknown"
 /\ writer' = FALSE /\ live' = FALSE
 /\ UNCHANGED <<version, captured, verifiedUnderWriter, cancelled, readable,
      persisted, visible, history, obligations, commitBase, accepted,
      position, durable, advertised, badSend, badCancel>>
Revoked ==
 /\ phase = "Prepared" /\ ~readable /\ phase' = "Revoked"
 /\ UNCHANGED <<version, captured, writer, verifiedUnderWriter, live,
      cancelled, readable, persisted, visible, history, obligations,
      commitBase, accepted, position, durable, advertised, badSend, badCancel>>
Flush ==
 /\ durable < persisted /\ durable' = persisted
 /\ UNCHANGED <<phase, version, captured, writer, verifiedUnderWriter, live,
      cancelled, readable, persisted, visible, history, obligations,
      commitBase, accepted, position, advertised, badSend, badCancel>>
Send ==
 /\ accepted /\ live /\ readable /\ durable >= position /\ ~advertised
 /\ advertised' = TRUE /\ badSend' = (~readable \/ durable < position)
 /\ UNCHANGED <<phase, version, captured, writer, verifiedUnderWriter, live,
      cancelled, readable, persisted, visible, history, obligations,
      commitBase, accepted, position, durable, badCancel>>
Retry ==
 /\ phase = "Stale" /\ phase' = "Captured" /\ captured' = version
 /\ UNCHANGED <<version, writer, verifiedUnderWriter, live, cancelled,
      readable, persisted, visible, history, obligations, commitBase,
      accepted, position, durable, advertised, badSend, badCancel>>
Page ==
 /\ advertised /\ live /\ readable
 /\ badSend' = (~readable \/ durable < position)
 /\ UNCHANGED <<phase, version, captured, writer, verifiedUnderWriter, live,
      cancelled, readable, persisted, visible, history, obligations,
      commitBase, accepted, position, durable, advertised, badCancel>>
Next == Prepare \/ Prepared \/ Concurrent \/ Revoke \/ Cancel \/ Close \/ Commit
        \/ Accept \/ Unknown \/ Revoked \/ Flush \/ Send \/ Retry \/ Page
TypeOK == phase \in Phases
OutsideWriter == ~verifiedUnderWriter
Fresh == accepted => captured = commitBase
Atomic == persisted = history /\ persisted = obligations
PersistBeforeWatch == visible <= persisted
CurrentAuthorityAndDurability == ~badSend
CancelStoresNothing == ~badCancel
UnknownRetires == phase = "OutcomeUnknown" => ~live
PinnedIndependence ==
 (accepted /\ live /\ readable /\ durable >= position /\ ~advertised) => ENABLED Send
Spec == Init /\ [][Next]_vars
====

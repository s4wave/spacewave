---- MODULE PeerAcceptance ----
EXTENDS Naturals, TLC
(* One mount, one candidate, and up to two concurrent accepted writes. Version
   covers state, history and cloud obligations, including acknowledgment alone.
   Preparation includes verification, remote access and storage delta encoding.
   Persistence may fail with an unknown outcome; the mount then stops writing.
   A pinned advertisement waits for its captured commit, never a later write.
   The transport rechecks current authority after that wait and on every page.
   An import prepares at most MaxAttempts times. When concurrent local writes
   make every attempt stale it is Starved: it stores nothing, holds no writer,
   and the session retries the same candidate after a backoff. The request
   deadline bounds those resumes, modelled as MaxResumes. A durability wait
   whose context ends, such as a closing session's head fence, flushes
   nothing and leaves the store writable; only a failed flush, which may have
   lost written data, stops the store's writes. *)
CONSTANTS CandidateReadable, MaxAttempts, MaxResumes, MaxWrites
VARIABLES phase, version, captured, writer, verifiedUnderWriter, live,
          cancelled, readable, persisted, visible, history, obligations,
          commitBase, accepted, position, durable, advertised, badSend, badCancel,
          attempts, resumes, stopCause
core == <<phase, version, captured, writer, verifiedUnderWriter, live,
          cancelled, readable, persisted, visible, history, obligations,
          commitBase, accepted, position, durable, advertised, badSend, badCancel,
          attempts, resumes>>
vars == <<core, stopCause>>
Phases == {"Captured", "Preparing", "Prepared", "Committing", "Accepted",
           "Stale", "Starved", "Revoked", "OutcomeUnknown"}
Init ==
 /\ phase = "Captured" /\ version = 0 /\ captured = 0 /\ writer = FALSE
 /\ verifiedUnderWriter = FALSE /\ live = TRUE /\ cancelled = FALSE
 /\ readable = TRUE /\ persisted = 0 /\ visible = 0 /\ history = 0
 /\ obligations = 0 /\ commitBase = 0 /\ accepted = FALSE
 /\ position = 0 /\ durable = 0 /\ advertised = FALSE
 /\ badSend = FALSE /\ badCancel = FALSE
 /\ attempts = 1 /\ resumes = 0 /\ stopCause = "none"
Prepare ==
 /\ phase = "Captured" /\ phase' = "Preparing"
 /\ verifiedUnderWriter' = writer
 /\ UNCHANGED <<version, captured, writer, live, cancelled, readable,
      persisted, visible, history, obligations, commitBase, accepted,
      position, durable, advertised, badSend, badCancel,
      attempts, resumes>>
Prepared ==
 /\ phase = "Preparing" /\ phase' = "Prepared"
 /\ UNCHANGED <<version, captured, writer, verifiedUnderWriter, live,
      cancelled, readable, persisted, visible, history, obligations,
      commitBase, accepted, position, durable, advertised, badSend, badCancel,
      attempts, resumes>>
Concurrent ==
 /\ ~writer /\ live /\ version < MaxWrites /\ stopCause = "none"
 /\ version' = version + 1
 /\ persisted' = persisted + 1 /\ visible' = persisted + 1
 /\ history' = persisted + 1 /\ obligations' = persisted + 1
 /\ UNCHANGED <<phase, captured, writer, verifiedUnderWriter, live,
      cancelled, readable, commitBase, accepted, position, durable,
      advertised, badSend, badCancel,
      attempts, resumes>>
Revoke ==
 /\ ~writer /\ readable /\ version < MaxWrites /\ readable' = FALSE
 /\ version' = version + 1 /\ persisted' = persisted + 1
 /\ visible' = persisted + 1 /\ history' = persisted + 1
 /\ obligations' = persisted + 1
 /\ UNCHANGED <<phase, captured, writer, verifiedUnderWriter, live,
      cancelled, commitBase,
      accepted, position, durable, advertised, badSend, badCancel,
      attempts, resumes>>
Cancel ==
 /\ ~writer /\ ~cancelled /\ cancelled' = TRUE
 /\ UNCHANGED <<phase, version, captured, writer, verifiedUnderWriter, live,
      readable, persisted, visible, history, obligations, commitBase,
      accepted, position, durable, advertised, badSend, badCancel,
      attempts, resumes>>
Close ==
 /\ ~writer /\ live /\ live' = FALSE
 /\ UNCHANGED <<phase, version, captured, writer, verifiedUnderWriter,
      cancelled, readable, persisted, visible, history, obligations,
      commitBase, accepted, position, durable, advertised, badSend, badCancel,
      attempts, resumes>>
Commit ==
 /\ phase = "Prepared" /\ live /\ ~cancelled
 /\ phase' = IF captured = version THEN "Committing" ELSE "Stale"
 /\ writer' = (captured = version) /\ commitBase' = version
 /\ UNCHANGED <<version, captured, verifiedUnderWriter, live, cancelled,
      readable, persisted, visible, history, obligations, accepted,
      position, durable, advertised, badSend, badCancel,
      attempts, resumes>>
Accept ==
 /\ phase = "Committing" /\ stopCause = "none"
 /\ phase' = IF CandidateReadable THEN "Accepted" ELSE "Revoked"
 /\ writer' = FALSE /\ accepted' = TRUE
 /\ readable' = readable /\ CandidateReadable
 /\ version' = version + 1 /\ persisted' = persisted + 1
 /\ history' = persisted + 1 /\ obligations' = persisted + 1
 /\ visible' = persisted + 1 /\ position' = persisted + 1
 /\ badCancel' = cancelled
 /\ UNCHANGED <<captured, verifiedUnderWriter, live, cancelled,
      commitBase, durable, advertised, badSend,
      attempts, resumes>>
Unknown ==
 /\ phase = "Committing" /\ phase' = "OutcomeUnknown"
 /\ writer' = FALSE /\ live' = FALSE
 /\ UNCHANGED <<version, captured, verifiedUnderWriter, cancelled, readable,
      persisted, visible, history, obligations, commitBase, accepted,
      position, durable, advertised, badSend, badCancel,
      attempts, resumes>>
Revoked ==
 /\ phase = "Prepared" /\ ~readable /\ phase' = "Revoked"
 /\ UNCHANGED <<version, captured, writer, verifiedUnderWriter, live,
      cancelled, readable, persisted, visible, history, obligations,
      commitBase, accepted, position, durable, advertised, badSend, badCancel,
      attempts, resumes>>
Flush ==
 /\ durable < persisted /\ durable' = persisted /\ stopCause # "flush"
 /\ UNCHANGED <<phase, version, captured, writer, verifiedUnderWriter, live,
      cancelled, readable, persisted, visible, history, obligations,
      commitBase, accepted, position, advertised, badSend, badCancel,
      attempts, resumes>>
Send ==
 /\ accepted /\ live /\ readable /\ durable >= position /\ ~advertised
 /\ advertised' = TRUE /\ badSend' = (~readable \/ durable < position)
 /\ UNCHANGED <<phase, version, captured, writer, verifiedUnderWriter, live,
      cancelled, readable, persisted, visible, history, obligations,
      commitBase, accepted, position, durable, badCancel,
      attempts, resumes>>
Retry ==
 /\ phase = "Stale" /\ attempts < MaxAttempts
 /\ phase' = "Captured" /\ captured' = version /\ attempts' = attempts + 1
 /\ UNCHANGED <<version, writer, verifiedUnderWriter, live, cancelled,
      readable, persisted, visible, history, obligations, commitBase,
      accepted, position, durable, advertised, badSend, badCancel, resumes>>
Starve ==
 /\ phase = "Stale" /\ attempts = MaxAttempts
 /\ phase' = "Starved" /\ writer' = FALSE
 /\ UNCHANGED <<version, captured, verifiedUnderWriter, live, cancelled,
      readable, persisted, visible, history, obligations, commitBase,
      accepted, position, durable, advertised, badSend, badCancel,
      attempts, resumes>>
Resume ==
 /\ phase = "Starved" /\ live /\ ~cancelled /\ resumes < MaxResumes
 /\ phase' = "Captured" /\ captured' = version
 /\ attempts' = 1 /\ resumes' = resumes + 1
 /\ UNCHANGED <<version, writer, verifiedUnderWriter, live, cancelled,
      readable, persisted, visible, history, obligations, commitBase,
      accepted, position, durable, advertised, badSend, badCancel>>
WaitCancelled ==
 /\ accepted /\ durable < position /\ stopCause = "none"
 /\ stopCause' = stopCause
 /\ UNCHANGED core
FlushFails ==
 /\ durable < persisted /\ stopCause = "none" /\ stopCause' = "flush"
 /\ UNCHANGED core
Page ==
 /\ advertised /\ live /\ readable
 /\ badSend' = (~readable \/ durable < position)
 /\ UNCHANGED <<phase, version, captured, writer, verifiedUnderWriter, live,
      cancelled, readable, persisted, visible, history, obligations,
      commitBase, accepted, position, durable, advertised, badCancel,
      attempts, resumes>>
Next == (/\ \/ Prepare \/ Prepared \/ Concurrent \/ Revoke \/ Cancel \/ Close
            \/ Commit \/ Accept \/ Unknown \/ Revoked \/ Flush \/ Send
            \/ Retry \/ Page \/ Starve \/ Resume
         /\ UNCHANGED stopCause)
        \/ WaitCancelled \/ FlushFails
TypeOK == phase \in Phases
OutsideWriter == ~verifiedUnderWriter
Fresh == accepted => captured = commitBase
Atomic == persisted = history /\ persisted = obligations
PersistBeforeWatch == visible <= persisted
CurrentAuthorityAndDurability == ~badSend
CancelStoresNothing == ~badCancel
UnknownRetires == phase = "OutcomeUnknown" => ~live
BoundedAttempts == attempts <= MaxAttempts
LocalNeverWaits == phase # "Committing" => ~writer
StarvedStoresNothing == phase = "Starved" => ~accepted
\* Unless a flush failed, the store accepts the next local write.
CancelKeepsWrites ==
 (stopCause # "flush" /\ ~writer /\ live /\ version < MaxWrites) => ENABLED Concurrent
PinnedIndependence ==
 (accepted /\ live /\ readable /\ durable >= position /\ ~advertised) => ENABLED Send
Spec == Init /\ [][Next]_vars
====

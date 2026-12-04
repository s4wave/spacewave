---- MODULE ReplayObjectSet ----
\* Companion to ReplayWriteGate: a local writer reads before a peer's write,
\* but its prepared OBJECT_SET is ordered after it. Roots are immutable sets
\* of changes, abstracting content-addressed ObjectRefs, not object revisions.
\* A batch writes a separate object first and then sets its body twice. Replay
\* stages every write until commit; a mismatching set discards the whole batch.
\* A retry rebuilds from the installed root, never just resubmits old bytes.
\* Guarded is the writer's runtime switch; Legacy is a stored absent
\* expectation; MissingRPC is a new prepared request omitting its base, not
\* legacy replay. ReplayGuarded is the replaying device's own switch, which
\* may differ from the writer's. Replay decides from the record alone, so it
\* must not matter: a replay that read it would fork replicas.
EXTENDS Naturals, FiniteSets
CONSTANTS Guarded, Legacy, MissingRPC, ReplayGuarded
VARIABLES root, marker, base, stage, phase, outcome, retried
vars == <<root, marker, base, stage, phase, outcome, retried>>
Changes == {"peer", "local", "second"}
\* The writer records an expectation only with its guard on.
Recorded == Guarded /\ ~Legacy
Checked == Recorded
Init == /\ root = {} /\ marker = FALSE /\ base = {}
        /\ stage = {} /\ phase = "prepared" /\ outcome = "pending"
        /\ retried = FALSE

\* Both payloads were prepared on the empty root; the peer orders first.
PeerCommit == /\ phase = "prepared" /\ root' = {"peer"}
              /\ phase' = "ordered"
              /\ UNCHANGED <<marker, base, stage, outcome, retried>>

\* Omission is refused at the RPC boundary, before any transaction writes.
Admit == /\ phase = "ordered"
         /\ IF Guarded /\ MissingRPC
            THEN /\ phase' = "done" /\ outcome' = "omitted"
                 /\ UNCHANGED stage
            ELSE /\ phase' = "firstSet" /\ outcome' = "pending"
                 /\ stage' = root
         /\ UNCHANGED <<root, marker, base, retried>>

\* The other object's earlier write is staged, never visible on refusal.
FirstSet == /\ phase = "firstSet"
            /\ IF Checked /\ stage # base
               THEN /\ phase' = "refused" /\ outcome' = "superseded"
                    /\ stage' = root
               ELSE /\ phase' = "secondSet" /\ outcome' = "pending"
                    /\ stage' = base \cup {"local"}
            /\ UNCHANGED <<root, marker, base, retried>>

\* A repeated set expects the transaction-held root after its preceding set.
SecondSet == /\ phase = "secondSet"
             /\ LET expected == base \cup {"local"}
                IN IF Checked /\ stage # expected
                   THEN /\ phase' = "refused" /\ outcome' = "superseded"
                        /\ stage' = root
                   ELSE /\ phase' = "commit" /\ outcome' = "pending"
                        /\ stage' = expected \cup {"second"}
             /\ UNCHANGED <<root, marker, base, retried>>

\* Only complete successful batches publish the earlier object's marker.
Commit == /\ phase = "commit" /\ root' = stage /\ marker' = TRUE
          /\ phase' = "done" /\ outcome' = "accepted"
          /\ UNCHANGED <<base, stage, retried>>

\* The caller rebuilds its whole change on the peer's installed root.
Retry == /\ phase = "refused" /\ ~retried
         /\ base' = root /\ stage' = root /\ phase' = "firstSet"
         /\ retried' = TRUE /\ outcome' = "pending"
         /\ UNCHANGED <<root, marker>>

Next == PeerCommit \/ Admit \/ FirstSet \/ SecondSet \/ Commit \/ Retry
Spec == Init /\ [][Next]_vars
FairSpec == Spec /\ WF_vars(Next)
TypeOK == /\ root \subseteq Changes /\ base \subseteq Changes /\ stage \subseteq Changes
          /\ marker \in BOOLEAN /\ retried \in BOOLEAN
          /\ phase \in {"prepared", "ordered", "firstSet", "secondSet", "commit", "refused", "done"}
          /\ outcome \in {"pending", "superseded", "accepted", "omitted"}
AtomicRefusal == outcome \in {"superseded", "omitted"} => /\ root = {"peer"} /\ ~marker
CheckedRetains == Recorded /\ phase # "prepared" => "peer" \in root
FinishedCorrect == phase = "done" =>
  IF Guarded /\ MissingRPC THEN outcome = "omitted" /\ ~marker
  ELSE /\ outcome = "accepted" /\ marker
       /\ root = (IF Recorded THEN Changes ELSE {"local", "second"})
Finishes == <>(phase = "done")
====

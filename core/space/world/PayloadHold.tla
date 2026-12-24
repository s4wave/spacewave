---- MODULE PayloadHold ----
\* How the replay payloads root holds the payload of a local write from its
\* admission until a checkpoint covers it. An admission is pending before its
\* writer keeps its blocks, and its hold then names and stores the payload. The
\* driver resets the set beside the writers: it plans a drop, then moves the
\* root, keeping every held payload a pending or unknown write references. The
\* collector frees a stored payload the set does not name. A crash loses the
\* kept blocks and every write whose operation is not durable.
\* Callers: spaceTurn.Admit (Admit), Adapter.keepAdmitted (Keep, HoldPayload),
\* opQueue (Queue), Adapter.fail and the settle set (Unknown, Refuse),
\* Adapter.Execute (Restart),
\* Adapter.Hold (Order, Load, Remote), a checkpoint install (Cover, Uncover),
\* Adapter.resetPayloads (Plan, Move), Adapter.sweep (Sweep) and the Volume
\* collector (Collect).
EXTENDS Naturals
CONSTANTS Writes, Payloads
\* st is each write's step. pending holds the writes not decided, and unknown
\* those that ended with an unknown outcome, until one settles. remote holds the
\* payloads another device's operations name, and peers every one that ever was.
\* loaded is whether Hold has seen an order since the mount.
VARIABLES st, pending, unknown, remote, peers, loaded, set, kept, stored,
          planning, drop
vars == <<st, pending, unknown, remote, peers, loaded, set, kept, stored,
          planning, drop>>

\* Writes 1 and 2 share a payload, and every other write has its own.
PayloadOf(i) == IF i <= 2 THEN 1 ELSE i - 1
Of(writes) == {PayloadOf(i) : i \in writes}
In(states) == {i \in Writes : st[i] \in states}

Init == /\ st = [i \in Writes |-> "idle"] /\ pending = {} /\ unknown = {}
        /\ remote = {} /\ peers = {} /\ loaded = TRUE
        /\ set = {} /\ kept = {} /\ stored = {}
        /\ planning = FALSE /\ drop = {}

Admit(i) ==
    /\ st[i] = "idle" /\ st' = [st EXCEPT ![i] = "admitted"]
    /\ pending' = pending \cup {i} /\ i \notin unknown
    /\ UNCHANGED <<unknown, remote, peers, loaded, set, kept, stored, planning, drop>>
Keep(i) ==
    /\ st[i] = "admitted" /\ st' = [st EXCEPT ![i] = "kept"]
    /\ kept' = kept \cup {PayloadOf(i)}
    /\ UNCHANGED <<pending, unknown, remote, peers, loaded, set, stored, planning, drop>>

\* The hold stores a payload only memory has, whether or not the set names it.
Skips(p) == p \in stored
HoldPayload(i) ==
    /\ st[i] = "kept" /\ st' = [st EXCEPT ![i] = "held"]
    /\ set' = set \cup {PayloadOf(i)}
    /\ stored' = IF PayloadOf(i) \in set /\ Skips(PayloadOf(i))
                 THEN stored ELSE stored \cup {PayloadOf(i)}
    /\ UNCHANGED <<pending, unknown, remote, peers, loaded, kept, planning, drop>>

\* The state write commits. It may do so after the write ended unknown. Refuse
\* also settles an unknown write that storage lacks.
Queue(i) ==
    /\ st[i] = "held" /\ st' = [st EXCEPT ![i] = "durable"]
    /\ UNCHANGED <<pending, unknown, remote, peers, loaded, set, kept, stored, planning, drop>>
Remembers(i) == {i}
Unknown(i) ==
    /\ i \in pending /\ st[i] \in {"held", "durable"}
    /\ pending' = pending \ {i} /\ unknown' = unknown \cup Remembers(i)
    /\ UNCHANGED <<st, remote, peers, loaded, set, kept, stored, planning, drop>>
Refuse(i) ==
    /\ st[i] = "held" /\ st' = [st EXCEPT ![i] = "idle"]
    /\ pending' = pending \ {i} /\ unknown' = unknown \ {i}
    /\ UNCHANGED <<remote, peers, loaded, set, kept, stored, planning, drop>>

\* The run ends and the next adapter opens on a mount whose state may lack a
\* stored write. Its first order then does not show the write.
Survives == unknown \cup {i \in pending : st[i] \in {"held", "durable"}}
Restart ==
    /\ pending' = {} /\ unknown' = Survives
    /\ st' = [i \in Writes |-> IF st[i] \in {"admitted", "kept"} THEN "idle" ELSE st[i]]
    /\ kept' = {} /\ planning' = FALSE /\ drop' = {}
    /\ UNCHANGED <<remote, peers, loaded, set, stored>>

\* The driver holds an order: a durable write's, the first after a mount, or
\* one with another device's operation, whose payload the store may lack.
Order(i) ==
    /\ loaded /\ ~planning
    /\ st[i] = "durable" /\ st' = [st EXCEPT ![i] = "ordered"]
    /\ set' = set \cup {PayloadOf(i)} /\ unknown' = unknown \ {i}
    /\ UNCHANGED <<pending, remote, peers, loaded, kept, stored, planning, drop>>
Load ==
    /\ ~loaded /\ loaded' = TRUE
    /\ st' = [i \in Writes |-> IF st[i] = "durable" THEN "ordered" ELSE st[i]]
    /\ set' = set \cup Of(In({"durable"}))
    /\ UNCHANGED <<pending, unknown, remote, peers, kept, stored, planning, drop>>
Remote(p) ==
    /\ loaded /\ ~planning /\ p \notin remote
    /\ remote' = remote \cup {p} /\ peers' = peers \cup {p}
    /\ set' = set \cup {p}
    /\ UNCHANGED <<st, pending, unknown, loaded, kept, stored, planning, drop>>

\* A checkpoint covers an operation, so its payload is no longer needed.
Cover(i) ==
    /\ ~planning /\ st[i] = "ordered" /\ st' = [st EXCEPT ![i] = "idle"]
    /\ pending' = pending \ {i}
    /\ UNCHANGED <<unknown, remote, peers, loaded, set, kept, stored, planning, drop>>
Uncover(p) ==
    /\ ~planning /\ p \in remote /\ remote' = remote \ {p}
    /\ UNCHANGED <<st, pending, unknown, peers, loaded, set, kept, stored, planning, drop>>

\* The plan drops what no operation of the order references. The move reads
\* the pending and unknown writes.
Plan ==
    /\ loaded /\ ~planning /\ planning' = TRUE
    /\ drop' = set \ (Of(In({"ordered"})) \cup remote)
    /\ UNCHANGED <<st, pending, unknown, remote, peers, loaded, set, kept, stored>>
Keeps == Of(pending \cup unknown)
Adds == {}
Move ==
    /\ planning /\ planning' = FALSE /\ drop' = {}
    /\ set' = (set \ (drop \ Keeps)) \cup Adds
    /\ stored' = stored \cup (Adds \cap kept)
    /\ UNCHANGED <<st, pending, unknown, remote, peers, loaded, kept>>

Sweep ==
    /\ kept' = kept \cap Of(pending) /\ kept' # kept
    /\ UNCHANGED <<st, pending, unknown, remote, peers, loaded, set, stored, planning, drop>>
Collect ==
    /\ stored' = stored \cap set /\ stored' # stored
    /\ UNCHANGED <<st, pending, unknown, remote, peers, loaded, set, kept, planning, drop>>
Crash ==
    /\ st' = [i \in Writes |-> IF st[i] \in {"durable", "ordered"} THEN "durable" ELSE "idle"]
    /\ pending' = {} /\ unknown' = {} /\ loaded' = FALSE
    /\ kept' = {} /\ planning' = FALSE /\ drop' = {}
    /\ UNCHANGED <<remote, peers, set, stored>>

Next == \/ \E i \in Writes : \/ Admit(i) \/ Keep(i) \/ HoldPayload(i) \/ Queue(i)
                             \/ Unknown(i) \/ Refuse(i) \/ Order(i) \/ Cover(i)
        \/ \E p \in Payloads : Remote(p) \/ Uncover(p)
        \/ Restart \/ Load \/ Plan \/ Move \/ Sweep \/ Collect \/ Crash
Spec == Init /\ [][Next]_vars

\* A durable operation of this device has its payload held and stored.
DurableWhole == Of(In({"durable", "ordered"})) \subseteq (set \cap stored)

\* The set names a payload the store lacks only for another device.
NamedStored == set \subseteq (stored \cup peers)

TypeOK == /\ st \in [Writes -> {"idle", "admitted", "kept", "held", "durable", "ordered"}]
          /\ pending \subseteq Writes /\ unknown \subseteq Writes
          /\ remote \subseteq peers /\ peers \subseteq Payloads
          /\ set \subseteq Payloads /\ kept \subseteq Payloads
          /\ stored \subseteq Payloads /\ drop \subseteq Payloads
          /\ loaded \in BOOLEAN /\ planning \in BOOLEAN
====

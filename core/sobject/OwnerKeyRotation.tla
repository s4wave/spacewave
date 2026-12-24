---- MODULE OwnerKeyRotation ----
\* Two Devices, a and b, host one local Space and may each issue its next key
\* epoch (owner-key-rotation.go RotateSOHostKeyEpoch). A Device has a storage
\* identity, which signs key epochs, and a Session identity, which never does.
\* Hosting enrolls both as owners (sobject-hosting.go enrollSOSession), so the
\* config of a Space with one Device can list two owners.
\*
\* An epoch number must carry one key: a reader that takes grants of two keys
\* under one number loses what the other key wrote. A Device therefore rotates
\* only while no other Device could, and commits only onto the state it planned
\* from. Its own Session does not count, since no code signs an epoch with it.
\*
\* storage[d] and session[d] are the Devices whose storage and Session identity
\* the config held by d lists as owners. removed[d] are the Devices removed in
\* that config's history. The three only change with a config change, so
\* together they stand for the config head. keys[d][n] is the Device whose key d
\* holds for epoch n, or "none". Sync is atomic and may never run, which stands
\* for a Device that is offline.
\*
\* Two Devices that remove each other while apart hold configs that no owner of
\* both can merge (MergePeerBranch), so their readers are split before any
\* rotation. OneKey leaves out that case. The model leaves out readers, voters,
\* which the guard refuses like owners, and an ownership hand-over, whose config
\* lists the successor as an owner until the departure is committed.
EXTENDS Naturals
CONSTANTS MaxEpoch
VARIABLES storage, session, removed, keys, plan
vars == <<storage, session, removed, keys, plan>>
Devices == {"a", "b"}
Epochs == 1..MaxEpoch
None == [epoch |-> 0, head |-> <<>>]

Init ==
 /\ storage = [d \in Devices |-> IF d = "a" THEN {"a"} ELSE {}]
 /\ session = [d \in Devices |-> {}] /\ removed = [d \in Devices |-> {}]
 /\ keys = [d \in Devices |-> [n \in Epochs |-> "none"]]
 /\ plan = [d \in Devices |-> None]

Other(d) == IF d = "a" THEN "b" ELSE "a"
Head(d) == <<storage[d], session[d], removed[d]>>
Newest(d) == IF \A n \in Epochs: keys[d][n] = "none" THEN 0
             ELSE CHOOSE n \in Epochs: keys[d][n] # "none" /\ \A m \in Epochs: m > n => keys[d][m] = "none"

\* The Devices, as d's config lists them, that d counts as possible issuers.
Issuers(d) == storage[d] \cup (session[d] \ {d})
MayRotate(d) == d \in storage[d] /\ Issuers(d) = {d}

\* The Session transport of d runs, and hosting enrolls its Session.
Enroll(d) ==
 /\ d \in storage[d] /\ d \notin session[d]
 /\ session' = [session EXCEPT ![d] = @ \cup {d}]
 /\ UNCHANGED <<storage, removed, keys, plan>>
\* a pairs b, which installs a's state with both of its identities enrolled.
Pair ==
 /\ "a" \in storage["a"] /\ "b" \notin storage["a"] /\ "b" \notin removed["a"] /\ storage["b"] = {}
 /\ storage' = [d \in Devices |-> storage["a"] \cup {"b"}]
 /\ session' = [d \in Devices |-> session["a"] \cup {"b"}]
 /\ removed' = [removed EXCEPT !["b"] = removed["a"]]
 /\ keys' = [keys EXCEPT !["b"] = keys["a"]]
 /\ UNCHANGED plan
\* d removes the other Device's storage identity and Session.
Remove(d) ==
 /\ d \in storage[d] /\ Other(d) \in storage[d]
 /\ storage' = [storage EXCEPT ![d] = @ \ {Other(d)}]
 /\ session' = [session EXCEPT ![d] = @ \ {Other(d)}]
 /\ removed' = [removed EXCEPT ![d] = @ \cup {Other(d)}]
 /\ UNCHANGED <<keys, plan>>
\* to takes the config changes and missing epochs of from, while one of them
\* still lists the other.
Sync(from, to) ==
 /\ from # to /\ storage[to] # {} /\ (to \in storage[from] \/ from \in storage[to])
 /\ LET gone == removed[from] \cup removed[to] IN
    /\ removed' = [removed EXCEPT ![to] = gone]
    /\ storage' = [storage EXCEPT ![to] = (storage[from] \cup @) \ gone]
    /\ session' = [session EXCEPT ![to] = (session[from] \cup @) \ gone]
 /\ keys' = [keys EXCEPT ![to] = [n \in Epochs |-> IF @[n] = "none" THEN keys[from][n] ELSE @[n]]]
 /\ UNCHANGED plan

\* d plans the next epoch outside its host lock.
Plan(d) ==
 /\ plan[d] = None /\ MayRotate(d) /\ Newest(d) < MaxEpoch
 /\ plan' = [plan EXCEPT ![d] = [epoch |-> Newest(d) + 1, head |-> Head(d)]]
 /\ UNCHANGED <<storage, session, removed, keys>>
\* d commits the plan, or drops it when its state moved.
Commit(d) ==
 /\ plan[d] # None /\ plan' = [plan EXCEPT ![d] = None]
 /\ keys' = IF plan[d].head = Head(d) /\ plan[d].epoch = Newest(d) + 1
            THEN [keys EXCEPT ![d][plan[d].epoch] = d] ELSE keys
 /\ UNCHANGED <<storage, session, removed>>

Next ==
 \/ Pair
 \/ \E d \in Devices: Enroll(d) \/ Remove(d) \/ Plan(d) \/ Commit(d) \/ Sync(d, Other(d))
Spec == Init /\ [][Next]_vars /\ \A d \in Devices: WF_vars(Plan(d)) /\ WF_vars(Commit(d))

\* Devices that hold an epoch number hold one key for it.
OneKey ==
 \A n \in Epochs: (keys["a"][n] # "none" /\ keys["b"][n] # "none" /\ keys["a"][n] # keys["b"][n])
   => ("b" \in removed["a"] /\ "a" \in removed["b"])
\* The owner of a Space with one Device can rotate, also with its Session enrolled.
SoleOwnerRotates == <>(keys["a"][1] # "none" \/ "b" \in storage["a"] \cup removed["a"])
\* An owner that removed the other Device can rotate past every key it held.
RemoverRotates == ("b" \in removed["a"] /\ "a" \in storage["a"]) ~> (keys["a"][MaxEpoch] # "none" \/ "a" \notin storage["a"])
====

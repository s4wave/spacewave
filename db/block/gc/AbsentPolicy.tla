---- MODULE AbsentPolicy ----
\* How Land records an absent walk child, and whether it holds the settle's
\* flip.
\*
\* A format 13 Volume may store a block whose child it lacks. A writer that
\* puts a parent before a child it wrote declares the child pending
\* (AbsentPending): Land records it in kindPending and, while Open, pushes it
\* onto the settle front, which holds the flip until the child's list lands.
\* The front must hold the flip. Until that list lands, no count holds the
\* stored blocks below the child, so the free parks them, and a flip would
\* unmark them and the sweep delete them before the writer's put names them.
\*
\* A child another device wrote differs. This device never stores it, and a
\* read fetches it, with the blocks below it, from that device. The Space's
\* replay payloads root names such payloads, and its blocks declare their
\* absent children held by peers (block.PutBatchEntry.PeerHeld), which Land
\* records in kindPeer, off the front. Recorded pending, such a child holds
\* the flip for as long as no peer serves it, and the Volume frees nothing
\* meanwhile. The store's rollback switch (Rollback here,
\* PutHold.IgnorePeerHeld in the code) lands the set's children pending again.
\*
\* The declaration is safe only while the set never names an absent block
\* this device owes. A local writer appends a payload to the set only once
\* the Volume stores and holds it: the admission requires it held, and a
\* Volume that frees refuses an absent one with ErrRootNotHeld. Hold puts
\* another device's payload in the set before the World's driver applies the
\* op that names it, so the set records the payload first. Land keeps the
\* record a child gained first: a later pending naming leaves a child held by
\* peers off the front, and a later declared naming leaves a pending child on
\* it. Land takes a batch's namings in entry order, so within one batch too
\* the first naming decides. The model lands each naming as its own step,
\* which covers that order, since the collector does not act between a
\* batch's namings.
\*
\* The model assumes that no block this device owes has the same content, and
\* so the same reference, as an absent payload another device wrote. If one
\* did and the set named it first, the writer's naming would leave it off the
\* front, and the collector could delete the writer's stored children of it
\* before its put. Peers would then hold those children only while the
\* payload's writer keeps the payload.
\*
\* The model follows one payload r, which peers hold with its child dr, and
\* one block l, which the local writer owes and whose child dl the Volume
\* already stores. The roots are the replay set and the local World. g is a
\* stored block nothing names. The free parks a stored block that no root,
\* stored list or writer's grace holds, as while Open, and a parked list holds
\* nothing. The flip unmarks every parked block once the front is empty and
\* no parked block is held, and the sweep deletes them. The writer's grace
\* keeps l and dl until a root names l, which is the writer's contract with
\* PutHold's grace. A put of l stands for whatever lands l's list: the
\* writer's put, or the walk's read of l through the read chain. A fetch of r
\* through peers, which stores it and clears its record, has no fairness: in
\* the case that motivated the declaration, no peer serves r.
\*
\* The model covers one Open generation up to its flip and sweep. The counts,
\* the walk's own pushes, the reopen of a Settled generation, and holes are
\* covered by Liveness.tla, Settle.tla, FrontUnreferenced.tla and
\* FlipProof.tla.

CONSTANTS Rollback

Blocks == {"r", "dr", "l", "dl", "g"}

\* The blocks other devices hold and serve.
PeerHas == {"r", "dr"}

\* The children each block's content names.
List == [b \in Blocks |-> CASE b = "r" -> {"dr"}
                          []   b = "l" -> {"dl"}
                          []   OTHER   -> {}]

VARIABLES
  stored,     \* blocks whose bytes the Volume stores
  rec,        \* the absent child record Land wrote: none, pending or peer
  front,      \* the settle front
  setNames,   \* the payloads the replay set names
  worldNames, \* the blocks the local World names
  claim,      \* the blocks the writer's grace still holds
  parked,     \* blocks the free parked while Open
  unmarked,   \* blocks the flip unmarked, which the sweep deletes
  gen         \* open, or flipped

vars == <<stored, rec, front, setNames, worldNames, claim, parked, unmarked, gen>>

Named == setNames \cup worldNames

\* The writer holds l's bytes until its put stores them.
Owed == {"l"} \ stored

\* A root, a stored list that is not parked, or the writer's grace holds b.
Held(b) ==
  \/ b \in Named
  \/ b \in claim
  \/ \E p \in stored \ parked : b \in List[p]

\* Every block a root reaches through the lists the blocks' content holds,
\* whether stored or not. The lists are one level deep.
Reach == Named \cup UNION {List[b] : b \in Named}

TypeOK ==
  /\ stored \subseteq Blocks
  /\ rec \in [Blocks -> {"none", "pending", "peer"}]
  /\ front \subseteq Blocks
  /\ setNames \subseteq {"r", "l"}
  /\ worldNames \subseteq {"r", "l"}
  /\ claim \subseteq {"l", "dl"}
  /\ parked \subseteq stored
  /\ unmarked \subseteq stored
  /\ gen \in {"open", "flipped"}

Init ==
  /\ stored = {"dr", "dl", "g"}
  /\ rec = [b \in Blocks |-> "none"]
  /\ front = {}
  /\ setNames = {}
  /\ worldNames = {}
  /\ claim = {"l", "dl"}
  /\ parked = {}
  /\ unmarked = {}
  /\ gen = "open"

\* Land's record for a child x named under policy. A child the Volume stores
\* takes no record, and a child that has one keeps it. An absent child without
\* one takes the policy's record, and a pending one joins the front while Open.
Name(x, policy) ==
  IF x \in stored \/ rec[x] # "none"
  THEN UNCHANGED <<rec, front>>
  ELSE /\ rec' = [rec EXCEPT ![x] = policy]
       /\ front' = IF policy = "pending" /\ gen = "open" THEN front \cup {x} ELSE front

\* The replay set appends payload x, declaring its absent children held by
\* peers. Replay and Hold append another device's payload without requiring
\* it held. The admission appends this device's payload only once the Volume
\* stores and holds it (root-ledger.go holdAdmitted, RequireHeld).
LandSet(x) ==
  /\ x \in {"r", "l"} \ setNames
  /\ (x = "l" => "l" \in stored)
  /\ setNames' = setNames \cup {x}
  /\ Name(x, IF Rollback THEN "pending" ELSE "peer")
  /\ UNCHANGED <<stored, worldNames, claim, parked, unmarked, gen>>

\* The local World stores a block that names x, under the Volume's default
\* pending policy: l before the writer puts it, or r once Hold put r in the
\* set (payload-hold.go: Hold runs before the driver applies).
LandWorld(x) ==
  /\ x \in {"r", "l"} \ worldNames
  /\ (x = "r" => "r" \in setNames)
  /\ worldNames' = worldNames \cup {x}
  /\ Name(x, "pending")
  /\ UNCHANGED <<stored, setNames, claim, parked, unmarked, gen>>

\* The writer's grace on its own blocks ends any time after a root names l.
GraceEnds(b) ==
  /\ b \in claim
  /\ "l" \in Named
  /\ claim' = claim \ {b}
  /\ UNCHANGED <<stored, rec, front, setNames, worldNames, parked, unmarked, gen>>

\* l's list lands, which holds dl. The put clears l's record and front entry.
\* Land refuses it as missing a child once dl is unmarked or gone.
PutL ==
  /\ "l" \notin stored
  /\ "dl" \in stored \ unmarked
  /\ stored' = stored \cup {"l"}
  /\ rec' = [rec EXCEPT !["l"] = "none"]
  /\ front' = front \ {"l"}
  /\ UNCHANGED <<setNames, worldNames, claim, parked, unmarked, gen>>

\* A read through peers stores r, which clears its record and front entry. Its
\* list holds dr, and a dr the Volume lacks lands held by peers, as a fill's
\* absent children do.
FetchR ==
  /\ "r" \in Named \ stored
  /\ stored' = stored \cup {"r"}
  /\ rec' = [rec EXCEPT !["r"] = "none",
                        !["dr"] = IF "dr" \notin stored /\ @ = "none" THEN "peer" ELSE @]
  /\ front' = front \ {"r"}
  /\ UNCHANGED <<setNames, worldNames, claim, parked, unmarked, gen>>

\* The free parks a stored block nothing holds.
Free(b) ==
  /\ gen = "open"
  /\ b \in stored \ parked
  /\ ~Held(b)
  /\ parked' = parked \cup {b}
  /\ UNCHANGED <<stored, rec, front, setNames, worldNames, claim, unmarked, gen>>

\* A parked block that gains a holder leaves the park.
Unpark(b) ==
  /\ gen = "open"
  /\ b \in parked
  /\ Held(b)
  /\ parked' = parked \ {b}
  /\ UNCHANGED <<stored, rec, front, setNames, worldNames, claim, unmarked, gen>>

\* The collector tries the flip once it parked a block to free. The flip waits
\* for an empty front and for no parked block to be held, then unmarks every
\* parked block (FlipHoldFront reports a front that holds it).
Flip ==
  /\ gen = "open"
  /\ parked # {}
  /\ front = {} \* FlipHoldFront
  /\ \A b \in parked : ~Held(b)
  /\ gen' = "flipped"
  /\ unmarked' = parked
  /\ parked' = {}
  /\ UNCHANGED <<stored, rec, front, setNames, worldNames, claim>>

\* The sweep deletes an unmarked block.
Sweep(b) ==
  /\ b \in unmarked
  /\ stored' = stored \ {b}
  /\ unmarked' = unmarked \ {b}
  /\ UNCHANGED <<rec, front, setNames, worldNames, claim, parked, gen>>

Next ==
  \/ \E x \in {"r", "l"} : LandSet(x) \/ LandWorld(x)
  \/ \E b \in Blocks : GraceEnds(b) \/ Free(b) \/ Unpark(b) \/ Sweep(b)
  \/ PutL \/ FetchR \/ Flip

\* The writer, the set, the free, the flip and the sweep each make progress.
\* No peer need serve r.
Spec ==
  /\ Init /\ [][Next]_vars
  /\ \A x \in {"r", "l"} : WF_vars(LandSet(x)) /\ WF_vars(LandWorld(x))
  /\ \A b \in Blocks : WF_vars(GraceEnds(b)) /\ WF_vars(Free(b))
                      /\ WF_vars(Unpark(b)) /\ WF_vars(Sweep(b))
  /\ WF_vars(PutL) /\ WF_vars(Flip)

\* Every block a root reaches through its content is stored, held by peers,
\* or still owed by the writer, which holds its bytes.
NoLoss == \A b \in Reach : b \in stored \cup PeerHas \cup Owed

\* A block recorded held by peers is one peers hold.
PeerHeldByPeers == \A b \in Blocks : rec[b] = "peer" => b \in PeerHas

\* While Open, every pending block is on the front.
PendingFronted == \A b \in Blocks : (gen = "open" /\ rec[b] = "pending") => b \in front

\* Only blocks the Volume lacks carry a record or sit on the front.
RecordsAbsent ==
  /\ front \cap stored = {}
  /\ \A b \in Blocks : rec[b] # "none" => b \notin stored

\* The flip happens even when no peer ever serves r. g, which nothing names,
\* gives the free a block to park, so the collector tries it.
EventuallyFlipped == <>(gen = "flipped")

====

---- MODULE PendingByteCap ----
\* The pending byte caps of a SharedObject (consts.go MaxPendingBytes and
\* MaxPeerPendingBytes, state.go pendingTally) on the path of one
\* device's writes: local append (host.go AddLocalOperationWithReceipt,
\* cloud-sohost.go acceptLocalWrite), publish (cloud-publication.go
\* publishCheckpoint, or a peer snapshot in host.go mergePeerSnapshot), remote
\* validation (the Cloud's addPending, the peer's mergeSnapshotOps, and the
\* device's verifyPulledState over what it pulls back) and the checkpoint that
\* drains the pending operations (body-checkpointer.go).
\*
\* Device D writes N operations of one size unit each, as one author chain,
\* while online or offline. The receiver R orders them: the Cloud for a
\* Cloud-hosted Space (Topology "cloud") or a sequencer peer (Topology "p2p").
\* R holds the prefix 1..rHi of D's chain and its checkpoint covers 1..rCk, so
\* rHi - rCk of D's operations wait at R for a checkpoint. R refuses to hold
\* more than Cap of them (the per author cap) or more than TotalCap pending
\* operations in all. The receiver's own unordered writes, POwn of them, stay
\* pending at R for the whole exchange; they count against R's total only
\* when they come from another author. Other authors' operations, POther of
\* them, wait at R for the whole exchange and count against its total.
\*
\* A second writer E beside D writes M operations as its own chain, and its
\* operation j links to D's operation j (Link), so E writes it only once D's
\* state holds that operation. D's snapshot carries E's chain too, and one
\* checkpoint covers both chains. R holds E's prefix 1..rEHi above its
\* checkpoint rECk. R can order E's operation only once it holds the D
\* operation it links to (operation-log.go placeOrder).
\*
\* The Cloud refuses a whole operation batch over its caps with
\* pending_operations_limit, and the device keeps the batch and posts it
\* again (sync.go retries the failed flush; the Cloud skips operations it
\* already holds). A batch is never larger than Cap (cloudOpsBodyLimit is
\* 256 KiB against a 4 MiB per author cap), so a refused batch fits once a
\* checkpoint drains the Cloud. D's sync snapshot carries at most Cap of its
\* chain past the checkpoint (state.go PeerSnapshot), so it fits the sync
\* frame however far D wrote offline. A peer merges the snapshot's checkpoint
\* first and then admits the new operations parent first across authors
\* (topo-admit.go admitParentFirst): an operation is a candidate only once R
\* holds its author's previous operation and the operation it links to, and
\* the caps admit candidates until they refuse one; a refused operation's
\* descendants are skipped, and the merge does not fail. Merges models both
\* trims as one, letting R take the candidates in any order, as the hash
\* order of real operations is arbitrary.
\* D learns what R ordered (the Cloud change log, or the peer's snapshot)
\* after checking the pulled state against the caps, and its
\* checkpointer covers the ordered prefix. Publishing that checkpoint lets R
\* drop the covered operations and accept more.
\*
\* The invariant this spec guards: no local write is refused because of the
\* byte caps (NoLostWrite), while R never holds more than its caps admit
\* (RemoteCap) and never holds an operation without the operation it links
\* to (ParentFirst). Once D stays online, every write of D and E reaches R
\* (AllPublished). Admitting per author in nonce order instead lets E's
\* operations fill R's total cap while the D operations they link to wait
\* outside it, so neither is ever ordered or checkpointed: that order breaks
\* ParentFirst at once and, without that invariant, AllPublished.
\*
\* Outside the model: MaxOperations, a count cap that still refuses a write
\* and stops a merge; operation sizes, which the units abstract; links of
\* D's operations to E's, which mirror E's; roster acknowledgments and key
\* epochs, which the checkpointer's stability waits on; sneakernet packs,
\* which carry the writer's whole state and are merged like a sync snapshot,
\* so an import over the caps takes a prefix and the CLI fails, keeping the
\* source for a later pack.
EXTENDS Naturals
CONSTANTS N, M, Cap, TotalCap, Batch, POwn, POther, Topology
VARIABLES made, local, lost, ck, rHi, rCk, seen, online,
          eMade, eCk, rEHi, rECk, eSeen
vars == <<made, local, lost, ck, rHi, rCk, seen, online,
          eMade, eCk, rEHi, rECk, eSeen>>
eVars == <<eMade, eCk, rEHi, rECk, eSeen>>

Min(a, b) == IF a < b THEN a ELSE b
Max(a, b) == IF a > b THEN a ELSE b

\* Link is the operation of D's chain that E's operation j links to.
Link(j) == j

\* OthersPending is what R's total cap counts besides D's and E's pending
\* operations: the other authors' operations, while the receiver's own
\* writes are exempt.
OthersPending == POther

\* AdmitsAll reports whether R's caps admit holding D's chain through hi
\* above checkpoint c and E's chain through eh above checkpoint ec.
AdmitsAll(hi, c, eh, ec) == /\ hi - c <= Cap
                            /\ eh - ec <= Cap
                            /\ hi - c + eh - ec + OthersPending <= TotalCap

\* Admits reports whether R's caps admit holding D's chain through hi with
\* its checkpoint at c, beside the E operations R holds.
Admits(hi, c) == AdmitsAll(hi, c, rEHi, rECk)

TypeOK == /\ made \in 0..N /\ local \in 0..N /\ lost \in 0..N
          /\ ck \in 0..N /\ rHi \in 0..N /\ rCk \in 0..N /\ seen \in 0..N
          /\ online \in BOOLEAN
          /\ eMade \in 0..M /\ eCk \in 0..M /\ rEHi \in 0..M
          /\ rECk \in 0..M /\ eSeen \in 0..M

Init == /\ made = 0 /\ local = 0 /\ lost = 0
        /\ ck = 0 /\ rHi = 0 /\ rCk = 0 /\ seen = 0
        /\ online = FALSE
        /\ eMade = 0 /\ eCk = 0 /\ rEHi = 0 /\ rECk = 0 /\ eSeen = 0

\* LocalAdmits reports whether D's local state takes its next write. Local
\* writes are not byte capped: nothing has ordered them yet, so a cap would
\* protect nothing, and the World turn pipeline drops a refused write.
LocalAdmits == TRUE

\* Write appends D's next operation to its local state, or loses it when
\* LocalAdmits refuses it.
Write == /\ made < N
         /\ made' = made + 1
         /\ IF LocalAdmits
               THEN local' = local + 1 /\ UNCHANGED lost
               ELSE lost' = lost + 1 /\ UNCHANGED local
         /\ UNCHANGED <<ck, rHi, rCk, seen, online>>
         /\ UNCHANGED eVars

\* EWrite appends E's next operation, linked to the D operation it built on.
EWrite == /\ eMade < M
          /\ Link(eMade + 1) <= local
          /\ eMade' = eMade + 1
          /\ UNCHANGED <<made, local, lost, ck, rHi, rCk, seen, online>>
          /\ UNCHANGED <<eCk, rEHi, rECk, eSeen>>

\* Connect and Disconnect move D between online and offline.
Connect == /\ ~online
           /\ online' = TRUE
           /\ UNCHANGED <<made, local, lost, ck, rHi, rCk, seen>>
           /\ UNCHANGED eVars
Disconnect == /\ online
              /\ online' = FALSE
              /\ UNCHANGED <<made, local, lost, ck, rHi, rCk, seen>>
              /\ UNCHANGED eVars

\* PostCheckpoint publishes D's checkpoint to the Cloud ahead of the batches,
\* which drops the operations it covers there.
PostCheckpoint == /\ Topology = "cloud"
                  /\ online
                  /\ rCk < ck
                  /\ rCk' = ck
                  /\ UNCHANGED <<made, local, lost, ck, rHi, seen, online>>
                  /\ UNCHANGED eVars

\* PostBatch posts the next batch of D's pending operations. The Cloud holds
\* the whole batch or refuses it with pending_operations_limit, and D keeps
\* the batch either way until the Cloud acknowledges it.
PostBatch == /\ Topology = "cloud"
             /\ online
             /\ rHi < local
             /\ LET hi == rHi + Min(Batch, local - rHi)
                IN rHi' = IF Admits(hi, rCk) THEN hi ELSE rHi
             /\ UNCHANGED <<made, local, lost, ck, rCk, seen, online>>
             /\ UNCHANGED eVars

\* Merges is the set of chain ends <<h, eh>> of D and E the peer may hold
\* after merging D's snapshot with checkpoints c and ce. Admitting parent
\* first, the peer takes an E operation only once it holds the D operation
\* it links to, and stops each chain at the first operation the caps refuse
\* once that operation's links are held; the candidates' order otherwise
\* follows their hashes, so any such end may result.
Merges(c, ce) ==
    LET base == Max(rHi, c)
        eBase == Max(rEHi, ce)
        fits(h, eh) == AdmitsAll(h, c, eh, ce)
    IN {p \in (base..local) \X (eBase..eMade) :
          /\ \A j \in eBase + 1..p[2] : Link(j) <= p[1]
          /\ fits(p[1], p[2])
          /\ ~(p[1] < local /\ fits(p[1] + 1, p[2]))
          /\ ~(p[2] < eMade /\ Link(p[2] + 1) <= p[1] /\ fits(p[1], p[2] + 1))}

\* MergeSnapshot is the peer merging D's snapshot: the checkpoint first, then
\* the operations Merges admits, refusing the rest without failing the merge.
MergeSnapshot == /\ Topology = "p2p"
                 /\ online
                 /\ rCk < ck \/ rHi < local \/ rECk < eCk \/ rEHi < eMade
                 /\ LET c == Max(rCk, ck)
                        ce == Max(rECk, eCk)
                    IN /\ rCk' = c
                       /\ rECk' = ce
                       /\ \E p \in Merges(c, ce) : rHi' = p[1] /\ rEHi' = p[2]
                 /\ UNCHANGED <<made, local, lost, ck, seen, online>>
                 /\ UNCHANGED <<eMade, eCk, eSeen>>

\* EOrdered is the end of the prefix of E's chain R holds that it can order:
\* each operation's linked D operation is held too.
EOrdered == LET ok == {j \in 0..rEHi : \A i \in 1..j : Link(i) <= rHi}
            IN CHOOSE j \in ok : \A g \in ok : g <= j

\* Learn is D pulling what R ordered. D checks the pulled state against the
\* caps, which R's own checks keep it within.
Learn == /\ online
         /\ seen < rHi \/ eSeen < EOrdered
         /\ Admits(rHi, rCk)
         /\ seen' = rHi
         /\ eSeen' = EOrdered
         /\ UNCHANGED <<made, local, lost, ck, rHi, rCk, online>>
         /\ UNCHANGED <<eMade, eCk, rEHi, rECk>>

\* Checkpoint covers the ordered prefixes of D and E that D has learned.
Checkpoint == /\ ck < seen \/ eCk < eSeen
              /\ ck' = seen
              /\ eCk' = eSeen
              /\ UNCHANGED <<made, local, lost, rHi, rCk, seen, online>>
              /\ UNCHANGED <<eMade, rEHi, rECk, eSeen>>

Next == \/ Write \/ EWrite \/ Connect \/ Disconnect
        \/ PostCheckpoint \/ PostBatch \/ MergeSnapshot
        \/ Learn \/ Checkpoint

Spec == Init /\ [][Next]_vars
FairSpec == /\ Spec
            /\ WF_vars(Write) /\ WF_vars(EWrite)
            /\ WF_vars(PostCheckpoint) /\ WF_vars(PostBatch)
            /\ WF_vars(MergeSnapshot) /\ WF_vars(Learn)
            /\ WF_vars(Checkpoint)

\* NoLostWrite: every write D made is in its local state.
NoLostWrite == /\ lost = 0
               /\ local = made

\* RemoteCap: R never holds more pending operations of D and E than its
\* caps admit, and holds only operations they wrote.
RemoteCap == /\ AdmitsAll(rHi, rCk, rEHi, rECk)
             /\ rHi <= local
             /\ rCk <= ck
             /\ rEHi <= eMade
             /\ rECk <= eCk

\* ParentFirst: R holds, or its checkpoint covers, the D operation each E
\* operation it holds links to.
ParentFirst == \A j \in 1..rEHi : Link(j) <= Max(rHi, rCk)

\* AllPublished: once D stays online, R holds every write of D and E.
AllPublished == (<>[]online) => <>(rHi = N /\ rEHi = M)
====

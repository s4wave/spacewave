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
\* when they come from another author.
\*
\* The Cloud refuses a whole operation batch over its caps with
\* pending_operations_limit, and the device keeps the batch and posts it
\* again (sync.go retries the failed flush; the Cloud skips operations it
\* already holds). A batch is never larger than Cap (cloudOpsBodyLimit is
\* 256 KiB against a 4 MiB per author cap), so a refused batch fits once a
\* checkpoint drains the Cloud. D's sync snapshot carries at most Cap of its
\* chain past the checkpoint (state.go PeerSnapshot), so it fits the sync
\* frame however far D wrote offline. A peer merges the snapshot's checkpoint
\* first and then, per author in chain order, takes the longest prefix of the
\* new operations its caps admit; MergeSnapshot models both trims as one.
\* D learns what R ordered (the Cloud change log, or the peer's snapshot)
\* after checking the pulled state against the caps, and its
\* checkpointer covers the ordered prefix. Publishing that checkpoint lets R
\* drop the covered operations and accept more.
\*
\* The invariant this spec guards: no local write is refused because of the
\* byte caps (NoLostWrite), while R never holds more than its caps admit
\* (RemoteCap). Once D stays online, every write reaches R (AllPublished).
\*
\* Outside the model: MaxOperations, a count cap that still refuses a write
\* and stops a merge; operation sizes, which the units abstract; other
\* writers' chains beyond the receiver's own POwn, and their causal links,
\* which can hold the total cap on authors whose operations wait on a refused
\* one; roster acknowledgments and key epochs, which the checkpointer's
\* stability waits on; sneakernet packs, which carry the writer's whole state
\* and are merged like a sync snapshot, so an import over the caps takes a
\* prefix and the CLI fails, keeping the source for a later pack.
EXTENDS Naturals
CONSTANTS N, Cap, TotalCap, Batch, POwn, Topology
VARIABLES made, local, lost, ck, rHi, rCk, seen, online
vars == <<made, local, lost, ck, rHi, rCk, seen, online>>

Min(a, b) == IF a < b THEN a ELSE b
Max(a, b) == IF a > b THEN a ELSE b

\* OthersPending is what R's total cap counts besides D's pending operations:
\* the receiver's own writes are exempt.
OthersPending == 0

\* Admits reports whether R's caps admit holding D's chain through hi with
\* its checkpoint at c.
Admits(hi, c) == /\ hi - c <= Cap
                 /\ hi - c + OthersPending <= TotalCap

TypeOK == /\ made \in 0..N /\ local \in 0..N /\ lost \in 0..N
          /\ ck \in 0..N /\ rHi \in 0..N /\ rCk \in 0..N /\ seen \in 0..N
          /\ online \in BOOLEAN

Init == /\ made = 0 /\ local = 0 /\ lost = 0
        /\ ck = 0 /\ rHi = 0 /\ rCk = 0 /\ seen = 0
        /\ online = FALSE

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

\* Connect and Disconnect move D between online and offline.
Connect == /\ ~online
           /\ online' = TRUE
           /\ UNCHANGED <<made, local, lost, ck, rHi, rCk, seen>>
Disconnect == /\ online
              /\ online' = FALSE
              /\ UNCHANGED <<made, local, lost, ck, rHi, rCk, seen>>

\* PostCheckpoint publishes D's checkpoint to the Cloud ahead of the batches,
\* which drops the operations it covers there.
PostCheckpoint == /\ Topology = "cloud"
                  /\ online
                  /\ rCk < ck
                  /\ rCk' = ck
                  /\ UNCHANGED <<made, local, lost, ck, rHi, seen, online>>

\* PostBatch posts the next batch of D's pending operations. The Cloud holds
\* the whole batch or refuses it with pending_operations_limit, and D keeps
\* the batch either way until the Cloud acknowledges it.
PostBatch == /\ Topology = "cloud"
             /\ online
             /\ rHi < local
             /\ LET hi == rHi + Min(Batch, local - rHi)
                IN rHi' = IF Admits(hi, rCk) THEN hi ELSE rHi
             /\ UNCHANGED <<made, local, lost, ck, rCk, seen, online>>

\* Merged is the end of D's chain the peer holds after merging D's snapshot
\* with checkpoint c: the longest prefix of D's new operations its caps admit.
Merged(c) == LET base == Max(rHi, c)
                 ok == {h \in base..local : Admits(h, c)}
             IN IF ok = {} THEN base ELSE CHOOSE h \in ok : \A g \in ok : g <= h

\* MergeSnapshot is the peer merging D's snapshot: the checkpoint first, then
\* the operations Merged admits, refusing the rest without failing the merge.
MergeSnapshot == /\ Topology = "p2p"
                 /\ online
                 /\ rCk < ck \/ rHi < local
                 /\ LET c == Max(rCk, ck)
                    IN /\ rCk' = c
                       /\ rHi' = Merged(c)
                 /\ UNCHANGED <<made, local, lost, ck, seen, online>>

\* Learn is D pulling what R ordered. D checks the pulled state against the
\* caps, which R's own checks keep it within.
Learn == /\ online
         /\ seen < rHi
         /\ Admits(rHi, rCk)
         /\ seen' = rHi
         /\ UNCHANGED <<made, local, lost, ck, rHi, rCk, online>>

\* Checkpoint covers the ordered prefix D has learned.
Checkpoint == /\ ck < seen
              /\ ck' = seen
              /\ UNCHANGED <<made, local, lost, rHi, rCk, seen, online>>

Next == \/ Write \/ Connect \/ Disconnect
        \/ PostCheckpoint \/ PostBatch \/ MergeSnapshot
        \/ Learn \/ Checkpoint

Spec == Init /\ [][Next]_vars
FairSpec == /\ Spec
            /\ WF_vars(Write)
            /\ WF_vars(PostCheckpoint) /\ WF_vars(PostBatch)
            /\ WF_vars(MergeSnapshot) /\ WF_vars(Learn)
            /\ WF_vars(Checkpoint)

\* NoLostWrite: every write D made is in its local state.
NoLostWrite == /\ lost = 0
               /\ local = made

\* RemoteCap: R never holds more of D's pending operations than its caps
\* admit, and holds only operations D wrote.
RemoteCap == /\ Admits(rHi, rCk)
             /\ rHi <= local
             /\ rCk <= ck

\* AllPublished: once D stays online, R holds every write.
AllPublished == (<>[]online) => <>(rHi = N)
====

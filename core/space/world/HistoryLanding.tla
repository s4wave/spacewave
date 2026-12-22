---- MODULE HistoryLanding ----
\* When the pages of a landed World may leave memory. Each operation replaces
\* the page of one slot, so neighboring Worlds share the other pages. A page is
\* kept in memory from the operation that writes it. Landing a World stores the
\* kept pages it reaches and holds it under a history root. A trim, gathered
\* and landed in two steps, moves the base root, holds every World that was live
\* at the gather and releases the others. The collector frees a stored page
\* once no held World reaches it.
\* Callers: Adapter.Root and writeCursor (Land), Adapter.trimInBackground
\* (Gather, Trim), Adapter.sweep (Sweep), a World snapshot (Open, Close), the
\* reset of the replay payloads root (LandPayload, DropPayload) and the Volume
\* collector (Collect).
\* Forget selects the rule. "none" keeps a page while any kept World
\* references it. "history" forgets the pages of a World that lands under a
\* history root. "any" also forgets those that land under a root that may move
\* off on its own, which loses them.
EXTENDS Naturals
CONSTANTS MaxOps, Forget
VARIABLES n, w1, w2, base, hist, readers, kept, stored, payload,
          gathered, gHeld, gLive, gBase
vars == <<n, w1, w2, base, hist, readers, kept, stored, payload,
          gathered, gHeld, gLive, gBase>>

\* A page is the operation that wrote it. World i has page w1[i] in the first
\* slot and page w2[i] in the second.
Ops == 0..MaxOps
Pages(i) == {<<1, w1[i]>>, <<2, w2[i]>>}
Reach(S) == {<<1, w1[i]>> : i \in S} \cup {<<2, w2[i]>> : i \in S}

\* The Worlds above the base stay live, and so do those a reader holds.
Live == {i \in Ops : i >= base /\ i <= n} \cup readers
HeldWorlds == hist \cup {base}
HeldPages == Reach(HeldWorlds) \cup payload

Init == /\ n = 0 /\ base = 0 /\ hist = {} /\ readers = {}
        /\ w1 = [i \in Ops |-> 0] /\ w2 = [i \in Ops |-> 0]
        /\ kept = {} /\ stored = {<<1, 0>>, <<2, 0>>} /\ payload = {}
        /\ gathered = FALSE /\ gHeld = {} /\ gLive = {} /\ gBase = 0

\* An operation replaces one page of the head World.
Write(slot) ==
    /\ n < MaxOps
    /\ n' = n + 1
    /\ w1' = [w1 EXCEPT ![n + 1] = IF slot = 1 THEN n + 1 ELSE w1[n]]
    /\ w2' = [w2 EXCEPT ![n + 1] = IF slot = 2 THEN n + 1 ELSE w2[n]]
    /\ kept' = kept \cup {<<slot, n + 1>>}
    /\ UNCHANGED <<base, hist, readers, stored, payload, gathered, gHeld, gLive, gBase>>

\* A reader opens the head World, and closes any.
Open == /\ readers' = readers \cup {n} /\ readers' # readers
        /\ UNCHANGED <<n, w1, w2, base, hist, kept, stored, payload, gathered, gHeld, gLive, gBase>>
Close == /\ readers # {}
         /\ \E i \in readers : readers' = readers \ {i}
         /\ UNCHANGED <<n, w1, w2, base, hist, kept, stored, payload, gathered, gHeld, gLive, gBase>>

\* A checkpoint or cursor store lands the World after an operation.
Land == \E i \in Ops :
    /\ i > base /\ i <= n /\ i \notin hist
    /\ hist' = hist \cup {i}
    /\ stored' = stored \cup (Pages(i) \cap kept)
    /\ kept' = IF Forget = "none" THEN kept ELSE kept \ Pages(i)
    /\ UNCHANGED <<n, w1, w2, base, readers, payload, gathered, gHeld, gLive, gBase>>

\* A payload root lands the newest page of the head on its own, and moves off.
LandPayload ==
    /\ payload = {} /\ n > base
    /\ payload' = Pages(n) \cap kept /\ payload' # {}
    /\ stored' = stored \cup payload'
    /\ kept' = IF Forget = "any" THEN kept \ payload' ELSE kept
    /\ UNCHANGED <<n, w1, w2, base, hist, readers, gathered, gHeld, gLive, gBase>>
DropPayload ==
    /\ payload # {} /\ payload' = {}
    /\ UNCHANGED <<n, w1, w2, base, hist, readers, kept, stored, gathered, gHeld, gLive, gBase>>

\* An install adopts a held World as the base and gathers a trim. The adopted
\* World stays held by its history until the trim lands. A newer trim replaces
\* one that has not landed.
Gather == \E i \in hist :
    /\ i > base /\ (gathered => i > gBase)
    /\ gathered' = TRUE /\ gBase' = i /\ gHeld' = hist
    /\ gLive' = {j \in Ops : j >= i /\ j <= n} \cup readers
    /\ UNCHANGED <<n, w1, w2, base, hist, readers, kept, stored, payload>>

\* The trim lands: one move holds the Worlds live at the gather, releases the
\* others the gather saw held and moves the base.
Trim ==
    /\ gathered /\ gathered' = FALSE
    /\ base' = gBase
    /\ hist' = (hist \ (gHeld \ gLive)) \cup gLive
    /\ stored' = stored \cup (Reach(gLive) \cap kept)
    /\ kept' = IF Forget = "none" THEN kept ELSE kept \ Reach(gLive)
    /\ UNCHANGED <<n, w1, w2, readers, payload, gHeld, gLive, gBase>>

\* A sweep forgets the kept pages no live World reaches.
Sweep == /\ kept' = kept \cap Reach(Live \cup IF gathered THEN gLive ELSE {})
         /\ kept' # kept
         /\ UNCHANGED <<n, w1, w2, base, hist, readers, stored, payload, gathered, gHeld, gLive, gBase>>

\* The collector frees a page nothing holds.
Collect == /\ stored \ HeldPages # {}
           /\ \E p \in stored \ HeldPages : stored' = stored \ {p}
           /\ UNCHANGED <<n, w1, w2, base, hist, readers, kept, payload, gathered, gHeld, gLive, gBase>>

Next == Write(1) \/ Write(2) \/ Open \/ Close \/ Land \/ LandPayload
        \/ DropPayload \/ Gather \/ Trim \/ Sweep \/ Collect

Spec == Init /\ [][Next]_vars

\* Every page of a live World is in memory or stored.
LiveReadable == \A i \in Live : Pages(i) \subseteq (kept \cup stored)

\* A held World is stored whole.
HeldWhole == \A i \in HeldWorlds : Pages(i) \subseteq stored
====

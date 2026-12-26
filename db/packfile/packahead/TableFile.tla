------------------------------ MODULE TableFile ------------------------------
\* The file that hands a Log's location table to the next process.
\*
\* table-file.go and packtable/file.go implement it. The table lives in a mapped
\* file from the start. A clean Close ends the file with the packs the table
\* covers and a checksum. Open cuts that end off before it uses the table, so one
\* Close hands over to one Open. Open adopts the table only when the file has an
\* end, the boot is the same, and the file names exactly the finalized packs in
\* the directory. Otherwise it fills a new table from the packs.
\*
\* Modeled: a write, a finalize, an upload, the two steps of an eviction, a
\* Close in three steps, a crash between any two steps, a power loss that keeps
\* any content, and a run of an older build that changes the
\* packs and leaves the file. Left out: a removed value, which an Open that
\* fills the table finds again and one that adopts it does not. Both are safe,
\* since the caller freed it.
EXTENDS Naturals, FiniteSets
CONSTANTS Keys, Packs, MaxRuns
VARIABLES up, old, disk, holds, remote, table, ended, kept, keptPacks, sameBoot,
          acked, runs
vars == <<up, old, disk, holds, remote, table, ended, kept, keptPacks, sameBoot,
          acked, runs>>

Empty == [k \in Keys |-> 0]
Finals == {p \in Packs : disk[p] = "final"}
OnDisk == {p \in Packs : disk[p] \in {"open", "final"}}

Init == /\ up = "down" /\ old = FALSE /\ disk = [p \in Packs |-> "none"]
        /\ holds = [p \in Packs |-> {}] /\ remote = {} /\ table = Empty
        /\ ended = FALSE /\ kept = Empty /\ keptPacks = {} /\ sameBoot = TRUE
        /\ acked = {} /\ runs = 0

\* Open recovers the packs a crash left unfinalized, then adopts or fills. The
\* recovered packs load their entries either way.
Filled == {t \in [Keys -> {0} \cup OnDisk] :
             \A k \in Keys : IF \E p \in OnDisk : k \in holds[p]
                             THEN t[k] # 0 /\ k \in holds[t[k]] ELSE t[k] = 0}
Adopted == [k \in Keys |->
              IF \E p \in OnDisk \ Finals : k \in holds[p]
              THEN CHOOSE p \in OnDisk \ Finals : k \in holds[p] ELSE kept[k]]
CanAdopt == /\ ended /\ sameBoot /\ keptPacks = Finals
Open(b) == /\ up = "down" /\ runs < MaxRuns /\ up' = "up" /\ runs' = runs + 1
           /\ old' = b
           /\ IF ~b /\ CanAdopt THEN table' = Adopted ELSE table' \in Filled
           /\ ended' = IF b THEN ended ELSE FALSE
           /\ disk' = [p \in Packs |-> IF disk[p] = "open" THEN "final" ELSE disk[p]]
           /\ UNCHANGED <<holds, remote, kept, keptPacks, sameBoot, acked>>

\* Append writes and syncs a value, locates it, and returns. It writes nothing
\* when the table already locates the key.
Write(k, p) == /\ up = "up" /\ k \notin acked /\ acked' = acked \cup {k}
               /\ IF table[k] # 0
                  THEN p = table[k] /\ UNCHANGED <<disk, holds, table>>
                  ELSE /\ disk[p] \in {"none", "open"}
                       /\ \A q \in Packs : q < p => disk[q] \in {"final", "gone"}
                       /\ disk' = [disk EXCEPT ![p] = "open"]
                       /\ holds' = [holds EXCEPT ![p] = @ \cup {k}]
                       /\ table' = [table EXCEPT ![k] = p]
               /\ UNCHANGED <<up, old, remote, ended, kept, keptPacks, sameBoot, runs>>
Finalize(p) == /\ up = "up" /\ disk[p] = "open"
               /\ disk' = [disk EXCEPT ![p] = "final"]
               /\ UNCHANGED <<up, old, holds, remote, table, ended, kept, keptPacks, sameBoot, acked, runs>>
Upload(p) == /\ up = "up" /\ disk[p] = "final" /\ p \notin remote
             /\ remote' = remote \cup {p}
             /\ UNCHANGED <<up, old, disk, holds, table, ended, kept, keptPacks, sameBoot, acked, runs>>
\* An eviction unlinks the pack, then drops its entries.
Unlink(p) == /\ up = "up" /\ p \in remote /\ disk[p] = "final"
             /\ disk' = [disk EXCEPT ![p] = "gone"]
             /\ UNCHANGED <<up, old, holds, remote, table, ended, kept, keptPacks, sameBoot, acked, runs>>
Forget(p) == /\ up = "up" /\ disk[p] = "gone" /\ \E k \in Keys : table[k] = p
             /\ table' = [k \in Keys |-> IF table[k] = p THEN 0 ELSE table[k]]
             /\ UNCHANGED <<up, old, disk, holds, remote, ended, kept, keptPacks, sameBoot, acked, runs>>

\* Close waits for the evictions in progress and stops the writers. Then it
\* drops the entries of the packs the next Open recovers, writes the state, and
\* completes the end with its checksum. An older build does none of the last three.
Stop == /\ up = "up" /\ \A k \in Keys : table[k] # 0 => disk[table[k]] # "gone"
        /\ up' = IF old THEN "down" ELSE "closing"
        /\ UNCHANGED <<old, disk, holds, remote, table, ended, kept, keptPacks, sameBoot, acked, runs>>
SaveState == /\ up = "closing" /\ up' = "saved"
             /\ kept' = [k \in Keys |->
                           IF table[k] # 0 /\ disk[table[k]] = "open"
                           THEN 0 ELSE table[k]]
             /\ keptPacks' = Finals /\ sameBoot' = TRUE
             /\ UNCHANGED <<old, disk, holds, remote, table, ended, acked, runs>>
WriteEnd == /\ up = "saved" /\ up' = "down" /\ ended' = TRUE
            /\ UNCHANGED <<old, disk, holds, remote, table, kept, keptPacks, sameBoot, acked, runs>>

\* A Log changes the mapped file as it runs, so the entries of a file it did not
\* close may be from before or after any change, or missing.
Torn == {t \in [Keys -> {0} \cup Packs] :
           \A k \in Keys : t[k] \in {0, kept[k], table[k]}}
Crash == /\ up \in {"up", "closing", "saved"} /\ up' = "down"
         /\ IF old THEN kept' = kept ELSE kept' \in Torn
         /\ UNCHANGED <<old, disk, holds, remote, table, ended, keptPacks, sameBoot, acked, runs>>
\* A machine that restarts keeps synced packs. The Log has synced every value it
\* acknowledged, but nobody syncs the table's file. sameBoot says whether this
\* boot is the one the file's state names.
PowerLoss == /\ sameBoot /\ up' = "down" /\ sameBoot' = FALSE
             /\ kept' \in [Keys -> {0} \cup Packs]
             /\ UNCHANGED <<old, disk, holds, remote, table, ended, keptPacks, acked, runs>>

Next == \/ \E b \in BOOLEAN : Open(b)
        \/ \E k \in Keys, p \in Packs : Write(k, p)
        \/ \E p \in Packs : Finalize(p) \/ Upload(p) \/ Unlink(p) \/ Forget(p)
        \/ Stop \/ SaveState \/ WriteEnd \/ Crash \/ PowerLoss
        \/ (runs = MaxRuns /\ UNCHANGED vars)
Spec == Init /\ [][Next]_vars

\* Every entry names a pack that held the value, since a write skips a value the
\* table locates. Between its two steps an eviction's pack is gone but uploaded.
EntryIsHeld == up = "up" => \A k \in Keys : table[k] # 0 =>
                 /\ k \in holds[table[k]]
                 /\ disk[table[k]] = "gone" => table[k] \in remote
\* Every acknowledged value is located here, or a remote holds it.
AckedFound == up = "up" => \A k \in acked :
                table[k] # 0 \/ \E p \in remote : k \in holds[p]
\* A start never finds an entry of a pack that is gone.
Opens == [][up = "down" /\ up' = "up" =>
              \A k \in Keys : table'[k] # 0 => disk'[table'[k]] = "final"]_vars
=============================================================================

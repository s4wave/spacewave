---- MODULE OperationGroup ----
\* How opQueue.execute writes the operations that wait while a state write runs
\* with one state write. The admissions wait in order, each built on the World
\* of the one before it. The queue takes up to Max of them, lands their root
\* moves, has the SharedObject sign them one after another onto a private copy
\* of the state, and writes that copy once. A lone operation is a group of one.
\*
\* An operation that cannot be signed is left out and fails alone, except that
\* one built on it then cannot name its base and fails too, in this group or a
\* later one. The state write
\* stores the whole copy or none of it. Its outcome can be unknown, and then
\* every operation in it is reported unknown. A crash ends the run: storage
\* keeps what was written, and the reports that were not made are never made.
\*
\* Callers: opQueue.execute (Take, LandMoves, Report), SOHost.AddLocalOperations
\* and signGrouped (Sign, Refuse, Write), rootMoveQueue.landFor (LandMoves),
\* which RootMoveQueue.tla models in full.
EXTENDS Naturals, Sequences, FiniteSets
CONSTANTS Ops, Max

\* The rules as switches, so the mutants show each is needed. ReceiptFirst
\* publishes an operation's identity before adding it to the copy. NameBase
\* refuses an operation whose base was not signed. SharedUnknown reports an
\* unknown outcome for the whole group. LandFirst writes no operation whose
\* moves were dropped.
ReceiptFirst == TRUE
NameBase == TRUE
SharedUnknown == TRUE
LandFirst == TRUE

VARIABLES waiting, group, copy, held, disk, report, writes, step
vars == <<waiting, group, copy, held, disk, report, writes, step>>

Range(s) == {s[i] : i \in 1..Len(s)}
Min(a, b) == IF a < b THEN a ELSE b

TypeOK == /\ disk \subseteq 1..Ops /\ held \subseteq 1..Ops
          /\ report \in [1..Ops -> {"none", "stored", "failed", "unknown"}]
          /\ step \in {"idle", "land", "sign", "report", "crashed"}

\* disk is the stored operations. copy is the signed operations of the group,
\* and group those not yet signed. held marks an operation whose root moves
\* landed. writes counts the state writes that held an operation.
Init == /\ waiting = [i \in 1..Ops |-> i] /\ group = <<>> /\ copy = {}
        /\ held = {} /\ disk = {} /\ step = "idle"
        /\ report = [i \in 1..Ops |-> "none"] /\ writes = [i \in 1..Ops |-> 0]

Take == /\ step = "idle" /\ waiting # <<>>
        /\ \E n \in 1..Min(Max, Len(waiting)) :
             /\ group' = SubSeq(waiting, 1, n)
             /\ waiting' = SubSeq(waiting, n + 1, Len(waiting))
        /\ copy' = {} /\ step' = "land"
        /\ UNCHANGED <<held, disk, report, writes>>

\* The moves land up to some operation of the group. A refused landing drops
\* every later move, and fails the operations that made them.
LandMoves == /\ step = "land" /\ step' = "sign"
             /\ \E n \in 0..Len(group) :
                  LET kept == SubSeq(group, 1, n)
                      lost == Range(group) \ Range(kept)
                  IN /\ held' = held \cup Range(kept)
                     /\ group' = IF LandFirst THEN kept ELSE group
                     /\ report' = [i \in 1..Ops |->
                          IF LandFirst /\ i \in lost THEN "failed" ELSE report[i]]
             /\ UNCHANGED <<waiting, copy, disk, writes>>

\* An operation can name its base once the base is signed in this group or was
\* stored by an earlier one. expectWrite refuses it when its base failed or its
\* outcome is unknown.
Based(i) == IF i = 1 THEN TRUE ELSE i - 1 \in copy \/ report[i - 1] = "stored"

Sign == /\ step = "sign" /\ group # <<>>
        /\ NameBase => Based(Head(group))
        /\ copy' = copy \cup {Head(group)} /\ group' = Tail(group)
        /\ UNCHANGED <<waiting, held, disk, report, writes, step>>

\* The operation cannot be encoded, signed or identified.
Refuse == /\ step = "sign" /\ group # <<>>
          /\ report' = [report EXCEPT ![Head(group)] = "failed"]
          /\ copy' = IF ReceiptFirst THEN copy ELSE copy \cup {Head(group)}
          /\ group' = Tail(group)
          /\ UNCHANGED <<waiting, held, disk, writes, step>>

\* One write stores the copy or nothing, and reports what storage shows, or
\* that it cannot tell.
Write == /\ step = "sign" /\ group = <<>> /\ step' = "idle"
         /\ \E stored \in BOOLEAN, known \in BOOLEAN :
              /\ disk' = IF stored THEN disk \cup copy ELSE disk
              /\ report' = [i \in 1..Ops |->
                   IF i \notin copy \/ report[i] # "none" THEN report[i]
                   ELSE IF ~known THEN
                     IF SharedUnknown \/ \A j \in copy : j <= i THEN "unknown" ELSE "failed"
                   ELSE IF stored THEN "stored" ELSE "failed"]
         /\ writes' = [i \in 1..Ops |-> IF i \in copy THEN writes[i] + 1 ELSE writes[i]]
         /\ copy' = {}
         /\ UNCHANGED <<waiting, group, held>>

\* A crash inside the write leaves the copy stored or not.
Crash == /\ step # "crashed" /\ step' = "crashed"
         /\ disk' \in IF step = "sign" /\ group = <<>> THEN {disk, disk \cup copy} ELSE {disk}
         /\ UNCHANGED <<waiting, group, copy, held, report, writes>>

Next == Take \/ LandMoves \/ Sign \/ Refuse \/ Write \/ Crash
\* An empty queue waits for the next admission.
Done == step = "crashed" \/ (step = "idle" /\ waiting = <<>>)
Spec == Init /\ [][Next \/ (Done /\ UNCHANGED vars)]_vars

\* A report is true: a stored write is in storage and a failed one is not.
ReportsHold == \A i \in 1..Ops : /\ report[i] = "stored" => i \in disk
                                 /\ report[i] = "failed" => i \notin disk

\* A stored operation's root moves landed before it.
StoredHeld == disk \subseteq held

\* A stored operation's base is stored.
StoredOnBase == \A i \in disk : i = 1 \/ i - 1 \in disk

\* No operation is written twice.
WrittenOnce == \A i \in 1..Ops : writes[i] <= 1

\* A crash or an unknown outcome leaves all of a group or none of it.
WholeGroup == [][disk' # disk => disk' = disk \cup copy]_vars
====

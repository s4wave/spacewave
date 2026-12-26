---- MODULE CheckpointerMerge ----
\* Three Devices, W, C and O, share one local Space, listed in that order. No
\* server orders their config changes, so Devices that change the config apart
\* merge it (config-merge.go, host-merge.go). C and O are owners. W starts off
\* the roster, as a writer or, in the other starts, as an owner.
\*
\* The checkpointer is the first owner on the roster: W once it is an owner on
\* the roster, and C otherwise. Two that sign apart split the history for good.
\* OneLine says that never happens: of any two Devices, one holds every
\* checkpoint the other holds. Newest says why: a Device names the checkpointer
\* that the newest handover it holds named.
\*
\* log[d] is the config chain d holds, oldest record first. A record has its
\* kind, its signer and that signer's count, which identify it, the two fields
\* the checkpointer depends on after it, and for a merge the fork and the
\* records it absorbed. own says W is an owner, drop that the roster drops it.
\* line[d] is the checkpoints d holds, each named by its signer. count[d] is the
\* records d signed. rank stands for the hashes that decide between two chains
\* of one length.
\*
\* A merge can absorb one handover twice: an owner that still holds it, with a
\* change of its own on it, merges after another merge absorbed it and W gave
\* the checkpoints back. The rule every replica recomputes (Absorb) sees one
\* branch and cannot tell. The owner that merges can: Merged compares the
\* handovers of both chains and, when the rule would name the wrong Device,
\* ends its branch with "keep" records that lead the rule to the right one
\* (buildPeerMerge).
\*
\* Sync is atomic and may never run, which stands for a Device that is offline.
\* The model leaves out the checkpoint floor, which only refuses merges, lost
\* config records, and the removal of the checkpointer, which stays a person's
\* decision. MaxTouch bounds the settings changes, and MaxBack how often W gives
\* the checkpoints back.
EXTENDS Naturals, Sequences
CONSTANTS MaxLen, MaxLine, MaxTouch, MaxBack, Start
VARIABLES log, line, count, touched, back, rank, moves
vars == <<log, line, count, touched, back, rank, moves>>
Devices == {"W", "C", "O"}
Rec(k, by, n, own, drop) == [k |-> k, by |-> by, n |-> n, own |-> own, drop |-> drop, br |-> <<>>]
Genesis == Rec("genesis", "C", 0, Start # "writer", TRUE)

\* Start "writer" and "owner" say what W is while C checkpoints. In "absorbed" C
\* has handed the checkpoints to W, merged that handover into a chain of W, and
\* got them back. O holds the handover with a change of its own on it.
Hand == Rec("restore", "C", 1, TRUE, FALSE)
Back == Rec("back", "W", 2, TRUE, TRUE)
Returned == <<Genesis, Rec("touch", "W", 1, TRUE, TRUE),
 [k |-> "merge", by |-> "C", n |-> 4, own |-> TRUE, drop |-> FALSE, br |-> <<Hand>>, from |-> Genesis], Back>>
Init ==
 /\ line = [d \in Devices |-> <<>>] /\ touched = 0 /\ back = 0
 /\ rank \in {f \in [Devices -> 1..3]: \A d, e \in Devices: d # e => f[d] # f[e]}
 /\ IF Start = "absorbed"
    THEN /\ log = [d \in Devices |-> IF d = "O" THEN <<Genesis, Hand, Rec("touch", "O", 1, TRUE, FALSE)>> ELSE Returned]
         /\ count = [d \in Devices |-> IF d = "O" THEN 1 ELSE IF d = "W" THEN 2 ELSE 4]
         /\ moves = <<<<"C", 1>>, <<"W", 2>>>>
    ELSE /\ log = [d \in Devices |-> <<Genesis>>]
         /\ count = [d \in Devices |-> 0] /\ moves = <<>>

Last(s) == s[Len(s)]
Cfg(d) == Last(log[d])
Checkpointer(c) == IF c.own /\ ~c.drop THEN "W" ELSE "C"
Owns(d, c) == d # "W" \/ c.own

\* d signs the next record.
Change(d, k, own, drop) ==
 /\ Owns(d, Cfg(d)) /\ Len(log[d]) < MaxLen
 /\ LET next == Rec(k, d, count[d] + 1, own, drop)
    IN /\ log' = [log EXCEPT ![d] = Append(@, next)]
       /\ moves' = IF Checkpointer(next) = Checkpointer(Cfg(d)) THEN moves ELSE Append(moves, <<d, count[d] + 1>>)
 /\ count' = [count EXCEPT ![d] = @ + 1]
 /\ UNCHANGED <<line, rank>>
\* d changes a setting.
Touch(d) ==
 /\ touched < MaxTouch /\ touched' = touched + 1
 /\ Change(d, "touch", Cfg(d).own, Cfg(d).drop) /\ UNCHANGED back
\* d raises W. An owner other than the checkpointer drops it (keepCheckpointer).
Promote(d) ==
 /\ ~Cfg(d).own /\ d # "W"
 /\ Change(d, "promote", TRUE, IF d = "C" THEN Cfg(d).drop ELSE TRUE) /\ UNCHANGED <<touched, back>>
\* C returns W to the roster, which hands over the checkpoints of an owner W.
Restore == Cfg("C").drop /\ Change("C", "restore", Cfg("C").own, FALSE) /\ UNCHANGED <<touched, back>>
\* C drops a W that lags.
Drop ==
 /\ ~Cfg("C").drop /\ Checkpointer(Cfg("C")) = "C"
 /\ Change("C", "drop", Cfg("C").own, TRUE) /\ UNCHANGED <<touched, back>>
\* W gives the checkpoints back to C (DropFromSORoster).
GiveBack ==
 /\ back < MaxBack /\ back' = back + 1 /\ Checkpointer(Cfg("W")) = "W"
 /\ Change("W", "back", TRUE, TRUE) /\ UNCHANGED touched
\* The checkpointer d signs a checkpoint.
Sign(d) ==
 /\ Checkpointer(Cfg(d)) = d /\ Len(line[d]) < MaxLine
 /\ line' = [line EXCEPT ![d] = Append(@, d)] /\ UNCHANGED <<log, count, touched, back, rank, moves>>

IsPrefix(a, b) == Len(a) <= Len(b) /\ SubSeq(b, 1, Len(a)) = a
Longer(a, b) == IF Len(a) >= Len(b) THEN a ELSE b
Id(r) == <<r.by, r.n>>
\* The records of s and those its merges absorbed.
RECURSIVE Known(_)
Known(s) == {Id(s[i]): i \in 1..Len(s)} \cup UNION {Known(s[i].br): i \in 1..Len(s)}
\* The number of records a and b share.
Fork(a, b) == CHOOSE n \in 1..Len(a):
 /\ n <= Len(b) /\ Id(a[n]) = Id(b[n])
 /\ n = Len(a) \/ n = Len(b) \/ Id(a[n+1]) # Id(b[n+1])
\* MergeWins: the longer chain, then the lower hash, which rank stands for.
Wins(a, b) == Len(a) > Len(b) \/ (Len(a) = Len(b) /\ rank[Last(a).by] < rank[Last(b).by])

\* mergeConfigBranch: apply what each record of br changed since the one before
\* it, prev, onto r, and track which Device the checkpoints are with.
RECURSIVE Absorb(_, _, _, _)
Absorb(r, with, prev, br) ==
 IF br = <<>> THEN [own |-> r.own, drop |-> r.drop, with |-> with]
 ELSE LET next == br[1]
          field == [own |-> IF next.own # prev.own THEN next.own ELSE r.own,
                    drop |-> IF next.drop # prev.drop THEN next.drop ELSE r.drop]
          moved == IF Checkpointer(prev) = with THEN Checkpointer(next) ELSE with
      IN Absorb(field, moved, next, Tail(br))
\* pinCheckpointer: when the fields name another Device, W is dropped, or
\* returned.
Pin(m) == IF Checkpointer(m) = m.with THEN m.drop ELSE m.with = "C"

\* The handovers in chain s and in the branches its merges absorbed: the
\* records the checkpointer before them signed to move the checkpoints. A move
\* it did not sign is a "keep" record.
RECURSIVE Handovers(_, _)
Handovers(prev, s) ==
 LET before(i) == Checkpointer(IF i = 1 THEN prev ELSE s[i-1])
 IN {Id(s[i]): i \in {j \in 1..Len(s): s[j].k # "merge" /\ before(j) # Checkpointer(s[j]) /\ s[j].by = before(j)}}
    \cup UNION {Handovers(s[i].from, s[i].br): i \in {j \in 1..Len(s): s[j].k = "merge"}}

\* d merges its chain a, which shares n records with b, into b.
Merged(d, a, b, n) ==
 LET head == Last(b)
     ours == Checkpointer(Last(a))
     theirs == Checkpointer(head)
     branch == SubSeq(a, n+1, Len(a))
     plain == Absorb(head, theirs, a[n], branch)
     \* The Device the newest handover gave the checkpoints to. C signs one only
     \* after it holds the last one of W, and W likewise, so only one chain has
     \* a handover the other lacks.
     holder == IF Handovers(a[n], branch) \subseteq Known(b) THEN theirs ELSE ours
     keep(i, w) == Rec("keep", d, count[d] + i, TRUE, w = "C")
     fixed == IF holder = theirs THEN Append(branch, keep(1, theirs))
              ELSE branch \o <<keep(1, theirs), keep(2, ours)>>
     br == IF plain.with = holder THEN branch ELSE fixed
     m == Absorb(head, theirs, a[n], br)
 IN [k |-> "merge", by |-> d, n |-> count[d] + 3, own |-> m.own, drop |-> Pin(m), br |-> br, from |-> a[n]]

\* d imports the state of s: it adopts a chain that holds its head, merges its
\* own branch into one that wins, and otherwise leaves the merge to s.
Import(d, s) ==
 /\ d # s
 /\ LET a == log[d]
        b == log[s]
        n == Fork(a, b)
        adopt == Id(Last(a)) \in Known(b)
        behind == Id(Last(b)) \in Known(a)
        merge == ~adopt /\ ~behind /\ Wins(b, a) /\ Owns(d, Last(b)) /\ Len(b) < MaxLen
    IN /\ adopt \/ merge \/ behind
       /\ log' = [log EXCEPT ![d] = IF adopt THEN b ELSE IF merge THEN Append(b, Merged(d, a, b, n)) ELSE a]
       /\ count' = [count EXCEPT ![d] = IF merge THEN @ + 3 ELSE @]
       /\ line' = [line EXCEPT ![d] = Longer(line[d], line[s])]
 /\ UNCHANGED <<touched, back, rank, moves>>

Next ==
 \/ Restore \/ Drop \/ GiveBack
 \/ \E d \in Devices: Touch(d) \/ Promote(d) \/ Sign(d) \/ \E s \in Devices: Import(d, s)
Spec == Init /\ [][Next]_vars

OneLine == \A d, e \in Devices: IsPrefix(line[d], line[e]) \/ IsPrefix(line[e], line[d])
\* Each Device names the checkpointer that the newest handover it holds named.
\* moves lists the handovers in the order they were signed: C and W sign them in
\* turn, C first.
Newest == \A d \in Devices:
 LET held == {i \in 1..Len(moves): moves[i] \in Known(log[d])}
 IN Checkpointer(Cfg(d)) = IF held = {} THEN "C"
      ELSE LET last == CHOOSE i \in held: \A j \in held: j <= i
           IN IF moves[last][1] = "C" THEN "W" ELSE "C"
====

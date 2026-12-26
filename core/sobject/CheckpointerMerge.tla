---- MODULE CheckpointerMerge ----
\* Three Devices, W, C and O, share one local Space, listed in that order. No
\* server orders their config changes, so Devices that change the config apart
\* merge it (config-merge.go, host-merge.go). C and O are owners. W starts off
\* the roster, as a writer or, in the other starts, as an owner.
\*
\* The checkpointer is the first owner on the roster. Two that sign apart split
\* the history for good. OneLine says that never happens: of any two Devices,
\* one holds every checkpoint the other holds. Newest says why: a Device names
\* the checkpointer that the newest handover it holds named.
\*
\* log[d] is the config chain d holds, oldest record first. A record has its
\* kind, its signer and that signer's count, which identify it, the two fields
\* the checkpointer depends on after it, and for a merge the fork and the
\* records it absorbed. own says W is an owner, and drop is the set of Devices
\* the roster drops. line[d] is the checkpoints d holds, each named by its
\* signer. count[d] is the records d signed. moves lists the handovers in the
\* order they were signed, each with its signer, count and the Device it named.
\* rank stands for the hashes that decide between two chains of one length.
\*
\* A merge can absorb one handover twice: an owner that still holds it, with a
\* change of its own on it, merges after another merge absorbed it and W gave
\* the checkpoints back. The rule every replica recomputes (Absorb) sees one
\* branch and cannot tell. The owner that merges can: Merged compares the
\* handovers of both chains and, when the rule would name the wrong Device,
\* ends its branch with "keep" records that lead the rule to the right one
\* (buildPeerMerge). A "keep" record is an ordinary roster change, so one that
\* the checkpointer before it signed reads as a handover (Handovers). The owner
\* never signs such a record and leaves the merge to another owner instead. When
\* no other owner can merge, the Devices stay apart until one of them changes
\* the config again. The model does not check that they meet.
\*
\* Sync is atomic and may never run, which stands for a Device that is offline.
\* The model leaves out the checkpoint floor, which only refuses merges, lost
\* config records, a roster that drops O, and the removal of an owner, which
\* stays a person's decision. Holders are the Devices that may be given the
\* checkpoints. MaxTouch bounds the settings changes, and MaxMoves the
\* handovers.
EXTENDS Naturals, Sequences
CONSTANTS MaxLen, MaxLine, MaxTouch, MaxMoves, Holders, Start
VARIABLES log, line, count, touched, rank, moves
vars == <<log, line, count, touched, rank, moves>>
Devices == {"W", "C", "O"}
Rec(k, by, n, own, drop) == [k |-> k, by |-> by, n |-> n, own |-> own, drop |-> drop, br |-> <<>>]
Genesis == Rec("genesis", "C", 0, Start # "writer", {"W"})

\* Start "writer" and "owner" say what W is while C checkpoints. In "absorbed" C
\* has handed the checkpoints to W, merged that handover into a chain of W, and
\* got them back. O holds the handover with a change of its own on it.
Hand == Rec("restore", "C", 1, TRUE, {})
Back == Rec("give", "W", 2, TRUE, {"W"})
Returned == <<Genesis, Rec("touch", "W", 1, TRUE, {"W"}),
 [k |-> "merge", by |-> "C", n |-> 4, own |-> TRUE, drop |-> {}, br |-> <<Hand>>, from |-> Genesis], Back>>
Init ==
 /\ line = [d \in Devices |-> <<>>] /\ touched = 0
 /\ rank \in {f \in [Devices -> 1..3]: \A d, e \in Devices: d # e => f[d] # f[e]}
 /\ IF Start = "absorbed"
    THEN /\ log = [d \in Devices |-> IF d = "O" THEN <<Genesis, Hand, Rec("touch", "O", 1, TRUE, {})>> ELSE Returned]
         /\ count = [d \in Devices |-> IF d = "O" THEN 1 ELSE IF d = "W" THEN 2 ELSE 4]
         /\ moves = <<<<"C", 1, "W">>, <<"W", 2, "C">>>>
    ELSE /\ log = [d \in Devices |-> <<Genesis>>]
         /\ count = [d \in Devices |-> 0] /\ moves = <<>>

Last(s) == s[Len(s)]
Cfg(d) == Last(log[d])
Owns(d, c) == d # "W" \/ c.own
Checkpointer(c) == IF c.own /\ "W" \notin c.drop THEN "W" ELSE IF "C" \notin c.drop THEN "C" ELSE "O"
\* pinCheckpointer: return d to the roster and drop the owners listed before it.
Pin(c, d) == (c.drop \ {d}) \cup {e \in IF d = "W" THEN {} ELSE IF d = "C" THEN {"W"} ELSE {"W", "C"}: Owns(e, c)}

\* d signs the next record.
Change(d, k, own, drop) ==
 /\ Owns(d, Cfg(d)) /\ Len(log[d]) < MaxLen
 /\ LET next == Rec(k, d, count[d] + 1, own, drop)
        to == Checkpointer(next)
    IN /\ log' = [log EXCEPT ![d] = Append(@, next)]
       /\ to = Checkpointer(Cfg(d)) \/ Len(moves) < MaxMoves
       /\ moves' = IF to = Checkpointer(Cfg(d)) THEN moves ELSE Append(moves, <<d, count[d] + 1, to>>)
 /\ count' = [count EXCEPT ![d] = @ + 1]
 /\ UNCHANGED <<line, rank>>
\* d changes a setting.
Touch(d) ==
 /\ touched < MaxTouch /\ touched' = touched + 1
 /\ Change(d, "touch", Cfg(d).own, Cfg(d).drop)
\* d raises W. An owner other than the checkpointer drops it (keepCheckpointer).
Promote(d) ==
 /\ ~Cfg(d).own /\ d # "W"
 /\ LET with == Checkpointer(Cfg(d))
        next == [own |-> TRUE, drop |-> Cfg(d).drop]
    IN Change(d, "promote", TRUE, IF d = with \/ Checkpointer(next) = with THEN next.drop ELSE Pin(next, with))
 /\ UNCHANGED touched
\* The checkpointer d returns W to the roster, which hands over the checkpoints
\* to an owner W.
Restore(d) ==
 /\ "W" \in Cfg(d).drop /\ Checkpointer(Cfg(d)) = d
 /\ Change(d, "restore", Cfg(d).own, Cfg(d).drop \ {"W"}) /\ UNCHANGED touched
\* The checkpointer d drops a writer W that lags.
Drop(d) ==
 /\ "W" \notin Cfg(d).drop /\ Checkpointer(Cfg(d)) = d /\ d # "W"
 /\ Change(d, "drop", Cfg(d).own, Cfg(d).drop \cup {"W"}) /\ UNCHANGED touched
\* The checkpointer d gives the checkpoints to e (SetSORoster).
Give(d, e) ==
 /\ e \in Holders \ {d, "W"} /\ Checkpointer(Cfg(d)) = d
 /\ Change(d, "give", Cfg(d).own, Pin(Cfg(d), e)) /\ UNCHANGED touched
\* The checkpointer d signs a checkpoint.
Sign(d) ==
 /\ Checkpointer(Cfg(d)) = d /\ Len(line[d]) < MaxLine
 /\ line' = [line EXCEPT ![d] = Append(@, d)] /\ UNCHANGED <<log, count, touched, rank, moves>>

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
\* it, prev, onto r, and track which Device the checkpoints are with. When the
\* fields then name another Device, pin the tracked one.
RECURSIVE Absorb(_, _, _, _)
Absorb(r, with, prev, br) ==
 IF br = <<>> THEN [own |-> r.own, drop |-> IF Checkpointer(r) = with THEN r.drop ELSE Pin(r, with)]
 ELSE LET next == br[1]
          field == [own |-> IF next.own # prev.own THEN next.own ELSE r.own,
                    drop |-> (r.drop \ (prev.drop \ next.drop)) \cup (next.drop \ prev.drop)]
          moved == IF Checkpointer(prev) = with THEN Checkpointer(next) ELSE with
      IN Absorb(field, moved, next, Tail(br))

\* The handovers in chain s and in the branches its merges absorbed: the
\* records the checkpointer before them signed to move the checkpoints. The
\* kind of a record does not tell a "keep" record from another roster change,
\* only its signer does.
RECURSIVE Handovers(_, _)
Handovers(prev, s) ==
 LET before(i) == Checkpointer(IF i = 1 THEN prev ELSE s[i-1])
 IN {Id(s[i]): i \in {j \in 1..Len(s): s[j].k # "merge" /\ before(j) # Checkpointer(s[j]) /\ s[j].by = before(j)}}
    \cup UNION {Handovers(s[i].from, s[i].br): i \in {j \in 1..Len(s): s[j].k = "merge"}}

\* d merges its chain a, which shares n records with b, into b. ok is false
\* when d may not sign the "keep" records, which leaves the merge to another
\* owner.
Merged(d, a, b, n) ==
 LET head == Last(b)
     held == Last(a)
     ours == Checkpointer(held)
     theirs == Checkpointer(head)
     branch == SubSeq(a, n+1, Len(a))
     plain == Absorb(head, theirs, a[n], branch)
     cur == Checkpointer(plain)
     \* The Device the newest handover gave the checkpoints to. Each handover is
     \* signed by the Device the one before it named, so only one chain has a
     \* handover the other lacks. The rule decides if both do.
     holder == IF ours = theirs THEN ours
               ELSE IF Handovers(a[n], branch) \subseteq Known(b) THEN theirs
               ELSE IF Handovers(b[n], SubSeq(b, n+1, Len(b))) \subseteq Known(a) THEN ours
               ELSE cur
     keep(i, prev, to) == Rec("keep", d, count[d] + i, prev.own, Pin(prev, to))
     first == keep(1, held, cur)
     kept == IF cur = holder THEN <<>>
             ELSE IF cur = ours THEN <<keep(1, held, holder)>>
             ELSE <<first, keep(2, first, holder)>>
     br == branch \o kept
     m == Absorb(head, theirs, a[n], br)
     may == /\ Owns(d, held) /\ Owns(cur, held) /\ Owns(holder, held)
            /\ \A i \in 1..Len(kept): Checkpointer(IF i = 1 THEN held ELSE kept[i-1]) # d
 IN [ok |-> kept = <<>> \/ (may /\ Checkpointer(m) = holder),
     rec |-> [k |-> "merge", by |-> d, n |-> count[d] + 3, own |-> m.own, drop |-> m.drop, br |-> br, from |-> a[n]]]

\* d imports the state of s: it adopts a chain that holds its head, merges its
\* own branch into one that wins, and otherwise leaves the merge to another
\* owner.
Import(d, s) ==
 /\ d # s
 /\ LET a == log[d]
        b == log[s]
        n == Fork(a, b)
        adopt == Id(Last(a)) \in Known(b)
        behind == Id(Last(b)) \in Known(a)
        merge == /\ ~adopt /\ ~behind /\ Wins(b, a) /\ Owns(d, Last(b)) /\ Len(b) < MaxLen
                 /\ Merged(d, a, b, n).ok
    IN /\ adopt \/ merge \/ behind
       /\ log' = [log EXCEPT ![d] = IF adopt THEN b ELSE IF merge THEN Append(b, Merged(d, a, b, n).rec) ELSE a]
       /\ count' = [count EXCEPT ![d] = IF merge THEN @ + 3 ELSE @]
       /\ line' = [line EXCEPT ![d] = Longer(line[d], line[s])]
 /\ UNCHANGED <<touched, rank, moves>>

Next ==
 \E d \in Devices:
  \/ Touch(d) \/ Promote(d) \/ Restore(d) \/ Drop(d) \/ Sign(d)
  \/ \E e \in Devices: Give(d, e) \/ Import(d, e)
Spec == Init /\ [][Next]_vars

OneLine == \A d, e \in Devices: IsPrefix(line[d], line[e]) \/ IsPrefix(line[e], line[d])
\* Each Device names the checkpointer that the newest handover it holds named.
Newest == \A d \in Devices:
 LET known == Known(log[d])
     held == {i \in 1..Len(moves): <<moves[i][1], moves[i][2]>> \in known}
 IN Checkpointer(Cfg(d)) = IF held = {} THEN "C"
      ELSE moves[CHOOSE i \in held: \A j \in held: j <= i][3]
====

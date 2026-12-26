---- MODULE CheckpointerMerge ----
\* Three Devices, W, C and O, share one local Space, listed in that order. No
\* server orders their config changes, so Devices that change the config apart
\* merge it (config-merge.go, host-merge.go). C and O are owners. W starts as a
\* writer that C dropped from the roster.
\*
\* The checkpointer is the first owner on the roster: W once it is an owner on
\* the roster, and C otherwise. Two that sign apart split the history for good.
\* OneLine says that never happens: of any two Devices, one holds every
\* checkpoint the other holds.
\*
\* log[d] is the config chain d holds, oldest record first. A record has its
\* kind, a hash, the two fields the checkpointer depends on after it, and for a
\* merge the records it absorbed. own says W is an owner, drop that the roster
\* drops it. line[d] is the checkpoints d holds, each named by its signer.
\*
\* Sync is atomic and may never run, which stands for a Device that is offline.
\* The model leaves out the checkpoint floor, which only refuses merges, and two
\* steps only a person takes: the removal of the checkpointer, and the return of
\* the checkpoints from W to C. After such a return a merge is not safe: an
\* owner that still holds the first handover, with a change of its own on it, can
\* absorb that handover again.
EXTENDS Naturals, Sequences
CONSTANTS MaxLen, MaxLine
VARIABLES log, line
vars == <<log, line>>
Devices == {"W", "C", "O"}
Genesis == [k |-> "genesis", h |-> 0, own |-> FALSE, drop |-> TRUE, br |-> <<>>]

Init ==
 /\ log = [d \in Devices |-> <<Genesis>>] /\ line = [d \in Devices |-> <<>>]

Last(s) == s[Len(s)]
Cfg(d) == Last(log[d])
Checkpointer(c) == IF c.own /\ ~c.drop THEN "W" ELSE "C"
Owns(d, c) == d # "W" \/ c.own

\* d signs the next record.
Change(d, k, own, drop) ==
 /\ Owns(d, Cfg(d)) /\ Len(log[d]) < MaxLen
 /\ \E h \in 0..1:
     log' = [log EXCEPT ![d] = Append(@, [k |-> k, h |-> h, own |-> own, drop |-> drop, br |-> <<>>])]
 /\ UNCHANGED line
\* d changes a setting.
Touch(d) == Change(d, "touch", Cfg(d).own, Cfg(d).drop)
\* d raises W. An owner other than the checkpointer drops it (keepCheckpointer).
Promote(d) ==
 /\ ~Cfg(d).own /\ d # "W"
 /\ Change(d, "promote", TRUE, IF d = "C" THEN Cfg(d).drop ELSE TRUE)
\* C returns W to the roster, which hands over the checkpoints of an owner W.
Restore == Cfg("C").drop /\ Change("C", "restore", Cfg("C").own, FALSE)
\* C drops a W that lags.
Drop ==
 /\ ~Cfg("C").drop /\ Checkpointer(Cfg("C")) = "C"
 /\ Change("C", "drop", Cfg("C").own, TRUE)
\* The checkpointer d signs a checkpoint.
Sign(d) ==
 /\ Checkpointer(Cfg(d)) = d /\ Len(line[d]) < MaxLine
 /\ line' = [line EXCEPT ![d] = Append(@, d)] /\ UNCHANGED log

IsPrefix(a, b) == Len(a) <= Len(b) /\ SubSeq(b, 1, Len(a)) = a
Longer(a, b) == IF Len(a) >= Len(b) THEN a ELSE b
\* The number of records a and b share.
Fork(a, b) == CHOOSE n \in 1..Len(a):
 /\ n <= Len(b) /\ SubSeq(a, 1, n) = SubSeq(b, 1, n)
 /\ n = Len(a) \/ n = Len(b) \/ a[n+1] # b[n+1]
\* MergeWins: the longer chain, then the lower hash.
Wins(a, b) == Len(a) > Len(b) \/ (Len(a) = Len(b) /\ Last(a).h < Last(b).h)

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
Merge(head, prev, br) ==
 LET m == Absorb(head, Checkpointer(head), prev, br)
 IN [k |-> "merge", h |-> 0, own |-> m.own, drop |-> Pin(m), br |-> br]

\* Whether s holds the head of a: as a record, or absorbed by a merge.
Absorbed(a, s) == \E i \in 1..Len(s): s[i].br # <<>> /\ LET n == Len(a) - Len(s[i].br)
 IN n > 0 /\ n < i /\ SubSeq(a, 1, n) = SubSeq(s, 1, n) /\ SubSeq(a, n+1, Len(a)) = s[i].br

\* d imports the state of s: it adopts a chain that holds its head, merges its
\* own branch into one that wins, and otherwise leaves the merge to s.
Import(d, s) ==
 /\ d # s
 /\ LET a == log[d]
        b == log[s]
        n == Fork(a, b)
        adopt == IsPrefix(a, b) \/ Absorbed(a, b)
        merge == ~adopt /\ ~IsPrefix(b, a) /\ Wins(b, a) /\ Owns(d, Last(b)) /\ Len(b) < MaxLen
    IN /\ adopt \/ merge \/ IsPrefix(b, a)
       /\ log' = [log EXCEPT ![d] = IF adopt THEN b
            ELSE IF merge THEN Append(b, Merge(Last(b), a[n], SubSeq(a, n+1, Len(a)))) ELSE a]
       /\ line' = [line EXCEPT ![d] = Longer(line[d], line[s])]

Next ==
 \/ Restore \/ Drop
 \/ \E d \in Devices: Touch(d) \/ Promote(d) \/ Sign(d) \/ \E s \in Devices: Import(d, s)
Spec == Init /\ [][Next]_vars

OneLine == \A d, e \in Devices: IsPrefix(line[d], line[e]) \/ IsPrefix(line[e], line[d])
====

---- MODULE OwnerKeyRotation ----
\* Two Devices, a and b, own one local Space that c reads. No server orders
\* their config changes or their key epochs (owner-key-rotation.go,
\* key-exposure.go).
\*
\* One config has one issuer (checkKeyIssuer). The owner that signed the config
\* issues its key epochs, so two paired Devices can each replace the key after
\* a removal of their own. When no owner of the config signed it, as after a
\* quorum recovery, the checkpointer issues them (configHeadIssuer). A Device commits an epoch only
\* onto the state it planned from.
\*
\* Devices that change the config apart hold two configs with one sequence
\* number. Each config has its own range of epoch numbers and starts in it at
\* an offset from its hash (priorLocalEpoch). Two offsets can still be equal,
\* so a Device refuses a state that brings another key for a number it holds
\* (checkIncomingEpochs).
\*
\* A Device decides from its config records whether a removed reader holds the
\* newest key (KeyExposure), and encrypts nothing while one does. Records says
\* that a fresh answer is right, also after a merge.
\*
\* cfg[d] is the config d holds: its sequence number, signer, members and the
\* peers its history removed. hist[d] are the configs whose records d retains,
\* with those of a branch a merge absorbed. epochs[d] are the key epochs of d:
\* the number, the config it was issued under and the peers that hold the key.
\* A removed peer keeps the key. off[d] is the offset the hash of a config that
\* d signed gives, and off["r"] that of one the recovery key signed. Sync is atomic and may never run, which stands for a Device
\* that is offline.
\*
\* A Device stands for its storage identity and its Sessions together: a config
\* that one of them signed is by the Device. The model leaves out voters, whom
\* checkKeyIssuer refuses, a full epoch list and missing records, which never
\* count as fresh. A recovery happens at most once.
EXTENDS Naturals, FiniteSets
CONSTANTS MaxSeq
VARIABLES cfg, hist, epochs, plan, off
vars == <<cfg, hist, epochs, plan, off>>
Devices == {"a", "b"}
Range == 2
None == [sn |-> 0, by |-> "none", members |-> {}, gone |-> {}]
Genesis == [sn |-> 0, by |-> "a", members |-> {"a", "c"}, gone |-> {}]

Init ==
 /\ cfg = [d \in Devices |-> IF d = "a" THEN Genesis ELSE None]
 /\ hist = [d \in Devices |-> IF d = "a" THEN {Genesis} ELSE {}]
 /\ epochs = [d \in Devices |-> IF d = "a" THEN {[n |-> 0, under |-> Genesis, holders |-> {"a", "c"}]} ELSE {}]
 /\ plan = [d \in Devices |-> None]
 /\ off \in [Devices \cup {"r"} -> 0..Range-1]

Other(d) == IF d = "a" THEN "b" ELSE "a"
Owns(d) == d \in cfg[d].members
Newest(d) == IF epochs[d] = {} THEN [n |-> 0, under |-> None, holders |-> {}]
             ELSE CHOOSE e \in epochs[d]: \A f \in epochs[d]: f.n <= e.n

\* A reader of a config since the newest epoch's no longer reads.
Exposed(d) ==
 /\ cfg[d].sn # Newest(d).under.sn
 /\ \E h \in hist[d]: h.sn >= Newest(d).under.sn /\ ~(h.members \subseteq cfg[d].members)
\* The checkpointer: the first owner in participant order.
Checkpointer(c) == IF "a" \in c.members THEN "a" ELSE "b"
Issuer(c) == IF c.by \in c.members THEN c.by ELSE Checkpointer(c)
MayRotate(d) == Owns(d) /\ (cfg[d].members \cap Devices = {d} \/ Issuer(cfg[d]) = d)

\* d signs the next config, with members m and removed peers g.
Signed(d, m, g) == [sn |-> cfg[d].sn + 1, by |-> d, members |-> m, gone |-> g]
Change(d, next) ==
 /\ Owns(d) /\ cfg[d].sn < MaxSeq
 /\ cfg' = [cfg EXCEPT ![d] = next] /\ hist' = [hist EXCEPT ![d] = @ \cup {next}]
\* d changes a setting.
Touch(d) == Change(d, Signed(d, cfg[d].members, cfg[d].gone)) /\ UNCHANGED <<epochs, plan, off>>
\* d removes a peer on a build, or in a state, that keeps the key.
Remove(d, p) ==
 /\ p # d /\ p \in cfg[d].members
 /\ Change(d, Signed(d, cfg[d].members \ {p}, cfg[d].gone \cup {p}))
 /\ UNCHANGED <<epochs, plan, off>>
\* The recovery key signs the removal of p, or of no one, at d.
Recover(d, p) ==
 /\ p # d /\ \A h \in hist["a"] \cup hist["b"]: h.by # "r"
 /\ Change(d, [Signed(d, cfg[d].members \ {p}, cfg[d].gone \cup ({p} \cap cfg[d].members)) EXCEPT !.by = "r"])
 /\ UNCHANGED <<epochs, plan, off>>
\* a pairs b: it admits b, grants it the newest key, and b installs the state.
Pair ==
 /\ Owns("a") /\ cfg["b"] = None /\ cfg["a"].sn < MaxSeq
 /\ LET next == Signed("a", cfg["a"].members \cup {"b"}, cfg["a"].gone)
        granted == (epochs["a"] \ {Newest("a")}) \cup {[Newest("a") EXCEPT !.holders = @ \cup {"b"}]}
    IN /\ cfg' = [d \in Devices |-> next]
       /\ hist' = [d \in Devices |-> hist["a"] \cup {next}]
       /\ epochs' = [d \in Devices |-> granted]
 /\ UNCHANGED <<plan, off>>

\* The epochs of two states: an epoch both hold is held by the peers of both.
Same(e, f) == e.n = f.n /\ e.under = f.under
Merged(E, F) == {[e EXCEPT !.holders = @ \cup UNION {f.holders: f \in {g \in F: Same(e, g)}}]: e \in E}
                \cup {f \in F: \A e \in E: ~Same(e, f)}
Conflict(E, F) == \E e \in E, f \in F: e.n = f.n /\ e.under # f.under
\* to takes the state of from, whom it lists. The chain of the longer branch, or
\* of a at one length, wins, and the losing owner signs a merge onto it.
Wins(x, y) == x.sn > y.sn \/ (x.sn = y.sn /\ x.by = "a")
Sync(from, to) ==
 /\ from # to /\ from \in cfg[to].members /\ to \in cfg[from].members
 /\ ~Conflict(epochs[from], epochs[to])
 /\ \/ /\ cfg[from] \in hist[to] /\ UNCHANGED <<cfg, hist>>
    \/ /\ cfg[to] \in hist[from] /\ cfg[from] \notin hist[to]
       /\ cfg' = [cfg EXCEPT ![to] = cfg[from]] /\ hist' = [hist EXCEPT ![to] = hist[from]]
    \/ /\ cfg[to] \notin hist[from] /\ cfg[from] \notin hist[to] /\ Wins(cfg[from], cfg[to]) /\ cfg[from].sn < MaxSeq
       /\ LET gone == cfg[from].gone \cup cfg[to].gone
              merge == [sn |-> cfg[from].sn + 1, by |-> to, members |-> (cfg[from].members \cup cfg[to].members) \ gone, gone |-> gone]
          IN cfg' = [cfg EXCEPT ![to] = merge] /\ hist' = [hist EXCEPT ![to] = hist[from] \cup hist[to] \cup {merge}]
 /\ epochs' = [epochs EXCEPT ![to] = Merged(@, epochs[from])]
 /\ UNCHANGED <<plan, off>>

\* d plans an epoch under the config it holds, outside its host lock.
Next1(d) == LET start == cfg[d].sn * Range + off[cfg[d].by]
            IN IF start > Newest(d).n THEN start ELSE Newest(d).n + 1
Plan(d) ==
 /\ plan[d] = None /\ MayRotate(d) /\ Newest(d).under # cfg[d] /\ Next1(d) < (cfg[d].sn + 1) * Range
 /\ plan' = [plan EXCEPT ![d] = cfg[d]]
 /\ UNCHANGED <<cfg, hist, epochs, off>>
\* d commits the plan, or drops it when its state moved.
Commit(d) ==
 /\ plan[d] # None /\ plan' = [plan EXCEPT ![d] = None]
 /\ epochs' = IF plan[d] = cfg[d] /\ Newest(d).under # cfg[d]
              THEN [epochs EXCEPT ![d] = @ \cup {[n |-> Next1(d), under |-> cfg[d], holders |-> plan[d].members]}]
              ELSE epochs
 /\ UNCHANGED <<cfg, hist, off>>

Next ==
 \/ Pair
 \/ \E d \in Devices: Touch(d) \/ Plan(d) \/ Commit(d) \/ Sync(d, Other(d)) \/ \E p \in Devices \cup {"c"}: Remove(d, p) \/ Recover(d, p)
Spec == Init /\ [][Next]_vars /\ \A d \in Devices: WF_vars(Plan(d)) /\ WF_vars(Commit(d))

\* No Device holds two keys for one number.
OneKey == \A d \in Devices: \A e, f \in epochs[d]: e.n = f.n => e.under = f.under
\* Of the Devices that hold one config, exactly one issues its epochs.
OneIssuer == cfg["a"] = cfg["b"] => (MayRotate("a") # MayRotate("b"))
\* A key that counts as fresh is held by members only.
Records == \A d \in Devices: (Owns(d) /\ ~Exposed(d)) => Newest(d).holders \subseteq cfg[d].members
\* The issuer replaces an exposed key, unless its config moves on.
ExposureEnds == \A d \in Devices: (Exposed(d) /\ MayRotate(d)) ~> (~Exposed(d) \/ ~MayRotate(d))
====

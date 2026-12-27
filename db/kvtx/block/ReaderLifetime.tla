---- MODULE ReaderLifetime ----
\* The store advances from snapshot 1 to 2 by a commit and to 3 by a
\* restage. Two readers may open and discard in either order. Admission and
\* swap hold rmtx; releasing the previous snapshot happens after the swap.
\* Failure before a swap and repeated Discard are stuttering steps.
EXTENDS Naturals, FiniteSets
Readers == {"a", "b"}
Roots == 1..3
Stages == {1, 2}
Stage(r) == IF r < 3 THEN 1 ELSE 2
VARIABLES current, held, draining, refs, pins
vars == <<current, held, draining, refs, pins>>
Init ==
  /\ current = 1 /\ held = [i \in Readers |-> 0] /\ draining = {}
  /\ refs = [r \in Roots |-> IF r = 1 THEN 1 ELSE 0]
  /\ pins = [s \in Stages |-> IF s = 1 THEN 1 ELSE 0]
Open(i) ==
  /\ current # 0 /\ held[i] = 0
  /\ held' = [held EXCEPT ![i] = current]
  /\ refs' = [refs EXCEPT ![current] = @ + 1]
  /\ UNCHANGED <<current, draining, pins>>
Swap ==
  /\ current # 0
  /\ current' = IF current = 3 THEN 0 ELSE current + 1
  /\ draining' = draining \cup {current}
  /\ refs' = IF current' = 0 THEN refs ELSE [refs EXCEPT ![current'] = 1]
  /\ pins' = IF current' = 0 THEN pins ELSE [pins EXCEPT ![Stage(current')] = @ + 1]
  /\ UNCHANGED held
Drop(r) ==
  /\ refs' = [refs EXCEPT ![r] = @ - 1]
  /\ pins' = IF refs[r] = 1 THEN [pins EXCEPT ![Stage(r)] = @ - 1] ELSE pins
  /\ UNCHANGED current
Next ==
  \/ Swap
  \/ \E i \in Readers : Open(i)
  \/ \E i \in Readers : held[i] # 0 /\ Drop(held[i]) /\ held' = [held EXCEPT ![i] = 0] /\ UNCHANGED draining
  \/ \E r \in draining : Drop(r) /\ draining' = draining \ {r} /\ UNCHANGED held
  \/ current = 0 /\ UNCHANGED vars
RootOwners == \A r \in Roots : refs[r] = Cardinality({i \in Readers : held[i] = r}) +
              (IF current = r \/ r \in draining THEN 1 ELSE 0)
StageOwners == \A s \in Stages : pins[s] = Cardinality({r \in Roots : Stage(r) = s /\ refs[r] > 0})
====

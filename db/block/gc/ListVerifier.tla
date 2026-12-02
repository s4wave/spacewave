---- MODULE ListVerifier ----
\* records.go GetState is the one generation-proof boundary for every caller.
\* Earlier verifiers may leave Open, Sweeping or Settled, with any adoption
\* state. A retained unknown-field parent's short list omits a stored child.
\* A current mark is also reachable after an interrupted current walk, with
\* its front entry still pending. An uncertain read carries no evidence about
\* a block's refs, so it leaves a current mark as its writer wrote it and owes
\* only an unmarked list. held records the mark the walk read, for MarkKept.
\* Current settle and copied reopen preserve and invalidate the flip mark.
\* Counts are abstracted by adoption. Settle.tla covers their individual moves.
\* A certain read verifies the list by the union rule: the written list is
\* the old list, the typed refs, and each hash the block's bytes name whose
\* block the Volume holds. child is the old list's stored child C. typed and
\* named say whether C is in each set, and kept whether a marked list holds
\* C. wchild is W, a held block the bytes name that is in neither the old
\* list nor the typed refs, and wlisted says whether a marked list holds W.
\* A named hash the Volume does not hold has no block to free, so it is not
\* modeled. A read whose refs and bytes both miss C comes from a wrong
\* decoder, which may miss W as well, so an unmarked list whose old child
\* is in neither set is refused. A current mark the first Init case starts
\* with is one an earlier pass of the generation wrote, which held W.
EXTENDS Integers
CONSTANT Skip
VARIABLE s
vars == <<s>>
Current == 2
Marked == s.list = Current \/ Skip = "list"
Finished == s.visit = Current \/ Skip = "visit"
Complete == s.complete = Current \/ Skip = "run"
Writer == s.revision = Current /\ (s.gen = "open" \/ s.flip = Current)
Generation == IF Writer \/ Skip = s.gen
                THEN s.gen ELSE "open"
Adoption == IF Writer \/ Skip = s.gen
              THEN s.adoption ELSE "unadopted"

Init ==
  \E typed, named, wlisted \in BOOLEAN:
    \/ \E gen \in {"open", "sweeping", "settled"},
          adoption \in {"unadopted", "adopting", "adopted"},
          list \in {0, 1, Current}:
         s = [list |-> list, visit |-> 1, complete |-> 1, run |-> gen = "sweeping",
              front |-> FALSE, seeded |-> FALSE, walked |-> FALSE,
              skipped |-> FALSE, gen |-> gen, revision |-> 1,
              adoption |-> adoption, flip |-> 1, keep |-> FALSE, child |-> TRUE,
              held |-> FALSE, typed |-> typed, named |-> named, kept |-> TRUE,
              decoded |-> FALSE, wchild |-> TRUE, wlisted |-> wlisted \/ list = Current]
    \/ s = [list |-> Current, visit |-> 1, complete |-> 0, run |-> FALSE,
            front |-> TRUE, seeded |-> FALSE, walked |-> FALSE,
            skipped |-> FALSE, gen |-> "open", revision |-> Current,
            adoption |-> "adopted", flip |-> 0, keep |-> FALSE, child |-> TRUE,
            held |-> FALSE, typed |-> typed, named |-> named, kept |-> TRUE,
            decoded |-> FALSE, wchild |-> TRUE, wlisted |-> TRUE]

    \/ \E gen \in {"sweeping", "settled"}:
         s = [list |-> Current, visit |-> 1, complete |-> Current, run |-> FALSE,
              front |-> FALSE, seeded |-> FALSE, walked |-> FALSE,
              skipped |-> FALSE, gen |-> gen, revision |-> Current,
              adoption |-> "adopted", flip |-> Current, keep |-> TRUE, child |-> TRUE,
              held |-> FALSE, typed |-> typed, named |-> named, kept |-> TRUE,
              decoded |-> FALSE, wchild |-> TRUE, wlisted |-> TRUE]

\* A state write persists GetState's normalized generation and starts recount.
Recount ==
  /\ Adoption # "adopted"
  /\ s' = [s EXCEPT !.gen = Generation, !.revision = Current,
                     !.adoption = "adopted", !.keep = FALSE]

BuildRun ==
  /\ Generation = "open" /\ ~Complete
  /\ s' = [s EXCEPT !.run = ~Marked, !.complete = Current]

Seed ==
  /\ Generation = "open" /\ Complete /\ ~s.seeded
  /\ s' = [s EXCEPT !.front = @ \/ ~Marked, !.seeded = TRUE]

\* An uncertain read of the block: a current mark stays, and an unmarked
\* list keeps its children and is owed to the front and run.
Walk ==
  /\ Generation = "open" /\ ~s.walked /\ ~s.decoded
  /\ CASE Finished ->
         s' = [s EXCEPT !.walked = TRUE, !.skipped = TRUE]
    [] s.list = Current ->
         s' = [s EXCEPT !.walked = TRUE, !.held = TRUE]
    [] OTHER ->
         s' = [s EXCEPT !.list = -1, !.front = TRUE, !.run = TRUE,
                        !.walked = TRUE]

\* A certain read of the block, which a pass makes instead of Walk. It
\* unions its refs and held named hashes into a marked list, which keeps
\* every child it held and gains W. An unmarked list whose old child is in
\* either set marks with the same union; a refused one stays unmarked and
\* owed to the front and run.
Verify ==
  /\ Generation = "open" /\ ~Finished /\ ~s.walked /\ ~s.decoded
  /\ CASE s.list = Current ->
         s' = [s EXCEPT !.kept = @, !.wlisted = TRUE, !.decoded = TRUE]
    [] s.typed \/ s.named ->
         s' = [s EXCEPT !.list = Current, !.kept = TRUE,
                        !.wlisted = s.typed \/ s.named, !.decoded = TRUE]
    [] OTHER ->
         s' = [s EXCEPT !.list = -1, !.front = TRUE, !.run = TRUE,
                        !.decoded = TRUE]

Crash ==
  /\ s.seeded \/ s.walked \/ s.decoded
  /\ s' = [s EXCEPT !.seeded = FALSE, !.walked = FALSE, !.decoded = FALSE]

Flip ==
  /\ Generation = "open" /\ Adoption = "adopted"
  /\ Complete /\ s.seeded /\ ~s.front
  /\ s' = [s EXCEPT !.gen = "sweeping", !.revision = Current,
                     !.flip = Current, !.keep = TRUE]

\* Sweep and the ordinary Settled zero-holder free share the same state read.
\* A block with no holder in a marked list may be freed.
Free ==
  /\ Generation \in {"sweeping", "settled"} /\ Adoption = "adopted"
  /\ \/ /\ s.child /\ ~(s.list = Current /\ s.kept)
        /\ s' = [s EXCEPT !.child = FALSE]
     \/ /\ s.wchild /\ ~(s.list = Current /\ s.wlisted)
        /\ s' = [s EXCEPT !.wchild = FALSE]

\* An older writer preserves the unknown revision but writes its own proof.
\* Before revision fencing it can accept a carried run-completion entry;
\* neither form writes the distinct mark that a current flip requires. The
\* process lease runs it only after the current collector stops, so the
\* current pass's seed and reads are gone, as after Crash.
OlderFlip ==
  /\ s.gen = "open" /\ s.adoption = "adopted"
  /\ s' = [s EXCEPT !.gen = "sweeping", !.complete = 1,
                     !.flip = IF @ = Current THEN Current ELSE 1,
                     !.list = 1, !.run = TRUE, !.keep = FALSE, !.held = FALSE,
                     !.seeded = FALSE, !.walked = FALSE, !.decoded = FALSE]

\* The old writer deletes the completion entry when its run settles.
OlderFinish ==
  /\ s.gen = "sweeping" /\ s.flip # Current
  /\ s' = [s EXCEPT !.gen = "settled", !.complete = 0, !.flip = 0, !.keep = FALSE]

\* Finishing a current sweep retains its writer certificate.
Settle ==
  /\ Generation = "sweeping"
  /\ s' = [s EXCEPT !.gen = "settled"]

\* A copied short list reopens a current generation and replaces its mark.
Reopen ==
  /\ Generation = "settled"
  /\ s' = [s EXCEPT !.gen = "open", !.flip = 0, !.complete = Current,
                     !.list = 1, !.run = TRUE, !.front = TRUE,
                     !.seeded = FALSE, !.walked = FALSE, !.keep = FALSE,
                     !.held = FALSE]

Next == Settle \/ Reopen \/ OlderFlip \/ OlderFinish \/ Recount \/ BuildRun \/ Seed \/ Walk \/ Verify \/ Crash \/ Flip \/ Free
Spec == Init /\ [][Next]_vars
ChildSurvives == s.child /\ s.wchild
VisitsCurrent == ~s.skipped
RunIncludesStale == Complete /\ s.list # Current => s.run
\* An uncertain read leaves a current mark, and owes an unmarked list.
MarkKept == s.held => s.list = Current
UncertainOwed == s.walked /\ ~s.skipped /\ ~s.held => s.list # Current /\ s.front /\ s.run
\* keep records a current proof not superseded by recount, reopen or old flip.
SettledProof == s.keep => s.flip = Current
====

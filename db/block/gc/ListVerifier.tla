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
\* the old list, the typed refs, and every hash the block's bytes name,
\* whether or not the Volume holds its block. child is the old list's stored
\* child C. typed and named say whether C is in each set, and kept whether a
\* marked list holds C. wchild is W, a block the bytes name that is in
\* neither the old list nor the typed refs, and wlisted says whether a
\* marked list holds W. wheld says whether the Volume holds W's block. W may
\* arrive after P is marked, and an absent W may name a stored descendant D
\* (dchild) that only W's list, once a read writes it (wdl), holds. wup says
\* whether P's up of W is logged, which gives W its holder from P when it
\* arrives. wfront says whether W is owed on the front, which holds the flip
\* until W arrives and is read. A read whose refs and bytes both miss C comes
\* from a wrong decoder, which may miss W as well, so an unmarked list whose
\* old child is in neither set is refused. A current mark the first Init case
\* starts with is one an earlier pass of the generation wrote, which listed,
\* upped and pushed W. A generation past open starts with W held and read.
\* An operator may write off an absent W (woff): pushOwed then skips W,
\* so nothing makes the flip wait for it, and D below it is a loss the
\* operator accepts. The write-off refuses a W the front owes or a marked
\* list names, which may be a real block whose descendants only it holds.
\* wloss records that a write-off gave W up while neither held it, the one
\* loss of D ChildSurvives allows. W may also be a block the type's walker
\* refs leave out, such as another bucket's root. The last Init case is a
\* current mark Land wrote at a put from the put's held refs: LandLists says
\* that list names W, so P's up of W is logged and the mark's walk owes W to
\* the front until W's list is written.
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
LandLists == TRUE
Adoption == IF Writer \/ Skip = s.gen
              THEN s.adoption ELSE "unadopted"

Init ==
  \E typed, named, wlisted, wheld \in BOOLEAN:
    \/ \E gen \in {"open", "sweeping", "settled"},
          adoption \in {"unadopted", "adopting", "adopted"},
          list \in {0, 1, Current}:
         /\ wheld \/ gen = "open"
         /\ s = [list |-> list, visit |-> 1, complete |-> 1, run |-> gen = "sweeping",
              front |-> FALSE, seeded |-> FALSE, walked |-> FALSE,
              skipped |-> FALSE, gen |-> gen, revision |-> 1,
              adoption |-> adoption, flip |-> 1, keep |-> FALSE, child |-> TRUE,
              held |-> FALSE, typed |-> typed, named |-> named, kept |-> TRUE,
              decoded |-> FALSE, wchild |-> TRUE, wlisted |-> wlisted \/ list = Current,
              wup |-> wlisted \/ list = Current, wheld |-> wheld,
              wfront |-> ~wheld /\ (wlisted \/ list = Current),
              wdl |-> wheld, dchild |-> TRUE, woff |-> FALSE, wloss |-> FALSE]
    \/ s = [list |-> Current, visit |-> 1, complete |-> 0, run |-> FALSE,
            front |-> TRUE, seeded |-> FALSE, walked |-> FALSE,
            skipped |-> FALSE, gen |-> "open", revision |-> Current,
            adoption |-> "adopted", flip |-> 0, keep |-> FALSE, child |-> TRUE,
            held |-> FALSE, typed |-> typed, named |-> named, kept |-> TRUE,
            decoded |-> FALSE, wchild |-> TRUE, wlisted |-> TRUE,
            wup |-> TRUE, wheld |-> wheld, wfront |-> ~wheld,
            wdl |-> wheld, dchild |-> TRUE, woff |-> FALSE, wloss |-> FALSE]

    \/ \E gen \in {"sweeping", "settled"}:
         s = [list |-> Current, visit |-> 1, complete |-> Current, run |-> FALSE,
              front |-> FALSE, seeded |-> FALSE, walked |-> FALSE,
              skipped |-> FALSE, gen |-> gen, revision |-> Current,
              adoption |-> "adopted", flip |-> Current, keep |-> TRUE, child |-> TRUE,
              held |-> FALSE, typed |-> typed, named |-> named, kept |-> TRUE,
              decoded |-> FALSE, wchild |-> TRUE, wlisted |-> TRUE,
              wup |-> TRUE, wheld |-> TRUE, wfront |-> FALSE,
              wdl |-> TRUE, dchild |-> TRUE, woff |-> FALSE, wloss |-> FALSE]

    \/ \E adoption \in {"unadopted", "adopting", "adopted"}:
         s = [list |-> Current, visit |-> 1, complete |-> 1, run |-> FALSE,
              front |-> FALSE, seeded |-> FALSE, walked |-> FALSE,
              skipped |-> FALSE, gen |-> "open", revision |-> 1,
              adoption |-> adoption, flip |-> 1, keep |-> FALSE, child |-> TRUE,
              held |-> FALSE, typed |-> typed, named |-> named, kept |-> TRUE,
              decoded |-> FALSE, wchild |-> TRUE, wlisted |-> LandLists,
              wup |-> LandLists, wheld |-> wheld,
              wfront |-> LandLists /\ ~wheld,
              wdl |-> wheld, dchild |-> TRUE, woff |-> FALSE, wloss |-> FALSE]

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
\* unions its refs and every named hash into a marked list, which keeps
\* every child it held and gains W, logs W's up and pushes W as owed
\* unless W's list is written or W is written off. An unmarked list whose old child is in
\* either set marks with the same union, logs W's up in the same
\* transaction, and pushes W on the front as owed until a read writes W's
\* list, whether or not the Volume holds W yet; a refused one stays
\* unmarked and owed to the front and run.
Verify ==
  /\ Generation = "open" /\ ~Finished /\ ~s.walked /\ ~s.decoded
  /\ CASE s.list = Current ->
         s' = [s EXCEPT !.kept = @, !.wlisted = TRUE, !.decoded = TRUE,
                        !.wup = TRUE,
                        !.wfront = @ \/ (~s.wdl /\ ~s.woff)]
    [] s.typed \/ s.named ->
         LET wlisted == s.typed \/ s.named IN
         s' = [s EXCEPT !.list = Current, !.kept = TRUE,
                        !.wlisted = wlisted, !.decoded = TRUE,
                        !.wup = @ \/ wlisted,
                        !.wfront = @ \/ (wlisted /\ ~s.wdl /\ ~s.woff)]
    [] OTHER ->
         s' = [s EXCEPT !.list = -1, !.front = TRUE, !.run = TRUE,
                        !.decoded = TRUE]

Crash ==
  /\ s.seeded \/ s.walked \/ s.decoded
  /\ s' = [s EXCEPT !.seeded = FALSE, !.walked = FALSE, !.decoded = FALSE]

\* A put stores W's block. Its holder from P is the up the marking logged.
Arrive ==
  /\ ~s.wheld
  /\ s' = [s EXCEPT !.wheld = TRUE]

\* A read of W, owed on the front, writes W's list, which holds D, and
\* pops W.
ReadW ==
  /\ s.wheld /\ s.wfront
  /\ s' = [s EXCEPT !.wdl = TRUE, !.wfront = FALSE]

\* An operator writes off the absent W's hole, which no read pops:
\* writeOffHole refuses it while the front owes W or a marked list names
\* it. The write-off sets no front entry, and the pushes skip W after it.
WriteOff ==
  /\ ~s.wheld /\ ~s.woff
  /\ ~s.wfront /\ ~(s.list = Current /\ s.wlisted)
  /\ s' = [s EXCEPT !.woff = TRUE, !.wfront = FALSE,
                     !.wloss = ~s.wfront /\ ~(s.list = Current /\ s.wlisted)]

Flip ==
  /\ Generation = "open" /\ Adoption = "adopted"
  /\ Complete /\ s.seeded /\ ~s.front /\ ~s.wfront
  /\ s' = [s EXCEPT !.gen = "sweeping", !.revision = Current,
                     !.flip = Current, !.keep = TRUE]

\* Sweep and the ordinary Settled zero-holder free share the same state read.
\* A block with no holder in a marked list may be freed. W's holder from P
\* is P's marked list and the up it logged. D's only holder is W's list.
Free ==
  /\ Generation \in {"sweeping", "settled"} /\ Adoption = "adopted"
  /\ \/ /\ s.child /\ ~(s.list = Current /\ s.kept)
        /\ s' = [s EXCEPT !.child = FALSE]
     \/ /\ s.wheld /\ s.wchild /\ ~(s.list = Current /\ s.wlisted /\ s.wup)
        /\ s' = [s EXCEPT !.wchild = FALSE]
     \/ /\ s.dchild /\ ~s.wdl
        /\ s' = [s EXCEPT !.dchild = FALSE]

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

Next == Settle \/ Reopen \/ OlderFlip \/ OlderFinish \/ Recount \/ BuildRun \/ Seed \/ Walk \/ Verify \/ Crash \/ Arrive \/ ReadW \/ WriteOff \/ Flip \/ Free
Spec == Init /\ [][Next]_vars
ChildSurvives == s.child /\ s.wchild /\ (s.dchild \/ s.wloss)
VisitsCurrent == ~s.skipped
RunIncludesStale == Complete /\ s.list # Current => s.run
\* An uncertain read leaves a current mark, and owes an unmarked list.
MarkKept == s.held => s.list = Current
UncertainOwed == s.walked /\ ~s.skipped /\ ~s.held => s.list # Current /\ s.front /\ s.run
\* keep records a current proof not superseded by recount, reopen or old flip.
SettledProof == s.keep => s.flip = Current
====

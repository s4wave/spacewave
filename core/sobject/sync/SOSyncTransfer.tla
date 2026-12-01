---- MODULE SOSyncTransfer ----
EXTENDS Naturals, FiniteSets
(* One receiver fetching a peer's advertised root in bounded,
   content-addressed pieces. A root is a descriptor over records; the
   receiver walks only the records it lacks, stages each one whose hash the
   target's index names, and verifies the complete candidate against its held
   authority. Only one atomic commit writes the missing records with the new
   root and exposes it. A disconnect keeps the staged records so the next
   transfer resumes; staging expires once no transfer runs for a while, and a
   crash loses staging, but neither loses the accepted root. The expiry timer
   can fire after a transfer took the fetch slot, because stopping it can lose
   to a timer already firing, so the model lets it fire in any phase. That is
   safe because the transfer's Walk keeps every piece it read, apart from the
   shared staging, and the commit writes the candidate the Walk holds.

   Roots are fixed: R0 is the receiver's initial accepted root; R1 extends it
   above its checkpoint; R2 is an old fork that diverged below the receiver's
   signed checkpoint floor; R3 carries a config no suffix from the held
   authority proves. Fork[r] is the config seqno where r's chain leaves the
   receiver's, Ckpt[r] the seqno its checkpoint was signed under. Committing r
   raises the floor to Ckpt[r]. "x" is a forged record no index names. *)

Recs == {"a", "b", "c"}
Forged == "x"
Roots == {"R0", "R1", "R2", "R3"}
Content == [r \in Roots |->
  CASE r = "R0" -> {"a"}
    [] r = "R1" -> {"a", "b"}
    [] r = "R2" -> {"c"}
    [] r = "R3" -> {"b", "c"}]
Fork == [r \in Roots |-> CASE r = "R2" -> 0 [] r = "R3" -> 2 [] OTHER -> 1]
Ckpt == [r \in Roots |-> CASE r = "R1" -> 2 [] r = "R2" -> 0 [] OTHER -> 1]
Valid == [r \in Roots |-> r # "R3"]
None == "none"
Phases == {"Idle", "Requesting", "Receiving", "Verified", "Prepared",
           "Committed", "Acknowledged", "RecoveryRequired"}

\* phase: the transfer's state. target: the advertised root it fetches.
\* base: the accepted root when the transfer started.
\* accepted: the durable accepted root. disk: the records durably held.
\* floor: the signed finality floor, Ckpt of the accepted root.
\* visible: what replay watchers see. staged: untrusted records whose hash the
\*   target's index names, held in memory and shared by every transfer.
\*   read: the records the current transfer's Walk read, from staging or a
\*   delivery, which it keeps apart from staging. authorized: the held config
\*   admits the sender.
\* Ghosts: got (records fetched since the last crash), deliveredRevoked,
\*   belowFloorCommitted.
VARIABLES phase, target, base, accepted, disk, floor, visible, staged, read,
          authorized, got, deliveredRevoked, belowFloorCommitted
vars == <<phase, target, base, accepted, disk, floor, visible, staged, read,
          authorized, got, deliveredRevoked, belowFloorCommitted>>

TypeOK ==
  /\ phase \in Phases
  /\ target \in Roots \cup {None} /\ base \in Roots \cup {None}
  /\ accepted \in Roots /\ disk \subseteq Recs /\ floor \in 0..2
  /\ visible \in Roots /\ staged \subseteq Recs \cup {Forged}
  /\ read \subseteq Recs
  /\ authorized \in BOOLEAN /\ got \subseteq Recs
  /\ deliveredRevoked \in BOOLEAN /\ belowFloorCommitted \in BOOLEAN

Init ==
  /\ phase = "Idle" /\ target = None /\ base = None
  /\ accepted = "R0" /\ disk = Content["R0"] /\ floor = Ckpt["R0"]
  /\ visible = "R0" /\ staged = {} /\ read = {} /\ authorized = TRUE
  /\ got = {}
  /\ deliveredRevoked = FALSE /\ belowFloorCommitted = FALSE

Fixed == <<accepted, disk, floor, visible>>

\* The sender pins and advertises a root other than the accepted one.
Advertise(r) ==
  /\ phase = "Idle" /\ authorized /\ r # accepted /\ r # "R0"
  /\ phase' = "Requesting" /\ target' = r /\ base' = accepted /\ read' = {}
  /\ UNCHANGED <<Fixed, staged, authorized, got, deliveredRevoked,
                 belowFloorCommitted>>

\* The descriptor and the index nodes the receiver lacks arrive and verify.
ReadIndex ==
  /\ phase = "Requesting"
  /\ phase' = "Receiving"
  /\ UNCHANGED <<target, base, Fixed, staged, read, authorized, got,
                 deliveredRevoked, belowFloorCommitted>>

\* The Walk reads a record of the target that staging already has, and keeps
\* it.
ReadStaged(r) ==
  /\ phase = "Receiving"
  /\ r \in (Content[target] \cap staged) \ (read \cup disk)
  /\ read' = read \cup {r}
  /\ UNCHANGED <<phase, target, base, Fixed, staged, authorized, got,
                 deliveredRevoked, belowFloorCommitted>>

\* One record the receiver requested arrives, in one or more chunks. The
\* receiver requests only leaves of the target's index that it neither holds
\* nor has staged or read. The Walk keeps the record and stages it.
Deliver(r) ==
  /\ phase = "Receiving"
  /\ r \in Content[target] \ (staged \cup read \cup disk)
  /\ got' = got \cup {r}
  /\ deliveredRevoked' = (deliveredRevoked \/ ~authorized)
  /\ read' = read \cup {r}
  /\ staged' = staged \cup {r}
  /\ UNCHANGED <<phase, target, base, Fixed, authorized,
                 belowFloorCommitted>>

\* The sender answers a request with bytes whose hash is not the requested
\* leaf. The receiver drops them; the request stays open.
DeliverForged ==
  /\ phase = "Receiving"
  /\ deliveredRevoked' = (deliveredRevoked \/ ~authorized)
  /\ staged' = staged
  /\ UNCHANGED <<phase, target, base, Fixed, read, authorized, got,
                 belowFloorCommitted>>

Complete == Content[target] \subseteq read \cup disk

\* The complete candidate goes through the held authority (the host's import verify),
\* then the finality floor. A fork below the floor needs explicit recovery;
\* a candidate the authority refuses is dropped with its staged records.
Verify ==
  /\ phase = "Receiving" /\ Complete
  /\ IF ~Valid[target]
       THEN /\ phase' = "Idle" /\ target' = None /\ base' = None
            /\ staged' = staged \ Content[target]
            /\ got' = got \ Content[target] /\ read' = {}
       ELSE /\ phase' = IF Fork[target] < floor THEN "RecoveryRequired"
                                                ELSE "Verified"
            /\ UNCHANGED <<target, base, staged, got, read>>
  /\ UNCHANGED <<Fixed, authorized, deliveredRevoked, belowFloorCommitted>>

Prepare ==
  /\ phase = "Verified"
  /\ phase' = "Prepared"
  /\ UNCHANGED <<target, base, Fixed, staged, read, authorized, got,
                 deliveredRevoked, belowFloorCommitted>>

\* One transaction writes the missing records the Walk holds and the new root,
\* drops the records the new root no longer holds, raises the floor, then
\* publishes the committed root.
Commit ==
  /\ phase = "Prepared"
  /\ phase' = "Committed"
  /\ disk' = (disk \cup read) \cap Content[target]
  /\ accepted' = target /\ floor' = Ckpt[target] /\ visible' = target
  /\ staged' = staged \ Content[target] /\ got' = got \ Content[target]
  /\ read' = {}
  /\ belowFloorCommitted' = (belowFloorCommitted \/ Fork[target] < floor)
  /\ UNCHANGED <<target, base, authorized, deliveredRevoked>>

Acknowledge ==
  /\ phase = "Committed"
  /\ phase' = "Acknowledged"
  /\ UNCHANGED <<target, base, Fixed, staged, read, authorized, got,
                 deliveredRevoked, belowFloorCommitted>>

Finish ==
  /\ phase = "Acknowledged"
  /\ phase' = "Idle" /\ target' = None /\ base' = None
  /\ UNCHANGED <<Fixed, staged, read, authorized, got, deliveredRevoked,
                 belowFloorCommitted>>

\* The stream drops before the commit, ending the Walk. Staged records stay
\* for the next transfer; the accepted root is untouched.
Disconnect ==
  /\ phase \in {"Requesting", "Receiving", "Verified", "Prepared"}
  /\ phase' = "Idle" /\ target' = None /\ base' = None /\ read' = {}
  /\ UNCHANGED <<Fixed, staged, authorized, got, deliveredRevoked,
                 belowFloorCommitted>>

\* Staging expires once no transfer has held the fetch slot for a while: the
\* records an abandoned transfer staged are dropped, and the next transfer
\* fetches them again. A transfer that takes the slot stops the timer, but the
\* stop can lose to a timer already firing, so expiry may drop staging during
\* a live transfer. It never touches the records a Walk read.
Expire ==
  /\ staged # {}
  /\ staged' = {} /\ got' = {}
  /\ UNCHANGED <<phase, target, base, Fixed, read, authorized,
                 deliveredRevoked, belowFloorCommitted>>

\* A restart loses memory: staging and the transfer. The durable root and its
\* records survive, and watchers see the accepted root again.
Crash ==
  /\ phase' = "Idle" /\ target' = None /\ base' = None
  /\ staged' = {} /\ read' = {} /\ got' = {} /\ visible' = accepted
  /\ UNCHANGED <<accepted, disk, floor, authorized, deliveredRevoked,
                 belowFloorCommitted>>

\* A verified config removes the sender. The transfer is released.
Revoke ==
  /\ authorized /\ phase # "Committed" /\ phase # "Acknowledged"
  /\ authorized' = FALSE
  /\ phase' = IF phase = "RecoveryRequired" THEN phase ELSE "Idle"
  /\ target' = IF phase = "RecoveryRequired" THEN target ELSE None
  /\ base' = IF phase = "RecoveryRequired" THEN base ELSE None
  /\ read' = IF phase = "RecoveryRequired" THEN read ELSE {}
  /\ UNCHANGED <<Fixed, staged, got, deliveredRevoked, belowFloorCommitted>>

Readmit ==
  /\ ~authorized
  /\ authorized' = TRUE
  /\ UNCHANGED <<phase, target, base, Fixed, staged, read, got,
                 deliveredRevoked, belowFloorCommitted>>

Next ==
  \/ \E r \in Roots : Advertise(r)
  \/ ReadIndex
  \/ \E r \in Recs : ReadStaged(r)
  \/ \E r \in Recs : Deliver(r)
  \/ DeliverForged
  \/ Verify \/ Prepare \/ Commit \/ Acknowledge \/ Finish
  \/ Disconnect \/ Expire \/ Crash \/ Revoke \/ Readmit

Spec == Init /\ [][Next]_vars

\* Only an atomic root commit exposes a candidate: watchers see the accepted
\* root and nothing else.
VisibleCommitted == visible = accepted

\* The accepted root is complete on disk, whatever was interrupted.
RootComplete == Content[accepted] \subseteq disk

\* An interrupted or unfinished transfer leaves the root it started from.
InterruptKeepsOld ==
  phase \in {"Requesting", "Receiving", "Verified", "Prepared",
             "RecoveryRequired"} => accepted = base

\* A record no index names is never staged.
StagedGenuine == Forged \notin staged

\* A disconnect keeps progress: every record fetched since the last crash or
\* expiry is staged or durable, so a resumed transfer requests only what is
\* missing.
ResumeKeepsProgress == got \subseteq staged \cup disk

\* The Walk keeps every piece it read: a verified candidate stays complete in
\* the Walk and on disk until it commits, whatever expiry drops from staging.
WalkHoldsCandidate ==
  phase \in {"Verified", "Prepared"} => Content[target] \subseteq read \cup disk

\* The accepted root always passes the held authority.
AcceptedValid == Valid[accepted]

\* Finality: no fork below the signed floor is committed; paging the transfer
\* does not make an old fork mergeable.
BelowFloorNeverCommitted == ~belowFloorCommitted

\* A fork below the floor stays in RecoveryRequired; nothing commits it.
RecoveryHolds == phase = "RecoveryRequired" => Fork[target] < floor

\* A revoked sender's transfer is released before any further record arrives.
RevokeReleases == ~deliveredRevoked
====

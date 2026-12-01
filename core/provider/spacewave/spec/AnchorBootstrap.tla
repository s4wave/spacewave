---- MODULE AnchorBootstrap ----
EXTENDS Naturals
(* Anchor bootstrap: one cloud Shared Object host across mounts. The
   verified cache record holds an anchor (genesis, verified config head and
   key epochs) and, when usable, an accepted peer_state. A mount with a valid
   anchor and no usable peer_state enters AnchorOnly: SOSync may admit peers
   and import a candidate proven from the anchor, but nothing is published to
   replay watchers until content is accepted. Configs 1..MaxCfg are the
   genuine signed chain; a forged offer carries a config no suffix from a held
   anchor proves. A candidate without a signed checkpoint carries no
   records: it claims the object was never written, which only the cloud
   may vouch for. A config at or above RevokeAt removes the local reader.
   Receiving and verifying are folded into one import step, because the
   peer import's capture, prepare and commit make the commit atomic
   against the captured version. *)
CONSTANTS MaxCfg, RevokeAt

None == 0
Cfgs == 1..MaxCfg
Records == {"absent", "corrupt", "anchor", "full"}
Phases == {"Unmounted", "NoAnchor", "AnchorOnly", "Hydrated", "Revoked"}

\* cache: the durable verified cache record and its anchor's config.
\* phase: the host's state.
\* trusted: the held authority's config, None without an anchor.
\* visible: the state published to replay watchers (stateCtr); cfg None is
\*   no state, real is FALSE for a synthetic state with no content.
\* admitted: SOSync admitted a peer on this mount.
\* Ghosts: forgedTrusted, corruptTrusted, rolledBack, advertisedEmpty.
VARIABLES cache, phase, trusted, visible, admitted,
          forgedTrusted, corruptTrusted, rolledBack, advertisedEmpty
vars == <<cache, phase, trusted, visible, admitted,
          forgedTrusted, corruptTrusted, rolledBack, advertisedEmpty>>

Readable(c) == c < RevokeAt
NoState == [cfg |-> None, real |-> TRUE]

TypeOK ==
  /\ cache \in [rec : Records, cfg : 0..MaxCfg]
  /\ phase \in Phases
  /\ trusted \in 0..MaxCfg
  /\ visible \in [cfg : 0..MaxCfg, real : BOOLEAN]
  /\ admitted \in BOOLEAN
  /\ forgedTrusted \in BOOLEAN /\ corruptTrusted \in BOOLEAN
  /\ rolledBack \in BOOLEAN /\ advertisedEmpty \in BOOLEAN

Init ==
  /\ \/ cache = [rec |-> "absent", cfg |-> None]
     \/ cache \in [rec : {"corrupt"}, cfg : {None}]
     \/ cache \in [rec : {"anchor", "full"}, cfg : 1..(RevokeAt - 1)]
  /\ phase = "Unmounted" /\ trusted = None /\ visible = NoState
  /\ admitted = FALSE
  /\ forgedTrusted = FALSE /\ corruptTrusted = FALSE
  /\ rolledBack = FALSE /\ advertisedEmpty = FALSE

\* Hydration: a record that does not decode, or lacks a valid anchor, starts
\* NoAnchor; a valid anchor without usable peer_state starts AnchorOnly with
\* nothing visible; a full record publishes its accepted state.
Mount ==
  /\ phase = "Unmounted"
  /\ admitted' = FALSE
  /\ CASE cache.rec \in {"absent", "corrupt"} ->
            /\ phase' = "NoAnchor" /\ trusted' = None /\ visible' = NoState
       [] cache.rec = "anchor" ->
            /\ phase' = IF Readable(cache.cfg) THEN "AnchorOnly" ELSE "Revoked"
            /\ trusted' = cache.cfg
            /\ visible' = NoState
       [] cache.rec = "full" ->
            /\ phase' = "Hydrated" /\ trusted' = cache.cfg
            /\ visible' = [cfg |-> cache.cfg, real |-> TRUE]
  /\ corruptTrusted' = (corruptTrusted \/ (cache.rec = "corrupt" /\ trusted' # None))
  /\ UNCHANGED <<cache, forgedTrusted, rolledBack, advertisedEmpty>>

\* Commit persists the record before publishing, so a crash after commit
\* remounts the committed record. real is FALSE when the published content
\* is the anchor alone.
Commit(c, content, real) ==
  /\ rolledBack' = (rolledBack \/ c < trusted)
  /\ trusted' = c
  /\ IF ~Readable(c)
       THEN /\ phase' = "Revoked" /\ visible' = NoState
            /\ cache' = [rec |-> "anchor", cfg |-> c]
       ELSE IF content
              THEN /\ phase' = "Hydrated" /\ visible' = [cfg |-> c, real |-> real]
                   /\ cache' = [rec |-> "full", cfg |-> c]
              ELSE /\ phase' = phase
                   /\ visible' = IF phase = "Hydrated" THEN [cfg |-> c, real |-> TRUE] ELSE visible
                   /\ cache' = [rec |-> cache.rec, cfg |-> c]

\* The trusted cloud seed: the cloud verifies the chain from the held anchor
\* (or pins genesis without one) and never serves a config behind it.
CloudSeed(c) ==
  /\ phase \in {"NoAnchor", "AnchorOnly", "Hydrated"}
  /\ c >= trusted
  /\ Commit(c, TRUE, TRUE)
  /\ UNCHANGED <<admitted, forgedTrusted, corruptTrusted, advertisedEmpty>>

\* SOSync admission reads authority, not content.
Admit ==
  /\ phase \in {"AnchorOnly", "Hydrated"}
  /\ ~admitted
  /\ admitted' = TRUE
  /\ UNCHANGED <<cache, phase, trusted, visible,
                 forgedTrusted, corruptTrusted, rolledBack, advertisedEmpty>>

\* A peer's candidate is accepted only with a suffix proven from the held
\* anchor. A forged offer proves nothing from a held anchor; with no anchor
\* any self-consistent genesis would verify, so import needs an anchor.
Verified(forged) == trusted = None \/ ~forged

\* Only a candidate with signed records hydrates a host without content. A
\* Hydrated host merges any candidate into the content it holds.
Hydrates(signed) == phase # "Hydrated" => signed

\* ImportPeerSnapshot: a candidate at or after the anchor; signed is FALSE
\* when it carries no signed checkpoint.
PeerSnapshot(c, forged, signed) ==
  /\ phase \in {"AnchorOnly", "Hydrated"}
  /\ admitted
  /\ c > trusted \/ (c = trusted /\ phase = "AnchorOnly")
  /\ Verified(forged)
  /\ Hydrates(signed)
  /\ forgedTrusted' = (forgedTrusted \/ forged)
  /\ Commit(c, TRUE, signed \/ phase = "Hydrated")
  /\ UNCHANGED <<admitted, corruptTrusted, advertisedEmpty>>

\* ImportPeerConfig: config changes alone advance the anchor.
PeerConfig(c, forged) ==
  /\ phase \in {"AnchorOnly", "Hydrated"}
  /\ admitted
  /\ c > trusted
  /\ Verified(forged)
  /\ forgedTrusted' = (forgedTrusted \/ forged)
  /\ Commit(c, FALSE, TRUE)
  /\ UNCHANGED <<admitted, corruptTrusted, advertisedEmpty>>

\* SOSync advertises its held state only with content.
Advertise ==
  /\ phase = "Hydrated"
  /\ advertisedEmpty' = (advertisedEmpty \/ visible.cfg = None \/ ~visible.real)
  /\ UNCHANGED <<cache, phase, trusted, visible, admitted,
                 forgedTrusted, corruptTrusted, rolledBack>>

\* A crash or unmount drops memory; the record stays.
Crash ==
  /\ phase # "Unmounted"
  /\ phase' = "Unmounted" /\ trusted' = None /\ visible' = NoState
  /\ admitted' = FALSE
  /\ UNCHANGED <<cache, forgedTrusted, corruptTrusted, rolledBack, advertisedEmpty>>

\* Storage damage while unmounted makes the record undecodable.
Corrupt ==
  /\ phase = "Unmounted" /\ cache.rec \in {"anchor", "full"}
  /\ cache' = [rec |-> "corrupt", cfg |-> None]
  /\ UNCHANGED <<phase, trusted, visible, admitted,
                 forgedTrusted, corruptTrusted, rolledBack, advertisedEmpty>>

Next ==
  \/ Mount \/ Admit \/ Advertise \/ Crash \/ Corrupt
  \/ \E c \in Cfgs : CloudSeed(c)
  \/ \E c \in Cfgs, f, g \in BOOLEAN : PeerSnapshot(c, f, g) \/ PeerConfig(c, f)

Spec == Init /\ [][Next]_vars

\* A peer's digest or forged suffix never becomes held authority.
AuthorityGenuine == ~forgedTrusted
\* An undecodable record never yields an anchor.
CorruptNeverTrusted == ~corruptTrusted
\* Watchers never see a synthetic state without content.
NoSyntheticVisible == visible.cfg = None \/ visible.real
\* What watchers see is held authority, never ahead of it.
VisibleUnderAuthority == visible.cfg # None => visible.cfg = trusted
\* Accepted authority never moves backward within a mount.
NoRollback == ~rolledBack
\* SOSync never offers a state it does not hold.
AdvertiseOnlyContent == ~advertisedEmpty
\* AnchorOnly holds an anchor and publishes nothing.
AnchorOnlyHidden == phase = "AnchorOnly" => (trusted # None /\ visible.cfg = None)
\* A removal of the local reader hides content.
RevokedHidesContent == ~Readable(trusted) /\ trusted # None => visible.cfg = None
====

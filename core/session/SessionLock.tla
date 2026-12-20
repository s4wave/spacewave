------------------------------ MODULE SessionLock ------------------------------
\* SessionLock models a Session's durable credential and its in-memory key in
\* core/session/lock and the local and spacewave provider trackers that serve
\* it, together with the paths that move a Session to a new attachment: a
\* migration (CopyCredential then TransitionSession) and a handoff (seed,
\* mount, RegisterSession).
\*
\* The modeled Go:
\*  - lock.WriteAutoUnlock and lock.WritePINLock replace the stored lock mode
\*    in one kvtx transaction; ReadLockMode reads PIN when the lock params
\*    exist. A tracker that finds neither /pk nor PIN files generates a new
\*    identity (Fresh), which strands the old Session.
\*  - Both trackers keep the unlock wait, the locked Session and the pin in
\*    one session_unlock.Handoff (core/session/unlock). The tracker reads the
\*    mode once per run. In PIN mode it awaits the Handoff; in auto-unlock
\*    mode it decrypts /pk. Once unlocked it pins its own reference, so it
\*    stays up until locked.
\*  - Session.LockSession (PIN mode only, under lockTransition) scrubs the
\*    key, clears sessionProm, records the locked Session with MarkLocked,
\*    which also arms a fresh wait, and drops the pin. The tracker run keeps
\*    going while another mount holds it.
\*  - Session.UnlockSession is the unlock of a mounted Session.
\*    ProviderAccount.UnlockPINSession is the PIN overlay's unlock before a
\*    mount: it holds a tracker ref, calls Deliver, installs the key on
\*    the locked Session it returns or resolves the wait, then awaits
\*    sessionProm. A tracker run that exits calls ClearLocked.
\*  - Session.SetLockMode switches mode under lockTransition while unlocked.
\*  - ProviderAccount.ResetPINSession writes auto-unlock, then RemoveKey
\*    restarts the tracker, which the caller mounts again.
\*  - A migration's AttachMigratedSession runs CopyCredential, which reads
\*    the source in one transaction and writes the destination in another
\*    (keeping an equal existing credential), and RebindSession then runs
\*    TransitionSession. A handoff seeds an auto-unlock credential, mounts
\*    the Session and then calls RegisterSession.
\*
\* Abstraction:
\*  - Sessions: 1 is the person's Session, 2 the migration destination and 3
\*    a handed-off Session. The tracker's lock and unlock steps are modeled
\*    for Session 1; Sessions 2 and 3 run the same tracker code, so for them
\*    the model checks only what their first mount reads.
\*  - A credential is "none", "auto" or "pin". The PIN the person enters is
\*    correct; a wrong PIN changes nothing.
\*  - Mount refs are counted up to MaxHolders. Mount, Release, Lock, the mode
\*    switch, the migration and the handoff are a person's choices and are not
\*    fair; the tracker and an unlock in flight are.
\*  - A Crash loses every in-memory state; at most MaxCrashes happen.
\*  - A PIN reset is for a forgotten PIN, so the person sets no new lock mode
\*    until its remount; a PIN set during the reset would rightly need that
\*    new PIN. An overlay unlock that RemoveKey strands awaits the old
\*    tracker's sessionProm until its context ends; the model counts the
\*    Session unlocking under the new tracker as the request landing.
\*  - Known gap, not checked: a SetLockMode on the source between
\*    CopyCredential's read and write leaves the destination with the older
\*    mode. It keeps a credential, so it is no lock-out, but the destination
\*    can lose a just-added PIN.
\*  - The cloud credential generation that SessionCredential.tla models is
\*    outside this spec.
EXTENDS Naturals

CONSTANTS MaxHolders, MaxCrashes

Modes == {"auto", "pin"}

VARIABLES files, reg, fresh, tk, key, pinned, holders, pre, pend, lockedRec,
          mw, rs, mig, mc, hand, crashes

vars == <<files, reg, fresh, tk, key, pinned, holders, pre, pend, lockedRec,
          mw, rs, mig, mc, hand, crashes>>

\* Refs counts the references that keep Session 1's tracker running.
Refs == holders + (IF pinned THEN 1 ELSE 0) + (IF pre # "none" THEN 1 ELSE 0)
          + (IF rs = "restarted" THEN 1 ELSE 0)

Init ==
  /\ \E m \in Modes : files = [s \in {1, 2, 3} |-> IF s = 1 THEN m ELSE "none"]
  /\ reg = {1}
  /\ fresh = {}
  /\ tk = "down" /\ key = FALSE /\ pinned = FALSE /\ holders = 0
  /\ pre = "none" /\ pend = FALSE /\ lockedRec = FALSE
  /\ mw = "none" /\ rs = "none"
  /\ mig = "idle" /\ mc = "none" /\ hand = "idle"
  /\ crashes = 0

\* Start is a tracker run reading the stored lock mode.
Start ==
  /\ tk = "down" /\ Refs > 0
  /\ IF files[1] = "pin"
       THEN /\ tk' = "waitPin"
            /\ UNCHANGED <<key, pinned, fresh>>
       ELSE /\ tk' = "unlocked" /\ key' = TRUE /\ pinned' = TRUE
            /\ fresh' = IF files[1] = "none" THEN fresh \cup {1} ELSE fresh
  /\ UNCHANGED <<files, reg, holders, pre, pend, lockedRec, mw, rs, mig, mc, hand, crashes>>

\* Consume is the PIN-mode run taking the key from the Handoff wait.
Consume ==
  /\ tk = "waitPin" /\ pend
  /\ tk' = "unlocked" /\ key' = TRUE /\ pinned' = TRUE /\ pend' = FALSE
  /\ UNCHANGED <<files, reg, fresh, holders, pre, lockedRec, mw, rs, mig, mc, hand, crashes>>

\* Drop ends a tracker no reference holds; its Handoff goes with it.
Drop ==
  /\ Refs = 0 /\ (tk # "down" \/ pend \/ lockedRec)
  /\ tk' = "down" /\ key' = FALSE /\ pend' = FALSE /\ lockedRec' = FALSE
  /\ UNCHANGED <<files, reg, fresh, pinned, holders, pre, mw, rs, mig, mc, hand, crashes>>

\* Mount and Release are UI mounts of Session 1.
Mount ==
  /\ holders < MaxHolders
  /\ holders' = holders + 1
  /\ UNCHANGED <<files, reg, fresh, tk, key, pinned, pre, pend, lockedRec, mw, rs, mig, mc, hand, crashes>>

Release ==
  /\ holders > 0
  /\ holders' = holders - 1
  /\ UNCHANGED <<files, reg, fresh, tk, key, pinned, pre, pend, lockedRec, mw, rs, mig, mc, hand, crashes>>

\* Lock is LockSession on an unlocked PIN-mode Session.
Lock ==
  /\ tk = "unlocked" /\ files[1] = "pin" /\ mw = "none"
  /\ tk' = "locked" /\ key' = FALSE /\ pinned' = FALSE
  /\ lockedRec' = TRUE /\ pend' = FALSE
  /\ UNCHANGED <<files, reg, fresh, holders, pre, mw, rs, mig, mc, hand, crashes>>

\* MountedUnlock is UnlockSession through a mount of the locked Session.
MountedUnlock ==
  /\ tk = "locked" /\ holders > 0 /\ files[1] = "pin"
  /\ tk' = "unlocked" /\ key' = TRUE /\ pinned' = TRUE /\ lockedRec' = FALSE
  /\ UNCHANGED <<files, reg, fresh, holders, pre, pend, mw, rs, mig, mc, hand, crashes>>

\* PreRequest is the PIN overlay decrypting the stored PIN files.
PreRequest ==
  /\ pre = "none" /\ files[1] = "pin"
  /\ pre' = "req"
  /\ UNCHANGED <<files, reg, fresh, tk, key, pinned, holders, pend, lockedRec, mw, rs, mig, mc, hand, crashes>>

\* PreDeliver is Handoff.Deliver: install on the recorded locked Session, or
\* resolve the unlock wait of the tracker's run.
PreDeliver ==
  /\ pre = "req"
  /\ IF lockedRec
       THEN IF tk = "locked"
              THEN /\ tk' = "unlocked" /\ key' = TRUE /\ pinned' = TRUE
                   /\ lockedRec' = FALSE
                   /\ UNCHANGED pend
              ELSE UNCHANGED <<tk, key, pinned, lockedRec, pend>>
       ELSE /\ pend' = TRUE
            /\ UNCHANGED <<tk, key, pinned, lockedRec>>
  /\ pre' = "wait"
  /\ UNCHANGED <<files, reg, fresh, holders, mw, rs, mig, mc, hand, crashes>>

\* PreDone is the overlay's sessionProm wait resolving.
PreDone ==
  /\ pre = "wait" /\ tk = "unlocked"
  /\ pre' = "none"
  /\ UNCHANGED <<files, reg, fresh, tk, key, pinned, holders, pend, lockedRec, mw, rs, mig, mc, hand, crashes>>

\* PreCancel is the overlay's context ending.
PreCancel ==
  /\ pre # "none"
  /\ pre' = "none"
  /\ UNCHANGED <<files, reg, fresh, tk, key, pinned, holders, pend, lockedRec, mw, rs, mig, mc, hand, crashes>>

\* SetModeBegin is SetLockMode deriving the new protection while unlocked.
SetModeBegin ==
  /\ tk = "unlocked" /\ mw = "none" /\ rs = "none" /\ files[1] \in Modes
  /\ mw' \in Modes \ {files[1]}
  /\ UNCHANGED <<files, reg, fresh, tk, key, pinned, holders, pre, pend, lockedRec, rs, mig, mc, hand, crashes>>

\* SetModeWrite is the one transaction that replaces the stored mode.
SetModeWrite ==
  /\ mw # "none"
  /\ files' = [files EXCEPT ![1] = mw]
  /\ mw' = "none"
  /\ UNCHANGED <<reg, fresh, tk, key, pinned, holders, pre, pend, lockedRec, rs, mig, mc, hand, crashes>>

\* ResetWrite is ResetPINSession rewriting the recovered key as auto-unlock.
ResetWrite ==
  /\ rs = "none" /\ files[1] = "pin" /\ mw = "none"
  /\ files' = [files EXCEPT ![1] = "auto"]
  /\ rs' = "wrote"
  /\ UNCHANGED <<reg, fresh, tk, key, pinned, holders, pre, pend, lockedRec, mw, mig, mc, hand, crashes>>

\* ResetRestart is RemoveKey: the tracker restarts and the caller remounts.
ResetRestart ==
  /\ rs = "wrote"
  /\ rs' = "restarted"
  /\ tk' = "down" /\ key' = FALSE /\ pinned' = FALSE
  /\ pend' = FALSE /\ lockedRec' = FALSE
  /\ UNCHANGED <<files, reg, fresh, holders, pre, mw, mig, mc, hand, crashes>>

\* ResetDone is the remount seeing the unlocked Session.
ResetDone ==
  /\ rs = "restarted" /\ tk = "unlocked"
  /\ rs' = "none"
  /\ UNCHANGED <<files, reg, fresh, tk, key, pinned, holders, pre, pend, lockedRec, mw, mig, mc, hand, crashes>>

\* MigRead is CopyCredential's source transaction.
MigRead ==
  /\ mig = "idle" /\ 1 \in reg /\ files[1] \in Modes
  /\ mc' = files[1]
  /\ mig' = "read"
  /\ UNCHANGED <<files, reg, fresh, tk, key, pinned, holders, pre, pend, lockedRec, mw, rs, hand, crashes>>

\* MigWrite is CopyCredential's destination transaction, which keeps an
\* equal credential and refuses a different one.
MigWrite ==
  /\ mig = "read"
  /\ IF files[2] \in {"none", mc}
       THEN /\ files' = [files EXCEPT ![2] = mc]
            /\ mig' = "copied"
       ELSE /\ mig' = "failed"
            /\ UNCHANGED files
  /\ UNCHANGED <<reg, fresh, tk, key, pinned, holders, pre, pend, lockedRec, mw, rs, mc, hand, crashes>>

\* MigTransition is RebindSession's TransitionSession swapping the entry.
MigTransition ==
  /\ mig = "copied" /\ 1 \in reg
  /\ reg' = (reg \ {1}) \cup {2}
  /\ mig' = "done"
  /\ UNCHANGED <<files, fresh, tk, key, pinned, holders, pre, pend, lockedRec, mw, rs, mc, hand, crashes>>

\* MigMount is the destination's first tracker run after the transition.
MigMount ==
  /\ mig = "done" /\ 2 \in reg
  /\ fresh' = IF files[2] = "none" THEN fresh \cup {2} ELSE fresh
  /\ mig' = "mounted"
  /\ UNCHANGED <<files, reg, tk, key, pinned, holders, pre, pend, lockedRec, mw, rs, mc, hand, crashes>>

\* HandSeed writes the handed-off Session's auto-unlock credential.
HandSeed ==
  /\ hand = "idle"
  /\ files' = [files EXCEPT ![3] = "auto"]
  /\ hand' = "seeded"
  /\ UNCHANGED <<reg, fresh, tk, key, pinned, holders, pre, pend, lockedRec, mw, rs, mig, mc, crashes>>

\* HandMount is the handoff's MountSession reading that credential.
HandMount ==
  /\ hand = "seeded"
  /\ fresh' = IF files[3] = "none" THEN fresh \cup {3} ELSE fresh
  /\ hand' = "mounted"
  /\ UNCHANGED <<files, reg, tk, key, pinned, holders, pre, pend, lockedRec, mw, rs, mig, mc, crashes>>

\* HandRegister is RegisterSession publishing the handed-off Session.
HandRegister ==
  /\ hand = "mounted"
  /\ reg' = reg \cup {3}
  /\ hand' = "done"
  /\ UNCHANGED <<files, fresh, tk, key, pinned, holders, pre, pend, lockedRec, mw, rs, mig, mc, crashes>>

\* Crash loses every in-memory state; durable files and entries stay.
Crash ==
  /\ crashes < MaxCrashes
  /\ crashes' = crashes + 1
  /\ tk' = "down" /\ key' = FALSE /\ pinned' = FALSE /\ holders' = 0
  /\ pre' = "none" /\ pend' = FALSE /\ lockedRec' = FALSE
  /\ mw' = "none" /\ rs' = "none"
  /\ mig' = IF mig \in {"done", "mounted", "failed"} THEN mig ELSE "idle"
  /\ hand' = IF hand = "done" THEN hand ELSE "idle"
  /\ UNCHANGED <<files, reg, fresh, mc>>

Tracker == Start \/ Consume \/ Drop

InFlight == PreDeliver \/ PreDone \/ ResetRestart \/ ResetDone \/ SetModeWrite

Next ==
  \/ Tracker \/ InFlight
  \/ Mount \/ Release \/ Lock \/ MountedUnlock \/ PreRequest \/ PreCancel
  \/ SetModeBegin \/ ResetWrite
  \/ MigRead \/ MigWrite \/ MigTransition \/ MigMount
  \/ HandSeed \/ HandMount \/ HandRegister
  \/ Crash

Spec == Init /\ [][Next]_vars /\ WF_vars(Tracker) /\ WF_vars(InFlight)

\* TypeOK bounds every variable.
TypeOK ==
  /\ files \in [{1, 2, 3} -> Modes \cup {"none"}]
  /\ tk \in {"down", "waitPin", "unlocked", "locked"}
  /\ holders \in 0..MaxHolders
  /\ pre \in {"none", "req", "wait"}

\* RegisteredHasCredential: every attachment points at a stored credential.
RegisteredHasCredential == \A s \in reg : files[s] \in Modes

\* NoFreshIdentity: no mount replaces a Session's identity with a new key.
NoFreshIdentity == fresh = {}

\* KeyOnlyWhenUnlocked: after a lock or a teardown no key stays in memory.
KeyOnlyWhenUnlocked == key <=> tk = "unlocked"

\* PinnedOnlyWhenUnlocked: a locked Session drops its own pin, so the tracker
\* ends once the last mount releases it.
PinnedOnlyWhenUnlocked == pinned => tk = "unlocked"

\* ResetNotStranded: a PIN reset never restarts the tracker into a wait for
\* the PIN the person forgot.
ResetNotStranded == rs = "restarted" => tk # "waitPin"

\* PinUnlockLands: an overlay unlock with the right PIN unlocks the Session
\* unless the overlay gives up.
PinUnlockLands == pre = "req" ~> (tk = "unlocked" \/ pre = "none")

\* ResetUnlocks: a PIN reset leaves an unlocked Session.
ResetUnlocks == rs = "wrote" ~> (tk = "unlocked" \/ rs = "none")
=============================================================================

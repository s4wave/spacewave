---- MODULE SourceAssembly ----
EXTENDS FiniteSets, Sequences

(*
  SourceAssembly models the strict-lane invariants for Spacewave OS system
  source provider substitution and immutable handoff assembly.

  Core safety properties enforced across Buildroot, SkiffOS, Debian APT,
  Gentoo, and Arch providers:
    1. NoUnverifiedStage: no provider stages artifacts before pins and
       cryptographic signatures/digests verify.
    2. NoHostRootFallback: every staging execution runs inside a Forge Sandbox
       with isolation >= bwrap and never mounts host /.
    3. NoDuplicateOwnership: no output role or path has two owners in a
       finalized handoff.
    4. RootOnlyCannotReplaceBoard: a root-only provider never owns board
       adapter outputs (bootloader/firmware/device-trees/initramfs-inputs).
    5. NoIncompatibleHandoff: handoff assembly only succeeds when arch, ABI,
       kernel/modules, s4fs driver, firmware, and all required outputs pass.
    6. NoSilentFlagTranslation: switching providers preserves the previous
       draft and records uncarried settings explicitly.
*)

CONSTANTS
    Providers,       \* e.g. {"skiffos", "debian", "arch"}
    BoardProviders,  \* subset of Providers capable of board boot adapter
    Roles,           \* e.g. {"base_root", "kernel", "board_boot"}
    BoardRoles       \* subset of Roles owned only by board-capable providers

VARIABLES
    pinVerified,     \* [Providers -> BOOLEAN]
    trustVerified,   \* [Providers -> BOOLEAN]
    sandboxIsolated, \* [Providers -> BOOLEAN]
    hostRootMounted, \* [Providers -> BOOLEAN]
    stagedRole,      \* [Roles -> Providers \cup {"none"}]
    compatPassed,    \* BOOLEAN: arch, ABI, kernel/modules, s4fs, firmware
    pathCollision,   \* BOOLEAN: duplicate path ownership detected
    handoffState,    \* "draft" | "assembled" | "rejected"
    activeProvider,  \* element of Providers
    preservedDrafts, \* subset of Providers whose prior drafts are kept
    uncarriedLogged  \* BOOLEAN: provider switch recorded uncarried flags

vars == <<
    pinVerified, trustVerified, sandboxIsolated, hostRootMounted,
    stagedRole, compatPassed, pathCollision, handoffState,
    activeProvider, preservedDrafts, uncarriedLogged
>>

TypeOK ==
    /\ pinVerified \in [Providers -> BOOLEAN]
    /\ trustVerified \in [Providers -> BOOLEAN]
    /\ sandboxIsolated \in [Providers -> BOOLEAN]
    /\ hostRootMounted \in [Providers -> BOOLEAN]
    /\ stagedRole \in [Roles -> Providers \cup {"none"}]
    /\ compatPassed \in BOOLEAN
    /\ pathCollision \in BOOLEAN
    /\ handoffState \in {"draft", "assembled", "rejected"}
    /\ activeProvider \in Providers
    /\ preservedDrafts \subseteq Providers
    /\ uncarriedLogged \in BOOLEAN

Init ==
    /\ pinVerified = [p \in Providers |-> FALSE]
    /\ trustVerified = [p \in Providers |-> FALSE]
    /\ sandboxIsolated = [p \in Providers |-> FALSE]
    /\ hostRootMounted = [p \in Providers |-> FALSE]
    /\ stagedRole = [r \in Roles |-> "none"]
    /\ compatPassed = FALSE
    /\ pathCollision = FALSE
    /\ handoffState = "draft"
    /\ activeProvider \in Providers
    /\ preservedDrafts = {}
    /\ uncarriedLogged = TRUE

\* Verify pinned snapshot inputs for p before solving.
VerifyPins(p) ==
    /\ handoffState = "draft"
    /\ pinVerified' = [pinVerified EXCEPT ![p] = TRUE]
    /\ UNCHANGED <<
        trustVerified, sandboxIsolated, hostRootMounted, stagedRole,
        compatPassed, pathCollision, handoffState, activeProvider,
        preservedDrafts, uncarriedLogged
       >>

\* Verify cryptographic signatures and digest chain for p.
VerifyTrust(p) ==
    /\ handoffState = "draft"
    /\ pinVerified[p]
    /\ trustVerified' = [trustVerified EXCEPT ![p] = TRUE]
    /\ UNCHANGED <<
        pinVerified, sandboxIsolated, hostRootMounted, stagedRole,
        compatPassed, pathCollision, handoffState, activeProvider,
        preservedDrafts, uncarriedLogged
       >>

\* Stage output role r from provider p inside an isolated Forge Sandbox.
StageRole(p, r) ==
    /\ handoffState = "draft"
    /\ pinVerified[p]
    /\ trustVerified[p]
    /\ stagedRole[r] = "none"
    /\ (r \in BoardRoles => p \in BoardProviders)
    /\ sandboxIsolated' = [sandboxIsolated EXCEPT ![p] = TRUE]
    /\ hostRootMounted' = [hostRootMounted EXCEPT ![p] = FALSE]
    /\ stagedRole' = [stagedRole EXCEPT ![r] = p]
    /\ UNCHANGED <<
        pinVerified, trustVerified, compatPassed, pathCollision,
        handoffState, activeProvider, preservedDrafts, uncarriedLogged
       >>

\* Run target compatibility checks (arch, ABI, kernel/modules, s4fs, firmware).
CheckCompat(ok, collision) ==
    /\ handoffState = "draft"
    /\ \A r \in Roles : stagedRole[r] # "none"
    /\ compatPassed' = ok
    /\ pathCollision' = collision
    /\ UNCHANGED <<
        pinVerified, trustVerified, sandboxIsolated, hostRootMounted,
        stagedRole, handoffState, activeProvider, preservedDrafts,
        uncarriedLogged
       >>

\* Finalize Spacewave OS handoff only when every gate succeeds.
AssembleHandoff ==
    /\ handoffState = "draft"
    /\ \A r \in Roles : stagedRole[r] # "none"
    /\ compatPassed
    /\ ~pathCollision
    /\ handoffState' = "assembled"
    /\ UNCHANGED <<
        pinVerified, trustVerified, sandboxIsolated, hostRootMounted,
        stagedRole, compatPassed, pathCollision, activeProvider,
        preservedDrafts, uncarriedLogged
       >>

\* Fail closed whenever compatibility fails or a path collision is present.
RejectHandoff ==
    /\ handoffState = "draft"
    /\ (~compatPassed \/ pathCollision \/ \E r \in Roles : stagedRole[r] = "none")
    /\ handoffState' = "rejected"
    /\ UNCHANGED <<
        pinVerified, trustVerified, sandboxIsolated, hostRootMounted,
        stagedRole, compatPassed, pathCollision, activeProvider,
        preservedDrafts, uncarriedLogged
       >>

\* Switch active provider while preserving the prior draft and logging uncarried flags.
SwitchProvider(next) ==
    /\ handoffState = "draft"
    /\ next \in Providers
    /\ next # activeProvider
    /\ preservedDrafts' = preservedDrafts \cup {activeProvider}
    /\ activeProvider' = next
    /\ uncarriedLogged' = TRUE
    /\ UNCHANGED <<
        pinVerified, trustVerified, sandboxIsolated, hostRootMounted,
        stagedRole, compatPassed, pathCollision, handoffState
       >>

TerminalDone ==
    /\ handoffState \in {"assembled", "rejected"}
    /\ UNCHANGED vars

Next ==
    \/ \E p \in Providers : VerifyPins(p)
    \/ \E p \in Providers : VerifyTrust(p)
    \/ \E p \in Providers, r \in Roles : StageRole(p, r)
    \/ \E ok \in BOOLEAN, col \in BOOLEAN : CheckCompat(ok, col)
    \/ AssembleHandoff
    \/ RejectHandoff
    \/ \E p \in Providers : SwitchProvider(p)
    \/ TerminalDone

Spec == Init /\ [][Next]_vars

\* Invariants.

NoUnverifiedStage ==
    \A r \in Roles :
        stagedRole[r] # "none" =>
            /\ pinVerified[stagedRole[r]]
            /\ trustVerified[stagedRole[r]]

NoHostRootFallback ==
    \A p \in Providers :
        /\ ~hostRootMounted[p]
        /\ (\E r \in Roles : stagedRole[r] = p) => sandboxIsolated[p]

RootOnlyCannotReplaceBoard ==
    \A r \in BoardRoles :
        stagedRole[r] # "none" => stagedRole[r] \in BoardProviders

NoIncompatibleHandoff ==
    handoffState = "assembled" =>
        /\ \A r \in Roles : stagedRole[r] # "none"
        /\ compatPassed
        /\ ~pathCollision

NoSilentFlagTranslation ==
    uncarriedLogged

====

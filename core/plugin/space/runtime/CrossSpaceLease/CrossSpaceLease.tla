---- MODULE CrossSpaceLease ----
\* Strict-lane protocol spec for CrossSpaceBridge's per-generation lease table.
\* Models DevicePolicy grant lifecycle (absent, narrow, wide), target Space
\* mount and SharedObject role changes, concurrent handle minting, synchronous
\* policy-watch reconciliation on PolicyStore.WaitChange, and immediate lease
\* cancellation on grant removal, scope narrowing, target unmount, or role loss.
EXTENDS Naturals

VARIABLES
  grantScope,
  targetMounted,
  targetRoleOK,
  leaseState,
  leaseScope,
  endCode,
  badDelivery

vars == <<grantScope, targetMounted, targetRoleOK, leaseState, leaseScope, endCode, badDelivery>>

\* Scope levels: 0 = no grant, 1 = narrow scope, 2 = wide scope.
Scopes == 0..2
LeaseStates == {"none", "open", "draining", "closed"}
EndCodes == {"none", "revoked", "target_unmounted", "target_denied"}

ScopeCovers(current, minted) ==
  /\ current > 0
  /\ current >= minted

CanDeliver ==
  /\ leaseState = "open"
  /\ ScopeCovers(grantScope, leaseScope)
  /\ targetMounted = TRUE
  /\ targetRoleOK = TRUE

Init ==
  /\ grantScope = 0
  /\ targetMounted = FALSE
  /\ targetRoleOK = TRUE
  /\ leaseState = "none"
  /\ leaseScope = 0
  /\ endCode = "none"
  /\ badDelivery = FALSE

GrantNarrow ==
  /\ grantScope = 0
  /\ grantScope' = 1
  /\ UNCHANGED <<targetMounted, targetRoleOK, leaseState, leaseScope, endCode, badDelivery>>

GrantWide ==
  /\ grantScope \in {0, 1}
  /\ grantScope' = 2
  /\ UNCHANGED <<targetMounted, targetRoleOK, leaseState, leaseScope, endCode, badDelivery>>

MountTarget ==
  /\ targetMounted = FALSE
  /\ targetMounted' = TRUE
  /\ targetRoleOK' = TRUE
  /\ UNCHANGED <<grantScope, leaseState, leaseScope, endCode, badDelivery>>

OpenLease ==
  /\ leaseState \in {"none", "closed"}
  /\ grantScope > 0
  /\ targetMounted = TRUE
  /\ targetRoleOK = TRUE
  /\ leaseState' = "open"
  /\ leaseScope' = grantScope
  /\ endCode' = "none"
  /\ UNCHANGED <<grantScope, targetMounted, targetRoleOK, badDelivery>>

DeliverEvent ==
  /\ leaseState = "open"
  /\ IF CanDeliver
       THEN UNCHANGED vars
       ELSE /\ badDelivery' = TRUE
            /\ UNCHANGED <<grantScope, targetMounted, targetRoleOK, leaseState, leaseScope, endCode>>

NarrowGrant ==
  /\ grantScope = 2
  /\ grantScope' = 1
  /\ IF leaseState = "open" /\ leaseScope = 2
       THEN /\ leaseState' = "draining"
            /\ endCode' = "revoked"
       ELSE UNCHANGED <<leaseState, endCode>>
  /\ UNCHANGED <<targetMounted, targetRoleOK, leaseScope, badDelivery>>

RevokeGrant ==
  /\ grantScope > 0
  /\ grantScope' = 0
  /\ IF leaseState = "open"
       THEN /\ leaseState' = "draining"
            /\ endCode' = "revoked"
       ELSE UNCHANGED <<leaseState, endCode>>
  /\ UNCHANGED <<targetMounted, targetRoleOK, leaseScope, badDelivery>>

UnmountTarget ==
  /\ targetMounted = TRUE
  /\ targetMounted' = FALSE
  /\ IF leaseState = "open"
       THEN /\ leaseState' = "draining"
            /\ endCode' = "target_unmounted"
       ELSE UNCHANGED <<leaseState, endCode>>
  /\ UNCHANGED <<grantScope, targetRoleOK, leaseScope, badDelivery>>

DowngradeTargetRole ==
  /\ targetMounted = TRUE
  /\ targetRoleOK = TRUE
  /\ targetRoleOK' = FALSE
  /\ IF leaseState = "open"
       THEN /\ leaseState' = "draining"
            /\ endCode' = "target_denied"
       ELSE UNCHANGED <<leaseState, endCode>>
  /\ UNCHANGED <<grantScope, targetMounted, leaseScope, badDelivery>>

RestoreTargetRole ==
  /\ targetMounted = TRUE
  /\ targetRoleOK = FALSE
  /\ targetRoleOK' = TRUE
  /\ UNCHANGED <<grantScope, targetMounted, leaseState, leaseScope, endCode, badDelivery>>

FinishDrain ==
  /\ leaseState = "draining"
  /\ leaseState' = "closed"
  /\ leaseScope' = 0
  /\ UNCHANGED <<grantScope, targetMounted, targetRoleOK, endCode, badDelivery>>

CloseConsumer ==
  /\ leaseState = "open"
  /\ leaseState' = "closed"
  /\ leaseScope' = 0
  /\ endCode' = "none"
  /\ UNCHANGED <<grantScope, targetMounted, targetRoleOK, badDelivery>>

Next ==
  \/ GrantNarrow
  \/ GrantWide
  \/ MountTarget
  \/ OpenLease
  \/ DeliverEvent
  \/ NarrowGrant
  \/ RevokeGrant
  \/ UnmountTarget
  \/ DowngradeTargetRole
  \/ RestoreTargetRole
  \/ FinishDrain
  \/ CloseConsumer

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ grantScope \in Scopes
  /\ targetMounted \in BOOLEAN
  /\ targetRoleOK \in BOOLEAN
  /\ leaseState \in LeaseStates
  /\ leaseScope \in Scopes
  /\ endCode \in EndCodes
  /\ badDelivery \in BOOLEAN

NoOpenLeaseWithoutValidGrantAndRole ==
  (leaseState = "open") =>
    (ScopeCovers(grantScope, leaseScope) /\ targetMounted = TRUE /\ targetRoleOK = TRUE)

NoDeliveryAfterRevocationOrNarrowing ==
  badDelivery = FALSE

DrainingAlwaysCarriesCause ==
  (leaseState = "draining") => (endCode # "none")
====

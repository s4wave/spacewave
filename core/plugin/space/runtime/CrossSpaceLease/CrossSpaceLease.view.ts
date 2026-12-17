type State = {
  grantScope: number
  targetMounted: boolean
  targetRoleOK: boolean
  leaseState: string
  leaseScope: number
  endCode: string
  badDelivery: boolean
}

export const title =
  'CrossSpaceLease protocol: grant scope, live handle leases, narrowing, and revocation'

export const state = (v: State) => {
  if (v.leaseState === 'open') {
    return v.leaseScope === 2
      ? 'Lease open (wide scope)'
      : 'Lease open (narrow scope)'
  }
  if (v.leaseState === 'draining') {
    if (v.endCode === 'revoked') return 'Lease cancelled (revoked or narrowed)'
    if (v.endCode === 'target_unmounted')
      return 'Lease cancelled (target unmounted)'
    return 'Lease cancelled (role denied)'
  }
  if (v.grantScope === 0) return 'No grant on Device (default-deny)'
  if (!v.targetMounted) return 'Granted, target unmounted'
  if (!v.targetRoleOK) return 'Granted, target role denied'
  return 'Ready to mint lease'
}

export const group = (v: State) => {
  if (v.leaseState === 'open') return 'active'
  if (v.leaseState === 'draining' || (!v.targetRoleOK && v.grantScope > 0)) {
    return 'recovery'
  }
  return 'idle'
}

export const colors: Record<string, string> = {
  idle: 'tan',
  active: 'teal',
  recovery: 'orange',
}

export const step = (action: string, _from: State, _to: State) =>
  ({
    GrantNarrow: 'grant narrow scope',
    GrantWide: 'grant wide scope',
    MountTarget: 'target Space mounts',
    OpenLease: 'mint scoped lease',
    DeliverEvent: null,
    NarrowGrant: 'narrow grant (cancels wide lease)',
    RevokeGrant: 'revoke grant',
    UnmountTarget: 'target unmounts',
    DowngradeTargetRole: 'target role lowered',
    RestoreTargetRole: 'target role restored',
    FinishDrain: 'lease drained',
    CloseConsumer: 'consumer closes handle',
  })[action] ?? null

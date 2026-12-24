import { useCallback, useMemo, useState } from 'react'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpacewaveOrgListContext } from '@s4wave/web/contexts/spacewave-org-list-context.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'

import { ORG_ROLE_OWNER } from '../org/org-constants.js'
import { pressFailureText } from './billing-utils.js'

/** AssignmentTarget is an account or organization that a billing account can pay for. */
export interface AssignmentTarget {
  ownerType: 'account' | 'organization'
  ownerId: string
  label: string
}

/** BillingAssignments is the state of the assign and detach controls. */
export interface BillingAssignments {
  callerAccountId: string
  // targets are the caller's own account and the organizations they own. It is
  // empty until the session is ready.
  targets: AssignmentTarget[]
  // assigningId is the billing account being assigned, or empty.
  assigningId: string
  assignError: string
  assign: (billingAccountId: string, target: AssignmentTarget) => void
  // detachTarget is the assignment the person is asked to confirm detaching.
  detachTarget: AssignmentTarget | null
  detaching: boolean
  detachError: string
  requestDetach: (target: AssignmentTarget) => void
  cancelDetach: () => void
  confirmDetach: () => void
}

/**
 * useBillingAssignments assigns billing accounts to the caller's account and
 * organizations, and detaches them. It calls onChanged after each change.
 */
export function useBillingAssignments(
  onChanged?: () => void,
): BillingAssignments {
  const session = useResourceValue(SessionContext.useContext())
  const { organizations } = SpacewaveOrgListContext.useContext()
  const { accountId: callerAccountId } = useSessionInfo(session)

  const [assigningId, setAssigningId] = useState('')
  const [assignError, setAssignError] = useState('')
  const [detachTarget, setDetachTarget] = useState<AssignmentTarget | null>(
    null,
  )
  const [detaching, setDetaching] = useState(false)
  const [detachError, setDetachError] = useState('')

  const targets = useMemo(() => {
    const list: AssignmentTarget[] = []
    if (!session) return list
    if (callerAccountId) {
      list.push({
        ownerType: 'account',
        ownerId: callerAccountId,
        label: 'Personal account',
      })
    }
    for (const org of organizations) {
      if (org.role !== ORG_ROLE_OWNER || !org.id) continue
      list.push({
        ownerType: 'organization',
        ownerId: org.id,
        label: org.displayName || org.id,
      })
    }
    return list
  }, [session, callerAccountId, organizations])

  const assign = useCallback(
    async (billingAccountId: string, target: AssignmentTarget) => {
      if (!session || !billingAccountId || assigningId) return
      setAssigningId(billingAccountId)
      setAssignError('')
      try {
        await session.spacewave.assignBillingAccount(
          billingAccountId,
          target.ownerType,
          target.ownerId,
        )
        onChanged?.()
      } catch (err) {
        setAssignError(failureText("Couldn't assign the billing account.", err))
      } finally {
        setAssigningId('')
      }
    },
    [session, assigningId, onChanged],
  )

  const confirmDetach = useCallback(async () => {
    if (!session || !detachTarget || detaching) return
    setDetaching(true)
    setDetachError('')
    try {
      await session.spacewave.detachBillingAccount(
        detachTarget.ownerType,
        detachTarget.ownerId,
      )
      onChanged?.()
    } catch (err) {
      setDetachError(failureText("Couldn't detach the billing account.", err))
    } finally {
      // Close the dialog on a failure too, because it covers the error.
      setDetachTarget(null)
      setDetaching(false)
    }
  }, [session, detachTarget, detaching, onChanged])

  const cancelDetach = useCallback(() => {
    if (!detaching) setDetachTarget(null)
  }, [detaching])

  return {
    callerAccountId,
    targets,
    assigningId,
    assignError,
    assign: (id, target) => void assign(id, target),
    detachTarget,
    detaching,
    detachError,
    requestDetach: setDetachTarget,
    cancelDetach,
    confirmDetach: () => void confirmDetach(),
  }
}

function failureText(tried: string, err: unknown): string {
  return pressFailureText(
    tried,
    err instanceof Error ? err.message : String(err),
  )
}

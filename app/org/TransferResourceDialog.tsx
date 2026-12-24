import { useCallback, useId, useState } from 'react'
import { LuArrowRight, LuChevronDown } from 'react-icons/lu'
import { cn } from '@s4wave/web/style/utils.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpacewaveOrgListContext } from '@s4wave/web/contexts/spacewave-org-list-context.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'

import { orgFailure } from './org-copy.js'

// TransferResourceDialog lets the user move a space between their own
// account and an organization. The own-account target is encoded as the
// caller's own accountId under the typed principal model. A failed move
// reads as an alert notice with the error's own words.
export function TransferResourceDialog(props: {
  resourceId: string
  currentOwnerType: string
  currentOwnerId: string
  selfAccountId: string
  onDone?: () => void
}) {
  const {
    resourceId,
    currentOwnerType,
    currentOwnerId,
    selfAccountId,
    onDone,
  } = props
  const session = SessionContext.useContext().value
  const orgListCtx = SpacewaveOrgListContext.useContextSafe()
  const organizations = orgListCtx?.organizations ?? []

  // An empty string in the select means "Personal" -> an account principal
  // targeting the caller's own account.
  const [targetOrgId, setTargetOrgId] = useState('')
  const [transferring, setTransferring] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const selectId = useId()

  const targetOwnerType = targetOrgId ? 'organization' : 'account'
  const targetOwnerId = targetOrgId ? targetOrgId : selfAccountId
  const sameAsCurrent =
    targetOwnerType === currentOwnerType && targetOwnerId === currentOwnerId

  const handleTransfer = useCallback(async () => {
    if (!session || transferring) return
    if (sameAsCurrent) return
    setTransferring(true)
    setError(null)
    try {
      await session.spacewave.transferResource(
        resourceId,
        targetOwnerType,
        targetOwnerId,
      )
      onDone?.()
    } catch (err) {
      setError(orgFailure("Couldn't move this space", err))
    } finally {
      setTransferring(false)
    }
  }, [
    session,
    resourceId,
    sameAsCurrent,
    targetOwnerType,
    targetOwnerId,
    transferring,
    onDone,
  ])

  const inputClass = cn(
    'border-foreground/20 bg-background/30 text-foreground placeholder:text-foreground-alt/60 w-full rounded-md border px-3 py-2 text-sm transition-colors outline-none appearance-none pr-8',
    'focus:border-brand/50',
  )

  return (
    <div className="min-w-0 space-y-3">
      <label
        htmlFor={selectId}
        className="text-foreground block text-xs font-medium select-none"
      >
        Move this space to
      </label>
      <div className="relative min-w-0">
        <select
          id={selectId}
          value={targetOrgId}
          onChange={(e) => setTargetOrgId(e.target.value)}
          className={inputClass}
        >
          <option value="">Your account</option>
          {organizations.map((org) => (
            <option key={org.id} value={org.id}>
              {org.displayName || org.id}
            </option>
          ))}
        </select>
        <LuChevronDown className="text-foreground-alt/50 pointer-events-none absolute top-1/2 right-2.5 size-3.5 -translate-y-1/2" />
      </div>
      {sameAsCurrent && (
        <p className="text-foreground-alt/60 text-xs break-words">
          {targetOwnerType === 'organization'
            ? 'This space already belongs to that organization.'
            : 'This space already belongs to your account.'}
        </p>
      )}
      <DashboardButton
        icon={<LuArrowRight className="size-3" />}
        onClick={() => void handleTransfer()}
        disabled={transferring || sameAsCurrent}
      >
        {transferring ? 'Moving…' : 'Move space'}
      </DashboardButton>
      {error && (
        <ViewerNotice testId="org-transfer-error" role="alert" tone="alert">
          {error}
        </ViewerNotice>
      )}
    </div>
  )
}

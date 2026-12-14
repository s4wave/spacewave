import { useCallback, useState } from 'react'
import { LuCheck, LuChevronsUpDown, LuX } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import {
  SessionContext,
  useSessionNavigate,
} from '@s4wave/web/contexts/resource-contexts.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  SettingsCard,
  SettingsRow,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@s4wave/web/ui/DropdownMenu.js'
import { usePromise } from '@s4wave/web/hooks/usePromise.js'
import { BillingStatus } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'

import { BillingAccountCard } from '../billing/BillingAccountCard.js'
import { BillingStateProvider } from '../billing/BillingStateProvider.js'
import { useBillingStateContext } from '../billing/billing-state-context.js'
import { OrgCardNotice } from './OrgCardNotice.js'
import { orgFailure } from './org-copy.js'

export interface OrgBillingSectionProps {
  orgId: string
  billingAccountId?: string
}

// OrgBillingSection is the Organization Inspector's Billing lens. It watches
// the org's assigned BillingAccount via BillingStateProvider and shows its
// status, interval and next date with a Manage press to the account's page,
// an owner-only picker that reassigns the org to another managed account, and
// a Detach row.
export function OrgBillingSection({
  orgId,
  billingAccountId,
}: OrgBillingSectionProps) {
  return (
    <BillingStateProvider billingAccountId={billingAccountId}>
      <OrgBillingBody orgId={orgId} billingAccountId={billingAccountId} />
    </BillingStateProvider>
  )
}

// OrgBillingSummary renders the assigned account, or why none shows.
function OrgBillingSummary({
  billingAccountId,
}: {
  billingAccountId?: string
}) {
  const { response, loading } = useBillingStateContext()
  const navigateSession = useSessionNavigate()
  const billing = response?.billingAccount

  const handleManage = useCallback(() => {
    if (!billingAccountId) return
    navigateSession({ path: `billing/${billingAccountId}` })
  }, [navigateSession, billingAccountId])

  if (!billingAccountId) {
    return (
      <SettingsCard>
        <p className="text-foreground-alt px-3.5 py-3 text-xs">
          This organization has no billing account yet. Pick one of yours to pay
          for its spaces.
        </p>
      </SettingsCard>
    )
  }
  if (loading && !billing) {
    return (
      <SettingsCard>
        <div className="px-3.5 py-3">
          <LoadingInline label="Loading billing info" tone="muted" size="sm" />
        </div>
      </SettingsCard>
    )
  }
  if (!billing || billing.status === BillingStatus.BillingStatus_NONE) {
    return (
      <SettingsCard>
        <p className="text-foreground-alt px-3.5 py-3 text-xs">
          This billing account has no active plan, so cloud features for this
          organization are off until it has one.
        </p>
      </SettingsCard>
    )
  }
  return (
    <BillingAccountCard
      label="Billing account"
      billing={billing}
      onManage={handleManage}
    />
  )
}

// OrgBillingBody is the Billing section: the picker at its heading, and
// under it why a change failed, the assigned account and Detach.
function OrgBillingBody({
  orgId,
  billingAccountId,
}: {
  orgId: string
  billingAccountId?: string
}) {
  const [assignError, setAssignError] = useState('')
  return (
    <SettingsSection
      title="Billing"
      action={
        <OrgBillingAccountPicker
          orgId={orgId}
          currentBaId={billingAccountId}
          onError={setAssignError}
        />
      }
    >
      <div className="space-y-2">
        {assignError && (
          <SettingsCard className="overflow-hidden">
            <OrgCardNotice testId="org-billing-assign-error">
              {assignError}
            </OrgCardNotice>
          </SettingsCard>
        )}
        <OrgBillingSummary billingAccountId={billingAccountId} />
        {billingAccountId && <OrgBillingDetachAction orgId={orgId} />}
      </div>
    </SettingsSection>
  )
}

// OrgBillingAccountPicker reassigns the organization to one of the owner's
// managed billing accounts, reporting a failed change through onError.
function OrgBillingAccountPicker({
  orgId,
  currentBaId,
  onError,
}: {
  orgId: string
  currentBaId?: string
  onError: (error: string) => void
}) {
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const [assigning, setAssigning] = useState(false)

  const { data } = usePromise(
    useCallback(
      (signal: AbortSignal) =>
        session?.spacewave.listManagedBillingAccounts(signal) ??
        Promise.resolve(null),
      [session],
    ),
  )
  const bas = data?.accounts ?? []

  const handleAssign = useCallback(
    async (baId: string) => {
      if (!session || assigning || !baId || baId === currentBaId) return
      setAssigning(true)
      onError('')
      try {
        await session.spacewave.assignBillingAccount(
          baId,
          'organization',
          orgId,
        )
      } catch (e) {
        onError(orgFailure("Couldn't change the billing account", e))
      } finally {
        setAssigning(false)
      }
    },
    [session, assigning, orgId, currentBaId, onError],
  )

  if (bas.length === 0) return null

  let triggerLabel = currentBaId ? 'Change account' : 'Assign account'
  if (assigning) triggerLabel = 'Assigning…'

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild disabled={!session || assigning}>
        <DashboardButton
          icon={<LuChevronsUpDown aria-hidden className="size-3.5" />}
        >
          {triggerLabel}
        </DashboardButton>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuLabel>Assign this organization to</DropdownMenuLabel>
        <DropdownMenuSeparator />
        {bas.map((ba) => {
          const baId = ba.id ?? ''
          const isSelected = baId === currentBaId
          const label = ba.displayName || baId
          return (
            <DropdownMenuItem
              key={baId}
              onSelect={() => void handleAssign(baId)}
            >
              <LuCheck
                className={cn(
                  'size-3',
                  isSelected ? 'text-brand' : 'text-transparent',
                )}
              />
              <span className="text-xs">{label}</span>
            </DropdownMenuItem>
          )
        })}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function OrgBillingDetachAction({ orgId }: { orgId: string }) {
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const [open, setOpen] = useState(false)
  const [detaching, setDetaching] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const handleCancel = useCallback(() => {
    if (detaching) return
    setOpen(false)
    setError(null)
  }, [detaching])

  const handleConfirm = useCallback(async () => {
    if (!session || detaching) return
    setDetaching(true)
    setError(null)
    try {
      await session.spacewave.detachBillingAccount('organization', orgId)
      setOpen(false)
    } catch (e) {
      setError(orgFailure("Couldn't detach billing", e))
    } finally {
      setDetaching(false)
    }
  }, [session, detaching, orgId])

  return (
    <>
      <SettingsCard>
        <SettingsRow
          title="Detach billing"
          description="Stop paying from this account."
          action={
            <DashboardButton
              variant="destructive"
              icon={<LuX aria-hidden className="size-3.5" />}
              onClick={() => setOpen(true)}
              disabled={!session}
              className="w-full justify-center"
            >
              Detach…
            </DashboardButton>
          }
        />
      </SettingsCard>
      <Dialog
        open={open}
        onOpenChange={(next) => {
          if (!next) handleCancel()
        }}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Detach billing from this organization?</DialogTitle>
            <DialogDescription>
              This account stops paying for the organization. Its spaces lose
              this account&apos;s plan and may be limited or blocked until you
              assign another billing account.
            </DialogDescription>
          </DialogHeader>
          {error && (
            <ViewerNotice
              testId="org-billing-detach-error"
              role="alert"
              tone="alert"
            >
              {error}
            </ViewerNotice>
          )}
          <DialogFooter>
            <button
              type="button"
              onClick={handleCancel}
              disabled={detaching}
              className="text-foreground-alt hover:text-foreground cursor-pointer rounded px-3 py-1.5 text-xs transition-colors disabled:cursor-not-allowed disabled:opacity-50"
            >
              Cancel
            </button>
            <button
              type="button"
              onClick={() => void handleConfirm()}
              disabled={detaching}
              className="border-destructive/30 bg-destructive/10 hover:bg-destructive/20 text-destructive flex cursor-pointer items-center gap-1 rounded-md border px-3 py-1.5 text-xs font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-50"
            >
              <LuX className="size-3" />
              <span>{detaching ? 'Detaching…' : 'Detach'}</span>
            </button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}

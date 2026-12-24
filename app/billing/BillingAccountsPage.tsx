import { useBillingConsent } from '../provider/spacewave/useBillingConsent.js'
/* eslint-disable react-doctor/no-giant-component */
import { useCallback, useState } from 'react'
import { LuCreditCard, LuPlus } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { useNavigate } from '@s4wave/web/router/router-context.js'
import { useSessionNavigate } from '@s4wave/web/contexts/resource-contexts.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { usePromise } from '@s4wave/web/hooks/usePromise.js'
import {
  CheckoutStatus,
  type ManagedBillingAccount,
} from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import { BackButton } from '@s4wave/web/ui/BackButton.js'
import { EmptyState } from '@s4wave/web/ui/EmptyState.js'
import { LoadingCard } from '@s4wave/web/ui/loading/LoadingCard.js'
import { useCloudProviderConfig } from '../provider/spacewave/useSpacewaveAuth.js'
import { getCheckoutResultBaseUrl } from '../provider/spacewave/checkout-url.js'
import {
  AssigneeBadges,
  AssignMenu,
  AssignmentFeedback,
} from './AssignmentControls.js'
import { useBillingAssignments } from './useBillingAssignments.js'
import {
  lifecycleStateLabel,
  subscriptionStatusBadgeColor,
  statusLabel,
} from './billing-utils.js'

function formatBillingAccountDate(
  timestampMs: number | string | bigint,
): string {
  return new Date(Number(timestampMs)).toLocaleDateString()
}

// BillingAccountsPage lists every BillingAccount the caller manages.
// Each row links into the detail view at /billing/:baId.
export function BillingAccountsPage() {
  const { requestConsent, consentDialog } = useBillingConsent()
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const navigate = useNavigate()
  const navigateSession = useSessionNavigate()
  const cloudProviderConfig = useCloudProviderConfig()
  const checkoutResultBaseUrl = getCheckoutResultBaseUrl(cloudProviderConfig)

  const [creating, setCreating] = useState(false)
  const [createError, setCreateError] = useState<string | null>(null)
  const [reloadKey, setReloadKey] = useState(0)
  const assignments = useBillingAssignments(
    useCallback(() => setReloadKey((k) => k + 1), []),
  )

  const { data, loading, error } = usePromise(
    useCallback(
      (signal: AbortSignal) =>
        session?.spacewave.listManagedBillingAccounts(signal) ??
        Promise.resolve(null),
      [session, reloadKey], // eslint-disable-line react-hooks/exhaustive-deps -- reloadKey triggers re-fetch after assign
    ),
  )

  const handleBack = useCallback(() => {
    navigate({ path: '../' })
  }, [navigate])

  const handleOpen = useCallback(
    (baId: string) => {
      navigateSession({ path: `billing/${baId}` })
    },
    [navigateSession],
  )

  const handleCreate = useCallback(async () => {
    if (!session || !checkoutResultBaseUrl || creating) return
    const consent = await requestConsent()
    if (!consent) return
    setCreating(true)
    setCreateError(null)
    try {
      const sw = session.spacewave
      const baId = await sw.createBillingAccount('Billing Account')
      const successUrl = checkoutResultBaseUrl + '/checkout/success'
      const cancelUrl = checkoutResultBaseUrl + '/checkout/cancel'
      const resp = await sw.createCheckoutSession({
        billingAccountId: baId,
        consent,
        successUrl,
        cancelUrl,
      })
      if (resp.status === CheckoutStatus.CheckoutStatus_COMPLETED) {
        navigateSession({ path: `billing/${baId}` })
        return
      }
      const url = resp.checkoutUrl ?? ''
      if (url) {
        window.open(url, '_blank', 'noopener,noreferrer')
      }
      navigateSession({ path: `billing/${baId}` })
    } catch (e) {
      setCreateError(e instanceof Error ? e.message : String(e))
    } finally {
      setCreating(false)
    }
  }, [
    session,
    checkoutResultBaseUrl,
    creating,
    navigateSession,
    requestConsent,
  ])

  const accounts: ManagedBillingAccount[] = data?.accounts ?? []

  return (
    <div className="relative flex h-full w-full items-start justify-center overflow-y-auto pt-16 pb-8">
      {consentDialog}
      <BackButton floating onClick={handleBack}>
        Back
      </BackButton>
      <div className="w-full max-w-md px-4">
        <div className="mb-6 flex items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <LuCreditCard className="text-foreground size-5" />
            <h1 className="text-foreground text-lg font-semibold tracking-tight">
              Billing Accounts
            </h1>
          </div>
          <button
            type="button"
            onClick={() => void handleCreate()}
            disabled={creating || !checkoutResultBaseUrl}
            className="border-brand/30 bg-brand/10 hover:bg-brand/20 text-brand flex cursor-pointer items-center gap-1 rounded-md border px-2 py-1 text-xs font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-50"
          >
            <LuPlus className="size-3.5" />
            <span>{creating ? 'Creating…' : 'New billing account'}</span>
          </button>
        </div>
        {createError && (
          <div className="border-destructive/20 bg-destructive/5 text-destructive mb-3 rounded-md border px-3 py-2 text-sm">
            {createError}
          </div>
        )}
        <AssignmentFeedback assignments={assignments} />
        {loading && (
          <div className="mx-auto w-full max-w-sm">
            <LoadingCard
              view={{
                state: 'active',
                title: 'Loading billing accounts',
                detail: 'Reading your billing accounts from the cloud.',
              }}
            />
          </div>
        )}
        {error && (
          <div className="border-destructive/20 bg-destructive/5 text-destructive rounded-md border px-3 py-2 text-sm">
            {error.message}
          </div>
        )}
        {!loading && !error && accounts.length === 0 && (
          <EmptyState
            icon={<LuCreditCard className="text-foreground-alt size-7" />}
            title="No billing accounts yet"
            description="A billing account holds your subscription. Create one, run checkout to activate it, then assign it to your personal account or to an organization you own."
            action={{
              label: creating
                ? 'Creating...'
                : 'Create your first BillingAccount',
              onClick: () => void handleCreate(),
            }}
            variant="panel"
          />
        )}
        {accounts.length > 0 && (
          <ul className="space-y-2">
            {accounts.map((ba) => {
              const baId = ba.id ?? ''
              const assignees = ba.assignees ?? []
              return (
                <li
                  key={baId}
                  className="border-foreground/10 bg-foreground/5 hover:border-brand/30 hover:bg-brand/5 overflow-hidden rounded-md border transition-colors"
                >
                  <button
                    type="button"
                    onClick={() => handleOpen(baId)}
                    className="flex w-full cursor-pointer flex-col gap-1 p-3 text-left"
                  >
                    <div className="flex items-center gap-2">
                      <span className="text-foreground text-sm font-medium">
                        {ba.displayName || baId}
                      </span>
                      <span
                        className={cn(
                          'rounded-full px-2 py-0.5 micro-ten font-semibold tracking-wider uppercase',
                          subscriptionStatusBadgeColor(ba.subscriptionStatus),
                        )}
                      >
                        {statusLabel(ba.subscriptionStatus)}
                      </span>
                    </div>
                    <div
                      suppressHydrationWarning
                      className="text-foreground-alt/60 text-xs"
                    >
                      {[
                        lifecycleStateLabel(ba.lifecycleState),
                        ba.createdAt &&
                          `Created ${formatBillingAccountDate(ba.createdAt)}`,
                      ]
                        .filter(Boolean)
                        .join(' \u00b7 ')}
                    </div>
                  </button>
                  <div className="border-foreground/5 flex items-center justify-between gap-2 border-t px-3 py-2">
                    <div className="flex min-w-0 flex-1 flex-wrap items-center gap-1">
                      {assignees.length === 0 && (
                        <span className="text-foreground-alt/60 text-xs">
                          Unassigned
                        </span>
                      )}
                      <AssigneeBadges
                        assignees={assignees}
                        assignments={assignments}
                      />
                    </div>
                    <AssignMenu
                      billingAccountId={baId}
                      assignees={assignees}
                      assignments={assignments}
                      align="end"
                      triggerStyle="ghost"
                    />
                  </div>
                </li>
              )
            })}
          </ul>
        )}
      </div>
    </div>
  )
}

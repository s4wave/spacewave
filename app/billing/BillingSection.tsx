import { useSessionNavigate } from '@s4wave/web/contexts/resource-contexts.js'
import { SpacewaveOrgListContext } from '@s4wave/web/contexts/spacewave-org-list-context.js'
import { SettingsSection } from '@s4wave/web/ui/SettingsSection.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'
import { BillingStatus } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import { useBillingStateContextSafe } from './billing-state-context.js'
import { BillingAccountCard } from './BillingAccountCard.js'

// BillingSectionProps are the props of a BillingSection.
export interface BillingSectionProps {
  isLocal: boolean
  onNavigateToPath?: (path: string) => void
}

// BillingSection shows a collapsible billing section with personal and org
// billing account cards. The section is Cloud-only.
export function BillingSection({
  isLocal,
  onNavigateToPath,
}: BillingSectionProps) {
  const navigateSession = useSessionNavigate()
  const billingState = useBillingStateContextSafe()

  const orgList = SpacewaveOrgListContext.useContextSafe()
  const orgs = orgList?.organizations ?? []

  if (isLocal) return null
  if (!billingState) {
    throw new Error(
      'Billing state context not found. Wrap component in BillingStateProvider.',
    )
  }

  const billing = billingState.response?.billingAccount

  const handleNavigate = (path: string) => {
    if (onNavigateToPath) {
      onNavigateToPath(path)
      return
    }
    navigateSession({ path })
  }

  return (
    <SettingsSection title="Billing">
      <div className="space-y-2">
        {billing && billing.status !== BillingStatus.BillingStatus_NONE && (
          <BillingAccountCard
            label="Personal"
            billing={billing}
            onManage={() => {
              if (billing.id) {
                handleNavigate(`billing/${billing.id}`)
                return
              }
              handleNavigate('billing')
            }}
          />
        )}
        {billing && billing.status === BillingStatus.BillingStatus_NONE && (
          <button
            type="button"
            onClick={() => {
              handleNavigate('plan')
            }}
            className="border-brand/20 bg-brand/5 hover:bg-brand/10 w-full cursor-pointer rounded-md border p-2.5 text-left transition-colors"
          >
            <span className="text-foreground text-xs font-medium">
              Upgrade to Cloud
            </span>
            <p className="text-foreground-alt/60 mt-0.5 text-xs">
              Sync and back up your Spaces with Spacewave Cloud.
            </p>
          </button>
        )}
        {!billing && (
          <LoadingInline label="Loading billing" tone="muted" size="sm" />
        )}
        {orgs.flatMap((org) =>
          org.billingAccountId
            ? [
                <button
                  type="button"
                  key={org.id}
                  onClick={() => {
                    handleNavigate(`org/${org.id}/billing`)
                  }}
                  className="border-foreground/6 bg-background-card/20 hover:border-foreground/12 w-full cursor-pointer rounded-md border p-2.5 text-left transition-colors"
                >
                  <div className="flex min-w-0 items-center justify-between gap-3">
                    <span className="text-foreground min-w-0 text-xs font-medium break-words">
                      {org.displayName || org.id}
                    </span>
                    <span className="text-brand shrink-0 text-xs">Manage</span>
                  </div>
                </button>,
              ]
            : [],
        )}
      </div>
    </SettingsSection>
  )
}

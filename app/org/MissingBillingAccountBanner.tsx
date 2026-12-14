import { LuArrowRight, LuCreditCard } from 'react-icons/lu'

import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'

import { missingBillingLead } from './org-copy.js'

// MissingBillingAccountBanner is the warning notice atop an organization
// without a billing account. Owners get Set up billing, which opens the
// billing page where they pick one of their accounts; members read that an
// owner has to do it. In a narrow pane the press wraps under the text.
export function MissingBillingAccountBanner(props: {
  isOwner: boolean
  onConfigureBilling: () => void
}) {
  return (
    <ViewerNotice
      testId="org-missing-billing"
      role="status"
      tone="warning"
      icon={<LuCreditCard />}
      actions={
        props.isOwner ? (
          <DashboardButton
            icon={<LuArrowRight aria-hidden className="size-3.5" />}
            onClick={props.onConfigureBilling}
          >
            Set up billing
          </DashboardButton>
        ) : null
      }
    >
      {missingBillingLead(props.isOwner)}
    </ViewerNotice>
  )
}

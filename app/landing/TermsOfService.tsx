import { LuFileText } from 'react-icons/lu'

import policies from './customer-policies.json'
import { LegalPageLayout } from './LegalPageLayout.js'
import { formatPolicyLastUpdated } from './policy-date.js'
import { LegalPolicyContent } from './LegalPolicyContent.js'

// TermsOfService renders the canonical service terms and processing addendum.
export function TermsOfService() {
  return (
    <LegalPageLayout
      icon={<LuFileText className="size-10" />}
      title="Terms of Service"
      subtitle="Your service, subscription, and content rights."
      lastUpdated={formatPolicyLastUpdated(
        policies.terms.effectiveDate,
        policies.terms.version,
      )}
      draftBanner={policies.terms.draft}
    >
      <LegalPolicyContent sections={policies.terms.sections} />
    </LegalPageLayout>
  )
}

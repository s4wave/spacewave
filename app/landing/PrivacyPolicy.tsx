import policies from './customer-policies.json'
import { LegalPageLayout } from './LegalPageLayout.js'
import { formatPolicyLastUpdated } from './policy-date.js'
import { LegalPolicyContent } from './LegalPolicyContent.js'

// PrivacyPolicy renders the canonical privacy and retention account.
export function PrivacyPolicy() {
  return (
    <LegalPageLayout
      title="Privacy Policy"
      subtitle="What stays on your devices and what our cloud service handles."
      lastUpdated={formatPolicyLastUpdated(
        policies.privacy.effectiveDate,
        policies.privacy.version,
      )}
      draftBanner={policies.privacy.draft}
    >
      <LegalPolicyContent sections={policies.privacy.sections} />
    </LegalPageLayout>
  )
}

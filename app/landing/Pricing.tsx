import { useCallback } from 'react'
import { LuCheck, LuCloud, LuCloudOff } from 'react-icons/lu'
import { useNavigate } from '@s4wave/web/router/router-context.js'
import { cn } from '@s4wave/web/style/utils.js'
import { FaqList } from './FaqList.js'
import { LegalPageLayout } from './LegalPageLayout.js'
import { PageSectionHeading } from './PageSection.js'
import {
  FREE_FEATURES,
  CLOUD_FEATURES,
  OVERAGE_ITEMS,
  PLAN_PRICE_MONTHLY,
  STORAGE_BASELINE_GB,
  STORAGE_RATE_DISPLAY,
} from '../provider/spacewave/pricing.js'

// The first Cloud feature is the line that introduces the rest.
const [cloudLead, ...cloudFeatures] = CLOUD_FEATURES

const FAQ_ITEMS = [
  {
    question: 'Is the free tier really unlimited?',
    answer:
      'Yes. Spacewave runs on your devices, and every local feature works without an account, including plugins, encryption, and peer-to-peer sync. There is no credit card required and no time limit. Cloud sync, backup, and sign-in use our servers.',
  },
  {
    question: 'What does Cloud add?',
    answer:
      'Cloud provides always-on sync and backup through our infrastructure. Your devices sync through the cloud when direct peer-to-peer is unavailable, and your cloud data is there on any device you sign in to. Keep your own copy of anything you cannot afford to lose.',
  },
  {
    question: 'What happens to my data if I cancel Cloud?',
    answer:
      'Your local data stays on your devices and is always yours. Cloud-synced data has a 30-day read-only grace period after cancellation. You can export everything at any time.',
  },
  {
    question: 'Can I run without the cloud?',
    answer:
      'Yes. The Spacewave app is open source, and your devices can store and sync your data peer to peer without any server of ours. The Cloud plan adds our managed sync, backup, and relay service, which is not open source.',
  },
  {
    question: 'How does usage-based pricing work?',
    answer: (
      <>
        Your Cloud plan includes{' '}
        <strong className="text-foreground">{STORAGE_BASELINE_GB} GiB</strong>{' '}
        of cloud storage. Storage above it costs {STORAGE_RATE_DISPLAY},
        measured hourly, up to the monthly spending limit you choose. Reads and
        writes are not billed. When extra storage is off or at its limit,
        uploads pause until the period renews or you raise the limit.
      </>
    ),
  },
] as const

// ASSURANCES are the short promises under the plans.
const ASSURANCES = ['Cancel anytime', 'No hidden fees', 'Open-source']

// FeatureList renders a list of features with check marks, in the brand color
// for the highlighted plan.
function FeatureList({
  features,
  highlighted,
}: {
  features: string[]
  highlighted?: boolean
}) {
  return (
    <ul className="flex flex-col gap-3">
      {features.map((feature) => (
        <li key={feature} className="flex items-start gap-2.5">
          <LuCheck
            aria-hidden
            className={cn(
              'mt-0.5 size-4 shrink-0',
              highlighted ? 'text-brand' : 'text-foreground-alt/70',
            )}
          />
          <span className="text-foreground-alt text-sm">{feature}</span>
        </li>
      ))}
    </ul>
  )
}

// Pricing renders the pricing page.
export function Pricing() {
  const navigate = useNavigate()
  const goToQuickstart = useCallback(() => {
    navigate({ path: '/quickstart/local' })
  }, [navigate])
  const goToLogin = useCallback(() => {
    navigate({ path: '/login' })
  }, [navigate])

  return (
    <LegalPageLayout
      title="Spacewave Pricing"
      subtitle="Spacewave is free forever. Cloud sync and backup when you need it."
    >
      {/* Pricing cards */}
      <section className="relative z-10 mx-auto w-full max-w-4xl px-4 pb-14 @lg:px-8 @lg:pb-16">
        <div className="grid gap-6 @lg:grid-cols-2">
          {/* Cloud tier */}
          <div className="border-brand/30 bg-background-card/50 relative flex flex-col rounded-lg border p-6 @lg:p-8">
            <div className="bg-brand absolute -top-3 right-4 rounded-full px-3 py-0.5 text-xs font-semibold text-black">
              Popular
            </div>
            <div className="mb-4 flex items-center gap-2">
              <LuCloud className="text-brand size-5" />
              <h2 className="text-foreground text-xl font-semibold">Cloud</h2>
            </div>
            <div className="mt-1 mb-4 flex items-baseline gap-2">
              <span className="text-foreground text-5xl leading-none font-semibold tracking-tight tabular-nums">
                ${PLAN_PRICE_MONTHLY}
              </span>
              <span className="text-foreground-alt text-sm">/ month</span>
            </div>
            <p className="text-foreground-alt border-foreground/8 mb-6 border-b pb-6 text-sm leading-relaxed @lg:min-h-18">
              {cloudLead}
            </p>
            <FeatureList features={cloudFeatures} highlighted />
            <div className="flex-1" />
            <button
              type="button"
              onClick={goToLogin}
              className="border-brand/40 bg-brand/10 text-foreground hover:border-brand/60 hover:bg-brand/15 mt-8 flex cursor-pointer items-center justify-center rounded-md border px-5 py-2.5 text-sm font-medium transition duration-300 select-none hover:-translate-y-0.5"
            >
              Get Started
            </button>
          </div>

          {/* Free tier */}
          <div className="border-foreground/8 bg-background-card/50 flex flex-col rounded-lg border p-6 @lg:p-8">
            <div className="mb-4 flex items-center gap-2">
              <LuCloudOff className="text-foreground-alt size-5" />
              <h2 className="text-foreground text-xl font-semibold">Free</h2>
            </div>
            <div className="mt-1 mb-4 flex items-baseline gap-2">
              <span className="text-foreground text-5xl leading-none font-semibold tracking-tight tabular-nums">
                $0
              </span>
              <span className="text-foreground-alt text-sm">/ forever</span>
            </div>
            <p className="text-foreground-alt border-foreground/8 mb-6 border-b pb-6 text-sm leading-relaxed @lg:min-h-18">
              The full app, running on your devices.
            </p>
            <FeatureList features={FREE_FEATURES} />
            <div className="flex-1" />
            <button
              type="button"
              onClick={goToQuickstart}
              className="border-foreground/15 bg-background/50 text-foreground hover:border-brand/40 hover:bg-brand/8 mt-8 flex cursor-pointer items-center justify-center rounded-md border px-5 py-2.5 text-sm font-medium transition duration-300 select-none hover:-translate-y-0.5"
            >
              Get Started
            </button>
          </div>
        </div>

        <ul className="text-foreground-alt mt-6 flex flex-wrap items-center justify-center gap-x-6 gap-y-2 text-xs">
          {ASSURANCES.map((assurance) => (
            <li key={assurance} className="flex items-center gap-1.5">
              <LuCheck
                aria-hidden
                className="text-foreground-alt/70 size-3.5"
              />
              {assurance}
            </li>
          ))}
        </ul>
      </section>

      {/* Overage table */}
      <section className="relative z-10 mx-auto w-full max-w-4xl px-4 py-10 @lg:px-8 @lg:py-12">
        <PageSectionHeading lead="Most users stay well within the included baseline.">
          Usage above baseline
        </PageSectionHeading>
        <div className="border-foreground/8 bg-background-card/50 overflow-x-auto rounded-lg border">
          <table className="w-full text-xs @lg:text-sm">
            <thead>
              <tr className="border-foreground/8 border-b">
                <th className="text-foreground-alt px-2 py-3.5 text-left font-medium whitespace-nowrap @sm:px-3 @lg:px-6">
                  Resource
                </th>
                <th className="text-foreground-alt px-2 py-3.5 text-right font-medium whitespace-nowrap @sm:px-3 @lg:px-6">
                  Baseline
                </th>
                <th className="text-foreground-alt px-2 py-3.5 text-right font-medium whitespace-nowrap @sm:px-3 @lg:px-6">
                  Overage rate
                </th>
              </tr>
            </thead>
            <tbody>
              {OVERAGE_ITEMS.map((item) => (
                <tr
                  key={item.resource}
                  className="border-foreground/5 border-b last:border-b-0"
                >
                  <td className="text-foreground px-2 py-3.5 whitespace-nowrap @sm:px-3 @lg:px-6">
                    {item.resource}
                  </td>
                  <td className="text-foreground-alt px-2 py-3.5 text-right whitespace-nowrap tabular-nums @sm:px-3 @lg:px-6">
                    {item.baseline}
                  </td>
                  <td className="text-foreground-alt px-2 py-3.5 text-right whitespace-nowrap tabular-nums @sm:px-3 @lg:px-6">
                    {item.rate}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>

      {/* FAQ */}
      <section className="relative z-10 mx-auto w-full max-w-4xl px-4 pt-10 pb-20 @lg:px-8 @lg:pt-12 @lg:pb-24">
        <PageSectionHeading>Frequently asked questions</PageSectionHeading>
        <FaqList items={FAQ_ITEMS} />
      </section>
    </LegalPageLayout>
  )
}

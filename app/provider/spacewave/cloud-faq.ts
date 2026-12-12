import { createElement, Fragment, type ReactNode } from 'react'

import { OVERAGE_EXPLANATION } from './pricing.js'

const E2E_ENCRYPTION_LINK = createElement(
  'a',
  {
    href: 'https://www.cloudflare.com/learning/privacy/what-is-end-to-end-encryption/',
    target: '_blank',
    rel: 'noopener noreferrer',
    className: 'text-brand hover:underline',
    onClick: (e: React.MouseEvent) => e.stopPropagation(),
  },
  'a standard approach to data protection',
)

const CANCEL_FAQ_ANSWER =
  'Yes. Standard cancellation keeps your subscription active until the end of the current billing period. After that, your cloud data becomes read-only for 30 days so you can export what you need or re-subscribe. If you want to fully delete your account, that is handled separately and requires email verification.'

const OVERAGE_FAQ_ANSWER = OVERAGE_EXPLANATION

export const CLOUD_FAQ: { question: string; answer: ReactNode }[] = [
  {
    question: 'Can I cancel my subscription?',
    answer: CANCEL_FAQ_ANSWER,
  },
  {
    question: 'What if I go over the baseline?',
    answer: OVERAGE_FAQ_ANSWER,
  },
  {
    question: 'Is my payment secure?',
    answer:
      'Payments are processed by Stripe, the industry standard for secure payment processing. We never see or store your card details.',
  },
  {
    question: 'Can I migrate my data later?',
    answer:
      'Yes. You can export your data or migrate between Cloud and Local at any time. Your data is always yours.',
  },
  {
    question: 'Is my data encrypted on Cloud?',
    answer: createElement(
      Fragment,
      null,
      'Yes. Your data is end-to-end encrypted before leaving your device. Even on our servers, we cannot read your content. This is ',
      E2E_ENCRYPTION_LINK,
      ' on the web.',
    ),
  },
]

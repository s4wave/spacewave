import type { ReactNode } from 'react'

import {
  ViewerNotice,
  type ViewerNoticeTone,
} from '@s4wave/web/object/ViewerNotice.js'

// OrgCardNoticeProps are the props of an OrgCardNotice.
export interface OrgCardNoticeProps {
  testId?: string
  tone?: ViewerNoticeTone
  actions?: ReactNode
  children: ReactNode
}

// OrgCardNotice is a ViewerNotice drawn as one row of a SettingsCard: inset
// as the card's other rows, with the card's hairline above it instead of its
// own rule below. An alert announces itself, so a failed press reads out the
// error in full, wrapped instead of truncated.
export function OrgCardNotice({
  testId,
  tone = 'alert',
  actions,
  children,
}: OrgCardNoticeProps) {
  return (
    <div className="[&>div]:border-b-0 [&>div]:px-3.5">
      <ViewerNotice
        testId={testId}
        tone={tone}
        role={tone === 'alert' ? 'alert' : 'status'}
        actions={actions}
      >
        {children}
      </ViewerNotice>
    </div>
  )
}

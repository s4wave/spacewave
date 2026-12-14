import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'

import { vmErrorLead, type VmErrorKind } from './vm-copy.js'

// VmErrorBannerProps configures an error notice.
export interface VmErrorBannerProps {
  // kind selects the plain lead-in.
  kind: VmErrorKind
  // message is the error's own words; empty draws only the lead-in.
  message?: string
}

// VmErrorBanner states a VM or request failure as an alert ViewerNotice: a
// plain lead-in, then the error's own words, wrapping in a narrow pane.
export function VmErrorBanner({ kind, message }: VmErrorBannerProps) {
  return (
    <ViewerNotice testId="vm-error" role="alert" tone="alert">
      <span className="font-medium">{vmErrorLead(kind)}</span>
      {message ? (
        <>
          {' '}
          <span className="text-foreground-alt">{message}</span>
        </>
      ) : null}
    </ViewerNotice>
  )
}

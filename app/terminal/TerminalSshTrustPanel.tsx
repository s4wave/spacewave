import { LuCheck, LuKeyRound, LuShieldQuestion, LuX } from 'react-icons/lu'

import {
  ViewerNotice,
  ViewerSectionHeading,
} from '@s4wave/web/object/ViewerNotice.js'
import { Button } from '@s4wave/web/ui/button.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'

import type { TerminalFrame } from '@s4wave/sdk/terminal/terminal.pb.js'

import { sshTrustFacts, sshTrustLead } from './terminal-copy.js'

export interface TerminalSshTrustPanelProps {
  challenge: TerminalFrame
  onRespond: (accepted: boolean) => void
}

// TerminalSshTrustPanel asks the owner to confirm an SSH host the terminal
// has not connected to before: a warning notice that says what to check,
// with Trust and connect and Don't connect at its edge, then the host's key
// in full so its fingerprint can be compared character by character. In a
// narrow pane the presses wrap under the text and each fact's label sits over
// its value, so nothing passes the pane edge.
export function TerminalSshTrustPanel({
  challenge,
  onRespond,
}: TerminalSshTrustPanelProps) {
  return (
    <dialog
      open
      aria-label="Confirm the SSH host"
      className="text-foreground border-foreground/8 @container static m-0 flex max-h-1/2 w-full max-w-none shrink-0 flex-col overflow-y-auto border-0 border-b bg-transparent p-0"
    >
      <ViewerNotice
        testId="terminal-ssh-trust"
        tone="warning"
        icon={<LuShieldQuestion />}
        actions={
          <>
            <Button
              variant="brandOutline"
              size="brandWide"
              className="select-none"
              onClick={() => onRespond(true)}
              type="button"
            >
              <LuCheck className="size-3.5" />
              Trust and connect
            </Button>
            <DashboardButton
              icon={<LuX className="size-3.5" />}
              onClick={() => onRespond(false)}
            >
              Don&apos;t connect
            </DashboardButton>
          </>
        }
      >
        {sshTrustLead(challenge.sshTrustHost)}
      </ViewerNotice>
      <ViewerSectionHeading icon={<LuKeyRound />} ruled={false}>
        Host key
      </ViewerSectionHeading>
      <dl className="viewer-inset-x @sm:grid-cols-form grid grid-cols-1 gap-x-3 gap-y-1 pb-2 text-xs">
        {sshTrustFacts(challenge).map((fact) => (
          <div key={fact.label} className="contents">
            <dt className="text-foreground-alt/70 select-none">{fact.label}</dt>
            <dd className="text-foreground min-w-0 font-mono break-all">
              {fact.value}
            </dd>
          </div>
        ))}
      </dl>
    </dialog>
  )
}

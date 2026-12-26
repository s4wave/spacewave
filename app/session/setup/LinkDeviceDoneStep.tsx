import { useResource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { LuCheck, LuCircleAlert } from 'react-icons/lu'

import type { SessionListEntry } from '@s4wave/core/session/session.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'

import {
  SetupStep,
  SetupStepActions,
  SetupStepButton,
  SetupStepHeader,
} from './SetupStep.js'

export interface LinkDeviceDoneStepProps {
  session: Session | null | undefined
  remotePeerId: string | null
  onDone: (entry?: SessionListEntry) => void
  onLinkMore: (entry?: SessionListEntry) => void
}

// LinkDeviceDoneStep reads the durable account attachment. File-copy progress is
// independent. A paired-device record never establishes either completion
// state.
export function LinkDeviceDoneStep({
  session,
  remotePeerId,
  onDone,
  onLinkMore,
}: LinkDeviceDoneStepProps) {
  const completion = useResource(
    async (signal) =>
      session && remotePeerId
        ? session.confirmPairing(remotePeerId, '', signal)
        : null,
    [session, remotePeerId],
  )
  const result = completion.loading ? null : completion.value
  const error = completion.error?.message

  if (error) {
    return (
      <SetupStep>
        <SetupStepHeader
          icon={<LuCircleAlert />}
          tone="error"
          title="Pairing failed"
        >
          <p role="alert">{error}</p>
        </SetupStepHeader>
        <SetupStepActions>
          <SetupStepButton label="Try again" onClick={() => onLinkMore()} />
        </SetupStepActions>
      </SetupStep>
    )
  }

  if (!result) {
    return (
      <SetupStepHeader icon={<Spinner />} title="Opening paired account…" />
    )
  }

  return (
    <SetupStep>
      <SetupStepHeader icon={<LuCheck />} title="Account connected">
        <p>Your Spaces are ready to open.</p>
      </SetupStepHeader>
      <SetupStepActions>
        <SetupStepButton
          label="Link more"
          onClick={() => onLinkMore(result.sessionListEntry)}
        />
        <SetupStepButton
          rank="primary"
          label="Open account"
          onClick={() => onDone(result.sessionListEntry)}
        />
      </SetupStepActions>
    </SetupStep>
  )
}

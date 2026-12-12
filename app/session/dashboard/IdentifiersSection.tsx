import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'
import {
  SettingsCard,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'

// IdentifiersSection lists the session, peer, and account IDs in a card, each
// with a copy press.
export function IdentifiersSection() {
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const { sessionInfo } = useSessionInfo(session)

  const peerId = sessionInfo?.peerId ?? 'Unknown'
  const sessionId =
    sessionInfo?.sessionRef?.providerResourceRef?.id ?? 'Unknown'
  const accountId =
    sessionInfo?.sessionRef?.providerResourceRef?.providerAccountId ?? 'Unknown'

  return (
    <SettingsSection title="Identifiers">
      <SettingsCard>
        <div className="px-3.5 py-1.5">
          <FactList>
            <FactRow label="Session ID" value={sessionId} />
            <FactRow label="Peer ID" value={peerId} />
            <FactRow label="Account ID" value={accountId} />
          </FactList>
        </div>
      </SettingsCard>
    </SettingsSection>
  )
}

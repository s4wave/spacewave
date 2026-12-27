import { useCallback, useState } from 'react'
import { useWatchStateRpc } from '@aptre/bldr-react'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import {
  SpaceBackfillState,
  WatchSpaceBackfillRequest,
} from '@s4wave/sdk/space/space.pb.js'
import { SpaceContext } from '@s4wave/web/contexts/resource-contexts.js'
import {
  SettingsCard,
  SettingsChoice,
  SettingsChoices,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import { toast } from '@s4wave/web/ui/toast.js'

// SpaceBackfillSection lets this device choose between downloading the Space
// on demand and keeping a complete copy. The choice applies to this device
// only.
export function SpaceBackfillSection() {
  const space = useResourceValue(SpaceContext.useContext())
  const [pending, setPending] = useState(false)
  const state = useWatchStateRpc(
    useCallback(
      (req: WatchSpaceBackfillRequest, signal: AbortSignal) =>
        space?.watchSpaceBackfill(req, signal) ?? null,
      [space],
    ),
    {},
    WatchSpaceBackfillRequest.equals,
    SpaceBackfillState.equals,
  )

  const choose = useCallback(
    async (backfill: boolean) => {
      if (!space) return
      setPending(true)
      try {
        await space.setSpaceBackfill(backfill)
      } catch (err) {
        toast.error("Couldn't change storage on this device", {
          description: err instanceof Error ? err.message : String(err),
        })
      } finally {
        setPending(false)
      }
    },
    [space],
  )

  // Until the device's choice arrives neither answer is marked and neither
  // can be pressed, so the section holds its place instead of appearing late.
  const known = !!state
  const backfill = !!state?.backfill

  return (
    <SettingsSection title="Storage on this device">
      <SettingsCard>
        <SettingsChoices label="Storage on this device">
          <SettingsChoice
            selected={known && !backfill}
            onSelect={() => backfill && void choose(false)}
            disabled={pending || !known}
            label="On demand"
            description="This device keeps only what you open or edit."
          />
          <SettingsChoice
            selected={backfill}
            onSelect={() => !backfill && void choose(true)}
            disabled={pending || !known}
            label="Whole Space"
            description="This device downloads everything, so you can open all of it offline."
          />
        </SettingsChoices>
      </SettingsCard>
    </SettingsSection>
  )
}

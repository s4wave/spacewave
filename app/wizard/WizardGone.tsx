import { useCallback } from 'react'

import { lookupWizardEnding } from '@s4wave/sdk/world/wizard/wizard-ending.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import { LoadingCard } from '@s4wave/web/ui/loading/LoadingCard.js'
import { useShellTabsIfPresent, useTabId } from '../shell-tab-context.js'

import { wizardEnding, wizardEndingView } from './wizard-ending.js'

export type { WizardEnding } from './wizard-ending.js'

// WizardGone shows how the wizard at wizardKey ended once it is removed, such
// as by a Finish or Cancel in another tab, or by this tab's own Finish whose
// reply was lost before a reload. It watches the World's record of the
// ending, so a target deleted meanwhile turns finished into deleted. It
// offers no Retry: a Finish of a removed wizard is refused.
export function WizardGone({ wizardKey }: { wizardKey: string }) {
  const { spaceWorldResource, navigateToObjects, navigateToRoot } =
    SpaceContainerContext.useContext()
  const endingResource = useWorldQuery(
    spaceWorldResource,
    (world, signal) => lookupWizardEnding(world, wizardKey, signal),
    [wizardKey],
  )
  const ending = wizardEnding(endingResource)

  const tabId = useTabId()
  const closeShellTab = useShellTabsIfPresent()?.closeShellTab
  const closeTab = useCallback(() => {
    if (tabId) closeShellTab?.(tabId)
  }, [tabId, closeShellTab])
  const open = useCallback(
    (key: string) => navigateToObjects([key]),
    [navigateToObjects],
  )
  return (
    <div className="flex flex-1 items-center justify-center p-6">
      <div className="w-full max-w-sm">
        <LoadingCard
          view={{
            ...wizardEndingView(ending, { open, openSpace: navigateToRoot }),
            onCancel: tabId && closeShellTab ? closeTab : undefined,
            cancelLabel: 'Close tab',
          }}
        />
      </div>
    </div>
  )
}

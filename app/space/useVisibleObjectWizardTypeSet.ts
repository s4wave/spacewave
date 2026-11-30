import { useMemo } from 'react'

import { useExperimentalFeaturesEnabled } from '../experimental-features.js'
import { normalizeObjectWizards } from './object-wizards.js'
import { useObjectWizards } from './useObjectWizards.js'

// useVisibleObjectWizardTypeSet returns the set of creatable object type IDs
// visible for the current browser.
export function useVisibleObjectWizardTypeSet(): Set<string> {
  const experimentalFeaturesEnabled = useExperimentalFeaturesEnabled()
  const wizardState = useObjectWizards()

  return useMemo(
    () =>
      new Set(
        normalizeObjectWizards(
          wizardState.value?.wizards ?? [],
          experimentalFeaturesEnabled,
        ).map((wizard) => wizard.typeId ?? ''),
      ),
    [experimentalFeaturesEnabled, wizardState.value?.wizards],
  )
}

import { useCallback, useState } from 'react'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import {
  FlashWizardView,
  type FlashRequest,
  type FlashWizardState,
} from './FlashWizardView.js'

/** FlashWizardViewer binds FlashWizardView to an os/release Space object. */
export function FlashWizardViewer({ objectInfo }: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const [state, setState] = useState<FlashWizardState>({ kind: 'idle' })

  const handleFlash = useCallback((req: FlashRequest) => {
    setState({
      kind: 'writing',
      progressText:
        req.mode === 'card'
          ? `Writing to ${req.targetDevice}`
          : 'Building .img archive',
    })
  }, [])

  return (
    <FlashWizardView
      releaseLabel={objectKey}
      grantLabel="Reusable Space bootstrap grant"
      devices={[]}
      state={state}
      onFlash={handleFlash}
    />
  )
}

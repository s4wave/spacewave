import { useCallback, useState } from 'react'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { toast } from '@s4wave/web/ui/toaster.js'
import {
  FlashWizardView,
  type FlashRequest,
  type FlashWizardState,
} from './FlashWizardView.js'

/** FlashWizardViewer binds FlashWizardView to an os/release Space object. */
export function FlashWizardViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const [state, setState] = useState<FlashWizardState>({ kind: 'idle' })

  const handleFlash = useCallback(
    (req: FlashRequest) => {
      const target =
        req.mode === 'card'
          ? `Writing to ${req.targetDevice}`
          : 'Exporting ready-to-flash .img'
      setState({ kind: 'writing', progressText: target })

      const engine = worldState?.value?.getEngine?.() as
        | {
            applyOps?: (
              ops: Array<{ opId: string; opData: Uint8Array }>,
            ) => Promise<unknown>
          }
        | undefined
      if (engine?.applyOps) {
        const payload = new TextEncoder().encode(
          `${objectKey}|${req.mode}|${req.targetDevice ?? ''}|${req.wifi?.ssid ?? ''}`,
        )
        void engine
          .applyOps([{ opId: 'spacewave/os/release/flash', opData: payload }])
          .then(() => {
            setState({
              kind: 'done',
              outputLabel:
                req.mode === 'card'
                  ? `Flashed ${objectKey} to ${req.targetDevice ?? 'card'}`
                  : `Exported ${objectKey} image`,
            })
            toast.success('Spacewave OS card ready')
          })
          .catch((err: unknown) => {
            const msg = err instanceof Error ? err.message : 'Flash failed'
            setState({ kind: 'failed', message: msg })
            toast.error(msg)
          })
      }
    },
    [objectKey, worldState],
  )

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

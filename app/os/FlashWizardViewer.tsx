import { useCallback, useState } from 'react'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { toast } from '@s4wave/web/ui/toaster.js'
import {
  FlashWizardView,
  type FlashRequest,
  type FlashWizardState,
} from './FlashWizardView.js'
import {
  isWebUSBSupported,
  requestWebUSBStorageDevice,
  writeImageOverWebUSB,
} from './webusb-flash.js'

/** FlashWizardViewer binds FlashWizardView to an os/release Space object. */
export function FlashWizardViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const [state, setState] = useState<FlashWizardState>({ kind: 'idle' })

  const handleFlash = useCallback(
    (req: FlashRequest) => {
      // Handle browser WebUSB flashing directly via USB Mass Storage BOT.
      if (req.mode === 'webusb') {
        setState({ kind: 'writing', progressText: 'Selecting USB card reader' })
        const bundle = new TextEncoder().encode(
          `${objectKey}|${req.wifi?.ssid ?? ''}`,
        )
        void requestWebUSBStorageDevice()
          .then((device) =>
            writeImageOverWebUSB(device, bundle, (progress) => {
              const label =
                progress.phase === 'writing'
                  ? 'Writing blocks'
                  : 'Verifying SHA-256'
              setState({
                kind: 'writing',
                progressText: `${label} (${progress.bytesDone}/${progress.bytesTotal} B)`,
              })
            }).then((digest) => ({
              name: device.productName || 'USB card',
              digest,
            })),
          )
          .then(({ name, digest }) => {
            setState({
              kind: 'done',
              outputLabel: `Flashed ${objectKey} to ${name} (${digest.slice(0, 12)})`,
            })
            toast.success('Spacewave OS card verified over WebUSB')
          })
          .catch((err: unknown) => {
            const msg =
              err instanceof Error ? err.message : 'WebUSB flash failed'
            setState({ kind: 'failed', message: msg })
            toast.error(msg)
          })
        return
      }

      // Route native card writing or .img export through the Space engine op.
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
      webusbSupported={isWebUSBSupported()}
      state={state}
      onFlash={handleFlash}
    />
  )
}

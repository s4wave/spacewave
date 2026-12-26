import { useEffect, useEffectEvent, useRef, useState } from 'react'
import { Html5Qrcode } from 'html5-qrcode'

import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'

export interface QRScannerModalProps {
  title: string
  hint: string
  // containerId identifies the element html5-qrcode renders the camera into.
  containerId: string
  qrboxSize: number
  // onDecoded receives each decoded QR string and returns true once the
  // callback accepts the payload. Returning true stops the scanner. It hears
  // nothing after that, or once the dialog closed.
  onDecoded: (decoded: string) => boolean
  onClose: () => void
}

// QRScannerModal scans a QR code with the camera in a dialog. A camera that
// cannot start says so in place of the hint, and closing the dialog returns to
// the step, which also takes the code as text.
export function QRScannerModal({
  title,
  hint,
  containerId,
  qrboxSize,
  onDecoded,
  onClose,
}: QRScannerModalProps) {
  const [failed, setFailed] = useState(false)

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="sm:max-w-sm">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          {failed ? (
            <DialogDescription role="alert" variant="error">
              Couldn’t open the camera. Allow camera access, or close this and
              paste the code.
            </DialogDescription>
          ) : (
            <DialogDescription>{hint}</DialogDescription>
          )}
        </DialogHeader>
        {!failed && (
          <QRCamera
            containerId={containerId}
            qrboxSize={qrboxSize}
            onDecoded={onDecoded}
            onFailed={() => setFailed(true)}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

// QRCamera runs html5-qrcode in its element while mounted. The element holds a
// square, so the dialog keeps its size when the picture arrives.
function QRCamera({
  containerId,
  qrboxSize,
  onDecoded,
  onFailed,
}: Pick<QRScannerModalProps, 'containerId' | 'qrboxSize' | 'onDecoded'> & {
  onFailed: () => void
}) {
  const containerRef = useRef<HTMLDivElement>(null)
  const handleDecoded = useEffectEvent(onDecoded)
  const handleFailed = useEffectEvent(onFailed)

  useEffect(() => {
    if (!containerRef.current) return

    // active ends when the step takes a code or the dialog closes. The camera
    // stops later, and can still decode until it does.
    let active = true
    const scanner = new Html5Qrcode(containerRef.current.id)
    // stop throws, rather than rejects, while the camera is not running.
    const stop = () => {
      try {
        scanner.stop().catch(() => {})
      } catch {
        return
      }
    }
    scanner
      .start(
        { facingMode: 'environment' },
        { fps: 10, qrbox: { width: qrboxSize, height: qrboxSize } },
        (decoded) => {
          if (!active || !handleDecoded(decoded)) return
          active = false
          stop()
        },
        () => {},
      )
      .then(
        () => {
          if (!active) stop()
        },
        () => {
          if (active) handleFailed()
        },
      )

    return () => {
      active = false
      stop()
    }
  }, [qrboxSize])

  return (
    <div
      id={containerId}
      ref={containerRef}
      className="bg-background-dark aspect-square w-full overflow-hidden rounded-md"
    />
  )
}

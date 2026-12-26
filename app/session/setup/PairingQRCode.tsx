import { useCallback } from 'react'
import QRCode from 'qrcode'

import { usePromise } from '@s4wave/web/hooks/usePromise.js'
import { SPACEWAVE_PUBLIC_BASE_URL } from '@s4wave/app/urls.js'

export interface PairingQRCodeProps {
  // payload is the pairing code or direct offer the pairing link ends in.
  payload: string
  alt: string
}

// PairingQRCode draws the pairing link for payload as a QR code. It is dark on
// a white tile with a quiet zone, because some scanners cannot read a code in
// reversed colors. The tile holds its place while the code draws.
export function PairingQRCode({ payload, alt }: PairingQRCodeProps) {
  const draw = useCallback(
    () =>
      QRCode.toDataURL(`${SPACEWAVE_PUBLIC_BASE_URL}/#/pair/${payload}`, {
        width: 384,
        margin: 3,
        errorCorrectionLevel: 'L',
      }),
    [payload],
  )
  const { data } = usePromise(draw)

  return (
    <div className="size-48 overflow-hidden rounded-lg bg-white">
      {data && <img src={data} alt={alt} className="size-full" />}
    </div>
  )
}

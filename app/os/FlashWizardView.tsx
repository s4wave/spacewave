import { useState } from 'react'
import { LuDownload, LuHardDrive, LuUsb, LuWifi } from 'react-icons/lu'

/** FlashTargetMode selects native card write, browser WebUSB, or .img export. */
export type FlashTargetMode = 'card' | 'webusb' | 'image-file'

/** FlashWizardState models the lifecycle of flashing a Spacewave OS image. */
export type FlashWizardState =
  | { kind: 'idle' }
  | { kind: 'writing'; progressText?: string }
  | { kind: 'done'; outputLabel: string }
  | { kind: 'failed'; message: string }

/** FlashRequest carries the user's flash choices (never a Device identity key). */
export interface FlashRequest {
  mode: FlashTargetMode
  targetDevice?: string
  wifi?: {
    ssid: string
    passphrase: string
  }
}

export interface FlashWizardViewProps {
  releaseLabel: string
  grantLabel: string
  devices: Array<{ id: string; label: string }>
  webusbSupported?: boolean
  state: FlashWizardState
  onFlash: (req: FlashRequest) => void
}

const FLASH_SUBMIT_LABELS: Record<FlashTargetMode, string> = {
  card: 'Write card',
  webusb: 'Select USB card & flash',
  'image-file': 'Export .img',
}

/** FlashStatusBanner renders the current flash lifecycle status. */
function FlashStatusBanner({ state }: { state: FlashWizardState }) {
  if (state.kind === 'writing') {
    return (
      <div role="status" className="rounded border px-3 py-2 text-xs">
        Writing image{state.progressText ? `: ${state.progressText}` : '…'}
      </div>
    )
  }
  if (state.kind === 'done') {
    return (
      <div role="status" className="rounded border px-3 py-2 text-xs">
        Ready: {state.outputLabel}
      </div>
    )
  }
  if (state.kind === 'failed') {
    return (
      <div role="alert" className="rounded border px-3 py-2 text-xs">
        Flash failed: {state.message}
      </div>
    )
  }
  return null
}

/** FlashWizardView packages a signed image, grant, and optional Wi-Fi pre-fill. */
export function FlashWizardView({
  releaseLabel,
  grantLabel,
  devices,
  webusbSupported = false,
  state,
  onFlash,
}: FlashWizardViewProps) {
  const [mode, setMode] = useState<FlashTargetMode>('card')
  const [targetDevice, setTargetDevice] = useState(devices[0]?.id ?? '')
  const [includeWifi, setIncludeWifi] = useState(false)
  const [ssid, setSsid] = useState('')
  const [passphrase, setPassphrase] = useState('')

  const needsDevice = mode === 'card' && !targetDevice
  const needsWebUsb = mode === 'webusb' && !webusbSupported
  const needsSsid = includeWifi && !ssid.trim()
  const canStart =
    state.kind !== 'writing' && !needsDevice && !needsWebUsb && !needsSsid

  function handleSubmit() {
    if (!canStart) return
    onFlash({
      mode,
      targetDevice: mode === 'card' ? targetDevice : undefined,
      wifi: includeWifi ? { ssid: ssid.trim(), passphrase } : undefined,
    })
  }

  return (
    <div className="bg-background-primary flex h-full min-h-0 flex-col gap-4 overflow-y-auto p-4 text-sm">
      <div className="flex items-center justify-between border-b pb-3">
        <span className="font-medium">Flash Spacewave OS</span>
        <span className="text-xs opacity-70">{releaseLabel}</span>
      </div>

      <FlashStatusBanner state={state} />

      <div className="flex flex-col gap-0.5 rounded border p-3 text-xs">
        <div>
          Bootstrap grant: <span className="font-mono">{grantLabel}</span>
        </div>
        <div className="opacity-70">
          Each machine creates its own identity key on first boot and expands
          storage to fill the SD card automatically.
        </div>
      </div>

      <fieldset className="flex flex-col gap-2">
        <legend className="text-xs font-medium">Destination</legend>
        <div className="flex flex-wrap gap-2">
          <button
            type="button"
            aria-pressed={mode === 'card'}
            onClick={() => setMode('card')}
            className={`hover:bg-foreground/5 rounded border px-3 py-1.5 text-xs whitespace-nowrap ${mode === 'card' ? 'border-foreground bg-foreground/10 font-medium' : ''}`}
          >
            <span className="inline-flex items-center gap-1">
              <LuHardDrive />
              Write to SD card
            </span>
          </button>
          <button
            type="button"
            aria-pressed={mode === 'webusb'}
            disabled={!webusbSupported}
            onClick={() => setMode('webusb')}
            className={`hover:bg-foreground/5 rounded border px-3 py-1.5 text-xs whitespace-nowrap disabled:opacity-40 ${mode === 'webusb' ? 'border-foreground bg-foreground/10 font-medium' : ''}`}
          >
            <span className="inline-flex items-center gap-1">
              <LuUsb />
              Flash via WebUSB
            </span>
          </button>
          <button
            type="button"
            aria-pressed={mode === 'image-file'}
            onClick={() => setMode('image-file')}
            className={`hover:bg-foreground/5 rounded border px-3 py-1.5 text-xs whitespace-nowrap ${mode === 'image-file' ? 'border-foreground bg-foreground/10 font-medium' : ''}`}
          >
            <span className="inline-flex items-center gap-1">
              <LuDownload />
              Export .img file
            </span>
          </button>
        </div>

        {mode === 'card' && (
          <label className="flex flex-col gap-1">
            <span className="text-xs opacity-70">SD card or drive</span>
            <select
              aria-label="Target drive"
              value={targetDevice}
              onChange={(e) => setTargetDevice(e.target.value)}
              className="rounded border bg-transparent px-2 py-1 text-xs"
            >
              <option value="">Select a drive</option>
              {devices.map((d) => (
                <option key={d.id} value={d.id}>
                  {d.label}
                </option>
              ))}
            </select>
            {devices.length === 0 && (
              <span className="text-xs opacity-70">
                No removable drives detected. Insert an SD card or choose Export
                .img file.
              </span>
            )}
          </label>
        )}
      </fieldset>

      <section className="flex flex-col gap-2 border-t pt-3">
        <label className="flex items-center gap-2 text-xs">
          <input
            type="checkbox"
            checked={includeWifi}
            onChange={(e) => setIncludeWifi(e.target.checked)}
          />
          <span className="inline-flex items-center gap-1">
            <LuWifi />
            Pre-fill Wi-Fi credentials (optional)
          </span>
        </label>
        {includeWifi && (
          <div className="grid gap-2 sm:grid-cols-2">
            <label className="flex flex-col gap-1">
              <span className="text-xs opacity-70">Network name (SSID)</span>
              <input
                type="text"
                aria-label="Wi-Fi SSID"
                value={ssid}
                onChange={(e) => setSsid(e.target.value)}
                placeholder="HomeNet"
                className="rounded border bg-transparent px-2 py-1 text-xs"
              />
            </label>
            <label className="flex flex-col gap-1">
              <span className="text-xs opacity-70">Passphrase</span>
              <input
                type="password"
                aria-label="Wi-Fi passphrase"
                value={passphrase}
                onChange={(e) => setPassphrase(e.target.value)}
                className="rounded border bg-transparent px-2 py-1 text-xs"
              />
            </label>
          </div>
        )}
      </section>

      <div className="flex items-center justify-end gap-3">
        {needsSsid && (
          <span className="text-xs opacity-70">
            Enter a Wi-Fi network name to continue.
          </span>
        )}
        <button
          type="button"
          disabled={!canStart}
          onClick={handleSubmit}
          className="bg-foreground text-background rounded px-3 py-1.5 text-xs whitespace-nowrap disabled:opacity-40"
        >
          {FLASH_SUBMIT_LABELS[mode]}
        </button>
      </div>
    </div>
  )
}

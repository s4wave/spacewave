import { useState, type ReactNode } from 'react'
import {
  LuCircleCheck,
  LuRadar,
  LuShieldCheck,
  LuTriangleAlert,
  LuWifiOff,
  LuX,
} from 'react-icons/lu'

import { DeviceLinkPathClass } from '@s4wave/sdk/device/device.pb.js'
import type { NearbyTransportCapability } from '@s4wave/sdk/session/session.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { DeviceLinkPathBadge } from '@s4wave/app/device/DeviceLinkPathBadge.js'
import { cn } from '@s4wave/web/style/utils.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'

import { LinkDeviceBackButton } from './LinkDeviceBackButton.js'
import { PairingAccountChoice } from './PairingAccountChoice.js'
import type { NearbyPairing } from './nearby-pairing.js'
import { useNearbyPairing } from './useNearbyPairing.js'

export interface PairNearbyStepProps {
  session: Session | null | undefined
  // capability is the host's nearby transport capability: undefined while it
  // loads and null when the host reports none.
  capability: NearbyTransportCapability | null | undefined
  // onPaired continues to the done step with the paired device's peer ID.
  onPaired: (remotePeerId: string) => void
  onBack: () => void
}

const outlineButton = cn(
  'rounded-md border transition-all duration-300',
  'border-foreground/20 hover:border-foreground/40',
  'disabled:cursor-not-allowed disabled:opacity-50',
  'flex h-10 items-center justify-center gap-2',
)

const brandButton = cn(
  'rounded-md border transition-all duration-300',
  'border-brand/30 bg-brand/10 hover:bg-brand/20',
  'disabled:cursor-not-allowed disabled:opacity-50',
  'flex h-10 items-center justify-center gap-2',
)

// isBeaconActive reports whether leaving this view must stop the beacon.
function isBeaconActive(view: NearbyPairing): boolean {
  switch (view.state) {
    case 'searching':
    case 'choosing':
    case 'verifying':
    case 'enrolling':
      return true
    default:
      return false
  }
}

/**
 * PairNearbyStep pairs this device with a device in the same room over
 * Wi-Fi Aware: open the beacon, check six emoji on both screens, and continue
 * on the direct nearby link. Hosts without Wi-Fi Aware see the honest reason
 * instead of a control that cannot work. Leaving the step while the beacon is
 * open cancels it first.
 */
export function PairNearbyStep({
  session,
  capability,
  onPaired,
  onBack,
}: PairNearbyStepProps) {
  // Run the nearby flow and cancel an open beacon before leaving.
  const { view, start, cancel, confirm, choose } = useNearbyPairing(
    session,
    capability,
  )
  const handleBack = () => {
    if (isBeaconActive(view)) void cancel()
    onBack()
  }

  return (
    <div className="space-y-4" data-nearby-state={view.state}>
      <NearbyStateView
        view={view}
        onStart={(offering) => void start(offering)}
        onCancel={() => void cancel()}
        onConfirm={confirm}
        onChoose={choose}
        onPaired={onPaired}
        onBack={handleBack}
      />
    </div>
  )
}

interface NearbyStateViewProps {
  view: NearbyPairing
  onStart: (offering: boolean) => void
  onCancel: () => void
  onConfirm: (approved: boolean) => Promise<void>
  onChoose: PairNearbyChoose
  onPaired: (remotePeerId: string) => void
  onBack: () => void
}

type PairNearbyChoose = Parameters<typeof PairingAccountChoice>[0]['onChoose']

// NearbyStateView renders one Pair nearby state; the switch is exhaustive so
// a new state fails to compile until it has a view.
function NearbyStateView({
  view,
  onStart,
  onCancel,
  onConfirm,
  onChoose,
  onPaired,
  onBack,
}: NearbyStateViewProps) {
  switch (view.state) {
    case 'checking':
      return (
        <NearbyPanel
          icon={<Spinner size="lg" variant="muted" />}
          heading="Pair nearby"
          body="Checking for Wi-Fi Aware on this device…"
          footer={<LinkDeviceBackButton onClick={onBack} />}
        />
      )
    case 'unavailable':
      return (
        <NearbyPanel
          icon={<LuWifiOff className="text-foreground-alt size-5" />}
          heading="Pair nearby unavailable"
          body={view.message}
          footer={<LinkDeviceBackButton onClick={onBack} />}
        />
      )
    case 'idle':
      return (
        <NearbyPanel
          icon={<LuRadar className="text-brand size-5" />}
          heading="Pair nearby"
          body="Open Pair nearby on both devices in the same room. They connect directly, show six emoji, and copy your account without a relay code or router."
          footer={
            <>
              <LinkDeviceBackButton onClick={onBack} />
              <button
                type="button"
                onClick={() => onStart(false)}
                className={cn(outlineButton, 'flex-1')}
              >
                <span className="text-foreground text-sm">Join nearby</span>
              </button>
              <button
                type="button"
                onClick={() => onStart(true)}
                className={cn(brandButton, 'flex-1')}
              >
                <span className="text-foreground text-sm">
                  Share this account
                </span>
              </button>
            </>
          }
        />
      )
    case 'starting':
      return (
        <NearbyPanel
          icon={<Spinner size="lg" />}
          heading="Pair nearby"
          body="Starting the nearby beacon…"
        />
      )
    case 'searching':
      return (
        <NearbyPanel
          icon={<LuRadar className="text-brand size-5 animate-pulse" />}
          heading="Looking for a nearby device"
          body={
            view.offering
              ? 'Open Pair nearby on the other device and choose Join nearby. No internet needed.'
              : 'Open Pair nearby on the other device and choose Share this account. No internet needed.'
          }
          note="The beacon runs only while this screen is open, for up to 10 minutes."
          footer={
            <>
              <LinkDeviceBackButton onClick={onBack} />
              <CancelButton onCancel={onCancel} />
            </>
          }
        />
      )
    case 'choosing':
      return (
        <PairingAccountChoice
          choice={view.choice}
          receiving={view.receiving}
          onChoose={onChoose}
          onAbort={() => void onConfirm(false)}
        />
      )
    case 'verifying':
      return (
        <NearbyEmojiCheck
          view={view}
          onConfirm={onConfirm}
          onCancel={onCancel}
        />
      )
    case 'enrolling':
      return (
        <NearbyPanel
          icon={<Spinner size="lg" />}
          heading="Connecting account"
          body={`Saving account access for ${view.remoteLabel} over the direct link.`}
        />
      )
    case 'linked':
      return (
        <NearbyPanel
          icon={<LuCircleCheck className="text-brand size-5" />}
          heading="Direct nearby link"
          body={`${view.remoteLabel} is paired and syncs directly while in range.`}
          badge={
            <DeviceLinkPathBadge linkPath={DeviceLinkPathClass.DIRECT_NEARBY} />
          }
          footer={
            <button
              type="button"
              onClick={() => onPaired(view.remotePeerId)}
              className={cn(brandButton, 'flex-1')}
            >
              <span className="text-foreground text-sm">Continue</span>
            </button>
          }
        />
      )
    case 'failed':
      return (
        <NearbyPanel
          icon={<LuTriangleAlert className="text-destructive size-5" />}
          heading="Pair nearby stopped"
          body={view.message}
          tone="error"
          footer={
            <>
              <LinkDeviceBackButton onClick={onBack} />
              <button
                type="button"
                onClick={onCancel}
                className={cn(outlineButton, 'flex-1')}
              >
                <span className="text-foreground text-sm">Try again</span>
              </button>
            </>
          }
        />
      )
    case 'canceling':
      return (
        <NearbyPanel
          icon={<Spinner size="lg" variant="muted" />}
          heading="Pair nearby"
          body="Stopping the nearby beacon…"
        />
      )
  }
}

interface NearbyPanelProps {
  icon: ReactNode
  heading: string
  body: string
  note?: string
  badge?: ReactNode
  tone?: 'default' | 'error'
  footer?: ReactNode
}

// NearbyPanel lays out one Pair nearby state: icon, heading, copy, then the
// state's actions.
function NearbyPanel({
  icon,
  heading,
  body,
  note,
  badge,
  tone = 'default',
  footer,
}: NearbyPanelProps) {
  return (
    <>
      <div className="flex flex-col items-center gap-2 text-center">
        <div
          className={cn(
            'flex size-10 items-center justify-center rounded-full',
            tone === 'error' ? 'bg-destructive/10' : 'bg-brand/10',
          )}
        >
          {icon}
        </div>
        <h2 className="text-foreground text-sm font-medium">{heading}</h2>
        {badge}
        <p
          className={cn(
            'text-xs leading-relaxed',
            tone === 'error' ? 'text-destructive' : 'text-foreground-alt',
          )}
        >
          {body}
        </p>
        {note && (
          <p className="text-foreground-alt/70 text-xs leading-relaxed">
            {note}
          </p>
        )}
      </div>
      {footer && <div className="flex gap-2">{footer}</div>}
    </>
  )
}

// CancelButton stops the beacon or the exchange in progress.
function CancelButton({ onCancel }: { onCancel: () => void }) {
  return (
    <button
      type="button"
      onClick={onCancel}
      className={cn(outlineButton, 'flex-1')}
    >
      <LuX className="text-foreground-alt size-4" />
      <span className="text-foreground text-sm">Cancel</span>
    </button>
  )
}

// NearbyEmojiCheck shows the six verification emoji and sends this person's
// decision once; it waits while the direct link secures or the other device
// confirms.
function NearbyEmojiCheck({
  view,
  onConfirm,
  onCancel,
}: {
  view: Extract<NearbyPairing, { state: 'verifying' }>
  onConfirm: (approved: boolean) => Promise<void>
  onCancel: () => void
}) {
  // Send one decision at a time and show a failed send.
  const [sending, setSending] = useState(false)
  const [error, setError] = useState('')
  const decide = async (approved: boolean) => {
    if (sending) return
    setSending(true)
    setError('')
    try {
      await onConfirm(approved)
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : 'Confirmation failed')
    } finally {
      setSending(false)
    }
  }

  // Describe whether the person checks the emoji or waits for the link.
  const hasEmoji = view.emoji.length > 0
  const body = !hasEmoji
    ? `Securing the direct link with ${view.remoteLabel}…`
    : view.waitingForRemote
      ? `Waiting for ${view.remoteLabel} to confirm the same emoji.`
      : `Confirm the same six emoji show on ${view.remoteLabel}.`

  return (
    <>
      <NearbyPanel
        icon={<LuShieldCheck className="text-brand size-5" />}
        heading="Check six emoji"
        body={body}
      />
      {hasEmoji && (
        <div
          className="grid grid-cols-3 gap-2 px-4"
          aria-label="Verification emoji"
        >
          {view.emoji.map((symbol, index) => (
            <div
              key={`${index}-${symbol}`}
              className="bg-foreground/5 flex h-14 items-center justify-center rounded-md text-3xl"
            >
              {symbol}
            </div>
          ))}
        </div>
      )}
      {error && <p className="text-destructive text-center text-xs">{error}</p>}
      {hasEmoji && !view.waitingForRemote ? (
        <div className="flex gap-2">
          <button
            type="button"
            disabled={sending}
            onClick={() => void decide(false)}
            className={cn(
              outlineButton,
              'border-destructive/30 hover:bg-destructive/10 flex-1',
            )}
          >
            <LuX className="text-destructive size-4" />
            <span className="text-destructive text-sm">No, cancel</span>
          </button>
          <button
            type="button"
            disabled={sending}
            onClick={() => void decide(true)}
            className={cn(brandButton, 'flex-1')}
          >
            <LuCircleCheck className="text-brand size-4" />
            <span className="text-foreground text-sm">Yes, they match</span>
          </button>
        </div>
      ) : (
        <div className="flex gap-2">
          <CancelButton onCancel={onCancel} />
        </div>
      )}
    </>
  )
}

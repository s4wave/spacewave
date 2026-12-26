import { useState, type ReactNode } from 'react'
import {
  LuCheck,
  LuCircleAlert,
  LuRadar,
  LuShieldCheck,
  LuWifiOff,
  LuX,
} from 'react-icons/lu'

import { DeviceLinkPathClass } from '@s4wave/sdk/device/device.pb.js'
import type { NearbyTransportCapability } from '@s4wave/sdk/session/session.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { DeviceLinkPathBadge } from '@s4wave/app/device/DeviceLinkPathBadge.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'

import { LinkDeviceBackButton } from './LinkDeviceBackButton.js'
import { PairingAccountChoice } from './PairingAccountChoice.js'
import type { NearbyPairing } from './nearby-pairing.js'
import {
  SetupStep,
  SetupStepActions,
  SetupStepButton,
  SetupStepError,
  SetupStepHeader,
  VerificationEmoji,
} from './SetupStep.js'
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
    <SetupStep data-nearby-state={view.state}>
      <NearbyStateView
        view={view}
        onStart={(offering) => void start(offering)}
        onCancel={() => void cancel()}
        onConfirm={confirm}
        onChoose={choose}
        onPaired={onPaired}
        onBack={handleBack}
      />
    </SetupStep>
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
          icon={<Spinner />}
          tone="neutral"
          heading="Pair nearby"
          body="Checking for Wi-Fi Aware on this device…"
          footer={<LinkDeviceBackButton onClick={onBack} />}
        />
      )
    case 'unavailable':
      return (
        <NearbyPanel
          icon={<LuWifiOff />}
          tone="neutral"
          heading="Pair nearby unavailable"
          body={view.message}
          footer={<LinkDeviceBackButton onClick={onBack} />}
        />
      )
    case 'idle':
      return (
        <NearbyPanel
          icon={<LuRadar />}
          heading="Pair nearby"
          body="Open Pair nearby on both devices, in the same room. One shares its account and the other joins."
          footer={
            <>
              <LinkDeviceBackButton onClick={onBack} />
              <SetupStepButton
                label="Join nearby"
                onClick={() => onStart(false)}
              />
              <SetupStepButton
                rank="primary"
                label="Share this account"
                onClick={() => onStart(true)}
              />
            </>
          }
        />
      )
    case 'starting':
      return (
        <NearbyPanel
          icon={<Spinner />}
          heading="Pair nearby"
          body="Starting the nearby beacon…"
        />
      )
    case 'searching':
      return (
        <NearbyPanel
          icon={<LuRadar className="motion-safe:animate-pulse" />}
          heading="Looking for a nearby device"
          body={
            view.offering
              ? 'On the other device, open Pair nearby and choose Join nearby.'
              : 'On the other device, open Pair nearby and choose Share this account.'
          }
          note="Keep this screen open. The search stops after 10 minutes."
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
          icon={<Spinner />}
          heading="Connecting account"
          body={`Giving ${view.remoteLabel} access.`}
        />
      )
    case 'linked':
      return (
        <NearbyPanel
          icon={<LuCheck />}
          heading="Direct nearby link"
          body={`${view.remoteLabel} is paired and syncs directly while in range.`}
          badge={
            <DeviceLinkPathBadge linkPath={DeviceLinkPathClass.DIRECT_NEARBY} />
          }
          footer={
            <SetupStepButton
              rank="primary"
              label="Continue"
              onClick={() => onPaired(view.remotePeerId)}
            />
          }
        />
      )
    case 'failed':
      return (
        <NearbyPanel
          icon={<LuCircleAlert />}
          heading="Pair nearby stopped"
          body={view.message}
          tone="error"
          footer={
            <>
              <LinkDeviceBackButton onClick={onBack} />
              <SetupStepButton label="Try again" onClick={onCancel} />
            </>
          }
        />
      )
    case 'canceling':
      return (
        <NearbyPanel
          icon={<Spinner />}
          tone="neutral"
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
  tone?: 'brand' | 'neutral' | 'error'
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
  tone,
  footer,
}: NearbyPanelProps) {
  return (
    <>
      <SetupStepHeader icon={icon} tone={tone} title={heading}>
        <p role={tone === 'error' ? 'alert' : undefined}>{body}</p>
        {note && <p className="text-xs">{note}</p>}
        {badge}
      </SetupStepHeader>
      {footer && <SetupStepActions>{footer}</SetupStepActions>}
    </>
  )
}

// CancelButton stops the beacon or the exchange in progress.
function CancelButton({ onCancel }: { onCancel: () => void }) {
  return (
    <SetupStepButton
      icon={<LuX aria-hidden />}
      label="Cancel"
      onClick={onCancel}
    />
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
        icon={<LuShieldCheck />}
        heading="Check six emoji"
        body={body}
      />
      {hasEmoji && <VerificationEmoji emoji={view.emoji} />}
      {error && <SetupStepError>{error}</SetupStepError>}
      <SetupStepActions>
        {hasEmoji && !view.waitingForRemote ? (
          <>
            <SetupStepButton
              icon={<LuX aria-hidden />}
              label="No, cancel"
              disabled={sending}
              onClick={() => void decide(false)}
            />
            <SetupStepButton
              rank="primary"
              icon={<LuCheck aria-hidden />}
              label="Yes, they match"
              disabled={sending}
              onClick={() => void decide(true)}
            />
          </>
        ) : (
          <CancelButton onCancel={onCancel} />
        )}
      </SetupStepActions>
    </>
  )
}

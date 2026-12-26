import type { ComponentType, ReactNode } from 'react'
import { isDesktop } from '@aptre/bldr'
import {
  LuCamera,
  LuChevronRight,
  LuKeyboard,
  LuMonitor,
  LuRadar,
  LuSmartphone,
  LuWifi,
  LuWifiOff,
} from 'react-icons/lu'

import type { NearbyTransportCapability } from '@s4wave/sdk/session/session.pb.js'
import { cn } from '@s4wave/web/style/utils.js'

import { describeNearbyUnavailable } from './nearby-pairing.js'
import { SetupStepActions, SetupStepButton } from './SetupStep.js'

export interface LinkDeviceChooseStepProps {
  nearbyTransport: NearbyTransportCapability | null | undefined
  onDownload: () => void
  onGenerate: () => void
  onPairNearby: () => void
  onEnterCode: () => void
  onDirectOffer: () => void
  onDirectAnswer: () => void
  onSkip: () => void
}

// LinkDeviceChooseStep offers each way to link a device, grouped by which
// device shows the code.
export function LinkDeviceChooseStep({
  nearbyTransport,
  onDownload,
  onGenerate,
  onPairNearby,
  onEnterCode,
  onDirectOffer,
  onDirectAnswer,
  onSkip,
}: LinkDeviceChooseStepProps) {
  return (
    <div className="space-y-6">
      <OptionGroup label="Code on this device">
        <ChooseOption
          icon={LuSmartphone}
          label="Generate code for another device"
          description="Enter or scan it there"
          recommended
          onClick={onGenerate}
        />
        {nearbyTransport?.available && (
          <ChooseOption
            icon={LuRadar}
            label="Pair nearby"
            description="Same room, no internet"
            onClick={onPairNearby}
          />
        )}
        <ChooseOption
          icon={LuWifi}
          label="Show QR code"
          description="Connect directly, then paste back a response"
          onClick={onDirectOffer}
        />
        {nearbyTransport !== undefined && !nearbyTransport?.available && (
          <NearbyUnavailable reason={nearbyTransport} />
        )}
      </OptionGroup>

      <OptionGroup label="Code on your other device">
        <ChooseOption
          icon={LuKeyboard}
          label="Enter a device pairing code"
          description="8 characters"
          onClick={onEnterCode}
        />
        <ChooseOption
          icon={LuCamera}
          label="Scan QR code"
          description="Or paste it as text"
          onClick={onDirectAnswer}
        />
      </OptionGroup>

      {!isDesktop && (
        <OptionCard>
          <ChooseOption
            icon={LuMonitor}
            label="Download desktop app"
            description="macOS, Windows and Linux"
            onClick={onDownload}
          />
        </OptionCard>
      )}

      <SetupStepActions>
        <SetupStepButton rank="quiet" label="Skip for now" onClick={onSkip} />
      </SetupStepActions>
    </div>
  )
}

// NearbyUnavailable says why this host cannot pair nearby, after the options
// that work. It shows only once the host capability has loaded.
function NearbyUnavailable({
  reason,
}: {
  reason: NearbyTransportCapability | null
}) {
  return (
    <div
      role="note"
      aria-label="Pair nearby unavailable"
      className="flex items-start gap-3 px-3.5 py-2.5"
    >
      <OptionMark icon={LuWifiOff} />
      <div className="min-w-0 space-y-0.5">
        <p className="text-foreground-alt text-sm font-medium">
          Pair nearby unavailable
        </p>
        <p className="text-foreground-alt text-xs text-pretty">
          {describeNearbyUnavailable(reason ?? {})}
        </p>
      </div>
    </div>
  )
}

interface OptionGroupProps {
  label: string
  children: ReactNode
}

// OptionGroup is one card of linking options, headed by which device shows the
// pairing code, so the two capture directions read as distinct paths.
function OptionGroup({ label, children }: OptionGroupProps) {
  return (
    <section className="space-y-2">
      <h2 className="text-foreground text-xs font-medium select-none">
        {label}
      </h2>
      <OptionCard>{children}</OptionCard>
    </section>
  )
}

// OptionCard holds option rows, divided by hairlines.
function OptionCard({ children }: { children: ReactNode }) {
  return (
    <div className="border-foreground/10 bg-background-card/30 divide-foreground/6 divide-y overflow-hidden rounded-lg border">
      {children}
    </div>
  )
}

// OptionMark is the icon tile that starts an option's row; the recommended
// option's tile alone takes the brand tint.
function OptionMark({
  icon: Icon,
  recommended,
}: {
  icon: ComponentType<{ className?: string }>
  recommended?: boolean
}) {
  return (
    <span
      aria-hidden
      className={cn(
        'flex size-8 shrink-0 items-center justify-center rounded-md',
        recommended
          ? 'bg-brand/10 text-brand'
          : 'bg-foreground/5 text-foreground-alt',
      )}
    >
      <Icon className="size-4" />
    </span>
  )
}

interface ChooseOptionProps {
  icon: ComponentType<{ className?: string }>
  label: string
  description: string
  recommended?: boolean
  onClick: () => void
}

function ChooseOption({
  icon,
  label,
  description,
  recommended,
  onClick,
}: ChooseOptionProps) {
  return (
    <button
      type="button"
      onClick={onClick}
      className="hover:bg-foreground/5 active:bg-foreground/8 focus-visible:outline-brand flex w-full cursor-pointer items-center gap-3 px-3.5 py-2.5 text-left transition-colors duration-150 focus-visible:outline-2 focus-visible:-outline-offset-2"
    >
      <OptionMark icon={icon} recommended={recommended} />
      <span className="min-w-0 flex-1 space-y-0.5">
        <span className="text-foreground block text-sm font-medium">
          {label}
        </span>
        <span className="text-foreground-alt block text-xs">
          {recommended && (
            <>
              <span className="text-brand font-medium">Recommended</span>
              {' · '}
            </>
          )}
          {description}
        </span>
      </span>
      <LuChevronRight
        aria-hidden
        className="text-foreground-alt size-4 shrink-0"
      />
    </button>
  )
}

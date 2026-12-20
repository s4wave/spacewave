import type { ReactNode } from 'react'
import {
  LuCircleAlert,
  LuLoader,
  LuServer,
  LuServerOff,
  LuUnplug,
} from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'

import {
  hostStatusDetail,
  hostStatusLabel,
  type OSHostScope,
  type OSHostStatus,
} from './os-host.js'

/** OSHostStatusLineProps states one OS host status. */
export interface OSHostStatusLineProps {
  status: OSHostStatus
  // scope words the sentence for the editor or for a run; editor by default.
  scope?: OSHostScope
  // id lets a control name this line as its description.
  id?: string
  className?: string
}

/**
 * OSHostStatusLine states an OS host's status as a live status line: an
 * icon, the status label and a sentence saying what it means for the draft
 * and builds.
 */
export function OSHostStatusLine(p: OSHostStatusLineProps) {
  const look = statusLook[p.status.kind]
  return (
    <p
      id={p.id}
      role="status"
      className={cn('flex min-w-0 items-start gap-2', look.tone, p.className)}
    >
      {/* The icon sits on the first line, and the text alone sets the
          line's baseline so a row can align on it. */}
      <span
        aria-hidden
        className="flex h-4 shrink-0 items-center [&_svg]:size-3.5"
      >
        {look.icon}
      </span>
      <span className="min-w-0 self-baseline">
        <span className="font-medium">{hostStatusLabel(p.status)}.</span>{' '}
        <span className="text-foreground-alt">
          {hostStatusDetail(p.status, p.scope)}
        </span>
      </span>
    </p>
  )
}

const spin = <LuLoader className="animate-spin" />

// statusLook gives each status its icon and tone: quiet while working or
// linked, warning while the chosen host cannot serve, error on a refusal.
const statusLook: Record<
  OSHostStatus['kind'],
  { icon: ReactNode; tone: string }
> = {
  reading: { icon: spin, tone: 'text-foreground-alt' },
  unreadable: { icon: <LuCircleAlert />, tone: 'text-destructive' },
  none: { icon: <LuServerOff />, tone: 'text-warning' },
  unchosen: { icon: <LuServer />, tone: 'text-foreground' },
  removed: { icon: <LuUnplug />, tone: 'text-warning' },
  unavailable: { icon: <LuUnplug />, tone: 'text-warning' },
  connecting: { icon: spin, tone: 'text-foreground-alt' },
  refused: { icon: <LuCircleAlert />, tone: 'text-destructive' },
  ready: { icon: <LuServer />, tone: 'text-foreground' },
}

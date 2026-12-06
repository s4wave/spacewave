import {
  LuBox,
  LuRefreshCw,
  LuRotateCcw,
  LuServer,
  LuTerminal,
} from 'react-icons/lu'

import {
  RebootPolicy,
  type Config as OSSystemConfig,
} from '@go/github.com/s4wave/spacewave/os/system/system.pb.js'
import type { BlockRef } from '@go/github.com/s4wave/spacewave/db/block/block.pb.js'
import type { Revision } from '@go/github.com/s4wave/spacewave/os/system/stager/stager.pb.js'

/** PackageDiffSummary lists added, removed, and changed paths between two revisions. */
export interface PackageDiffSummary {
  added: string[]
  removed: string[]
  changed: string[]
}

/** MachineServiceItem describes one app or container running on a Machine. */
export interface MachineServiceItem {
  name: string
  image: string
  status: 'running' | 'starting' | 'stopped'
}

export interface MachineOSViewProps {
  machineName: string
  config: OSSystemConfig
  revision: Revision
  diff?: PackageDiffSummary
  services: MachineServiceItem[]
  onPolicyChange: (policy: RebootPolicy) => void
  onRequestReboot: () => void
  onRollback?: () => void
  onOpenConsole: () => void
}

function shortRef(ref?: BlockRef): string {
  const digest = ref?.hash?.hash
  if (!digest || digest.length === 0) return 'none'
  const hex = Array.from(digest.slice(0, 6))
    .map((b) => b.toString(16).padStart(2, '0'))
    .join('')
  return hex
}

function revisionStatusText(revision: Revision): string {
  switch (revision.update?.case) {
    case 'staging':
      return `Downloading update (${shortRef(revision.update.value)})`
    case 'readyToReboot':
      return `Ready to reboot into ${shortRef(revision.update.value)}`
    case 'trial':
      return `Booting trial revision (${shortRef(revision.update.value)})`
    case 'rolledBack':
      return `Rolled back from ${shortRef(revision.update.value)}`
    default:
      return 'Up to date'
  }
}

/** MachineOSView displays a Machine's OS revision, update policy, diff, and services. */
export function MachineOSView({
  machineName,
  config,
  revision,
  diff,
  services,
  onPolicyChange,
  onRequestReboot,
  onRollback,
  onOpenConsole,
}: MachineOSViewProps) {
  const isReadyToReboot = revision.update?.case === 'readyToReboot'
  const hasDiff =
    Boolean(diff) &&
    (diff!.added.length > 0 ||
      diff!.removed.length > 0 ||
      diff!.changed.length > 0)

  return (
    <div className="bg-background-primary flex h-full min-h-0 flex-col gap-4 overflow-y-auto p-4 text-sm">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b pb-3">
        <div className="flex items-center gap-2 font-medium whitespace-nowrap">
          <LuServer />
          <span>{machineName}</span>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {isReadyToReboot && (
            <button
              type="button"
              onClick={onRequestReboot}
              className="bg-foreground text-background rounded px-3 py-1 text-xs whitespace-nowrap"
            >
              <span className="inline-flex items-center gap-1">
                <LuRefreshCw />
                Reboot now
              </span>
            </button>
          )}
          {onRollback && (
            <button
              type="button"
              onClick={onRollback}
              className="hover:bg-foreground/5 rounded border px-2.5 py-1 text-xs whitespace-nowrap"
            >
              <span className="inline-flex items-center gap-1">
                <LuRotateCcw />
                Roll back
              </span>
            </button>
          )}
          <button
            type="button"
            onClick={onOpenConsole}
            className="hover:bg-foreground/5 rounded border px-2.5 py-1 text-xs whitespace-nowrap"
          >
            <span className="inline-flex items-center gap-1">
              <LuTerminal />
              Open console
            </span>
          </button>
        </div>
      </div>

      <section className="grid gap-3 sm:grid-cols-2">
        <div className="flex flex-col gap-1 rounded border p-3">
          <span className="text-xs opacity-70">Assigned OS Config</span>
          <span className="font-medium">
            {config.objectKey || 'Unassigned'}
          </span>
          <span className="text-xs opacity-70">
            Running revision: {shortRef(revision.accepted)}
          </span>
          <span role="status" className="text-xs font-medium">
            {revisionStatusText(revision)}
          </span>
        </div>

        <label className="flex flex-col gap-1 rounded border p-3">
          <span className="text-xs opacity-70">Update policy</span>
          <select
            aria-label="Update policy"
            value={String(config.rebootPolicy ?? RebootPolicy.AUTO_LATEST)}
            onChange={(e) =>
              onPolicyChange(Number(e.target.value) as RebootPolicy)
            }
            className="rounded border bg-transparent px-2 py-1 text-xs"
          >
            <option value={String(RebootPolicy.AUTO_LATEST)}>
              Follow latest
            </option>
            <option value={String(RebootPolicy.MANUAL)}>
              Manual (Ready to reboot)
            </option>
            <option value={String(RebootPolicy.MAINTENANCE_WINDOW)}>
              Maintenance window
            </option>
            <option value={String(RebootPolicy.PINNED)}>Pinned</option>
          </select>
        </label>
      </section>

      {hasDiff && diff && (
        <section className="flex flex-col gap-1.5 rounded border p-3">
          <h3 className="text-xs font-medium">Pending package changes</h3>
          <ul className="flex flex-col gap-0.5 font-mono text-xs">
            {diff.added.map((p) => (
              <li key={`add-${p}`}>+ {p}</li>
            ))}
            {diff.changed.map((p) => (
              <li key={`chg-${p}`}>~ {p}</li>
            ))}
            {diff.removed.map((p) => (
              <li key={`rem-${p}`}>- {p}</li>
            ))}
          </ul>
        </section>
      )}

      <section className="flex flex-col gap-2 border-t pt-3">
        <div className="flex items-center gap-1.5 text-xs font-medium">
          <LuBox />
          <span>Apps and containers</span>
        </div>
        {services.length === 0 ? (
          <p className="text-xs opacity-70">
            No apps or containers assigned to this Machine.
          </p>
        ) : (
          <ul className="flex flex-col gap-1">
            {services.map((svc) => (
              <li
                key={svc.name}
                className="flex items-center justify-between rounded border px-2.5 py-1.5 text-xs"
              >
                <div>
                  <div className="font-medium">{svc.name}</div>
                  <div className="opacity-70">{svc.image}</div>
                </div>
                <span>{svc.status}</span>
              </li>
            ))}
          </ul>
        )}
      </section>
    </div>
  )
}

import type { ReactNode } from 'react'
import { isDesktop } from '@aptre/bldr'

import {
  LuArrowRight,
  LuCloud,
  LuDatabase,
  LuHardDrive,
  LuLink,
  LuRefreshCw,
  LuShieldCheck,
  LuTriangleAlert,
} from 'react-icons/lu'

import {
  SettingsCard,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import {
  type StorageHealthView,
  useStorageHealth,
} from '@s4wave/app/session/storage/useStorageHealth.js'
import { formatBytes, protectionLabel } from '@s4wave/app/system/format.js'
import { cn } from '@s4wave/web/style/utils.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'

interface StorageHealthProps {
  mode: 'settings' | 'recovery'
  storageIncident?: boolean
  onOpenRecovery?: () => void
  onLinkDevice: () => void
  onUseCloud: () => void
}

// StorageHealth renders the shared settings and systemic-recovery storage
// facts. The browser section and its cleanup protection apply only in a web
// browser: the desktop app keeps its data on disk through the local daemon.
export function StorageHealth({
  mode,
  storageIncident = false,
  onOpenRecovery,
  onLinkDevice,
  onUseCloud,
}: StorageHealthProps) {
  const health = useStorageHealth()
  const canRequestProtection =
    !isDesktop && health.protectionState === 'not-protected'

  return (
    <div className="space-y-6" data-testid={`storage-health-${mode}`}>
      {mode === 'recovery' && <RecoveryStatus incident={storageIncident} />}

      {!isDesktop && <BrowserSection health={health} mode={mode} />}

      <DeviceStoreSection health={health} />

      <SyncSection sync={health.sync} />

      <ProtectSection
        canRequestProtection={canRequestProtection}
        onRequestProtection={health.requestProtection}
        onOpenRecovery={mode === 'settings' ? onOpenRecovery : undefined}
        onLinkDevice={onLinkDevice}
        onUseCloud={onUseCloud}
      />
    </div>
  )
}

// BrowserSection reports the browser's usage estimate, its cleanup
// protection, and Safari's seven-day policy.
function BrowserSection({
  health,
  mode,
}: {
  health: StorageHealthView
  mode: StorageHealthProps['mode']
}) {
  return (
    <SettingsSection title="This browser">
      <SettingsCard>
        <HealthRow
          icon={<LuHardDrive />}
          label="Storage used"
          value={formatOriginUsage(
            health.originUsageBytes,
            health.originQuotaBytes,
          )}
          detail={
            health.browserReadFailed
              ? 'The browser gave no estimate.'
              : 'The browser estimates this for the whole site.'
          }
        />
        <HealthRow
          icon={<LuShieldCheck />}
          label="Automatic cleanup protection"
          value={protectionLabel(health.protectionState)}
          detail="The browser is less likely to clear protected data. This isn't a backup."
          tone={health.protectionState === 'protected' ? 'positive' : 'neutral'}
        />
        {mode === 'settings' && health.safariCleanupRisk && (
          <HealthRow
            icon={<LuTriangleAlert />}
            label="Safari cleanup"
            value="After seven days"
            detail="Safari may clear this site if you stay away for seven days. Keep another copy."
            tone="warning"
            testId="safari-storage-risk"
          />
        )}
      </SettingsCard>
    </SettingsSection>
  )
}

// DeviceStoreSection reports the local store's physical size.
function DeviceStoreSection({ health }: { health: StorageHealthView }) {
  return (
    <SettingsSection title="This device">
      <SettingsCard>
        <HealthRow
          icon={<LuDatabase />}
          label="Disk space used"
          value={
            health.providerLoading
              ? 'Checking'
              : health.providerSupported
                ? formatBytes(health.providerBytes)
                : 'Unavailable'
          }
          detail={
            health.providerSupported
              ? 'All Spaces on this device.'
              : 'The local store gave no reading.'
          }
        >
          {health.providerSupported && (
            <TechnicalDetails>
              <p>{Number(health.blockCount).toLocaleString()} block entries</p>
            </TechnicalDetails>
          )}
        </HealthRow>
      </SettingsCard>
    </SettingsSection>
  )
}

// SyncSection reports the session's transfer activity.
function SyncSection({ sync }: { sync: StorageHealthView['sync'] }) {
  return (
    <SettingsSection title="Sync">
      <SettingsCard>
        <HealthRow
          icon={<LuRefreshCw />}
          label="Transfers"
          value={transferActivityLabel(sync)}
          detail={transferActivityDetail(sync)}
          tone={sync.error ? 'warning' : 'neutral'}
        >
          <TechnicalDetails>
            <p>Upload waiting: {sync.pendingUploadLabel}</p>
            <p>Download waiting: {sync.pendingDownloadLabel}</p>
          </TechnicalDetails>
        </HealthRow>
      </SettingsCard>
    </SettingsSection>
  )
}

// ProtectSection lists the ways to keep another copy of the Spaces.
function ProtectSection({
  canRequestProtection,
  onRequestProtection,
  onOpenRecovery,
  onLinkDevice,
  onUseCloud,
}: {
  canRequestProtection: boolean
  onRequestProtection: () => Promise<unknown> | void
  onOpenRecovery?: () => void
  onLinkDevice: () => void
  onUseCloud: () => void
}) {
  return (
    <SettingsSection
      title="Protect your Spaces"
      description="Setting up a copy doesn't prove that it's complete."
      action={
        onOpenRecovery && (
          <DashboardButton
            icon={<LuShieldCheck className="size-3.5" />}
            onClick={onOpenRecovery}
          >
            Storage recovery
          </DashboardButton>
        )
      }
    >
      <SettingsCard>
        {canRequestProtection && (
          <SolutionRow
            icon={<LuShieldCheck />}
            title="Request automatic cleanup protection"
            detail="Asks the browser not to clear this copy. It does not create another copy."
            action="Request protection"
            onAction={() => {
              void onRequestProtection()
            }}
          />
        )}
        <SolutionRow
          icon={<LuDatabase />}
          title="Export a backup"
          detail={
            isDesktop
              ? 'In a Space, choose File > Export Space. Keep the archive outside this device.'
              : 'In a Space, choose File > Export Space. Keep the archive outside this browser.'
          }
        />
        <SolutionRow
          icon={<LuLink />}
          title="Link another device"
          detail="Keep a second copy on another device."
          action="Link device"
          onAction={onLinkDevice}
        />
        <SolutionRow
          icon={<LuCloud />}
          title="Set up Spacewave Cloud"
          detail="Keep a copy in Spacewave Cloud."
          action="Cloud options"
          onAction={onUseCloud}
        />
        <SolutionRow
          icon={<LuHardDrive />}
          title="Make room after a failed save"
          detail={
            isDesktop
              ? 'Free disk space on this device, then retry.'
              : 'Remove unrelated downloads, apps or site data, then retry. Do not clear Spacewave site data.'
          }
        />
      </SettingsCard>
    </SettingsSection>
  )
}

// RecoveryStatus heads the recovery view with whether saving works.
function RecoveryStatus({ incident }: { incident: boolean }) {
  return (
    <div
      className={cn(
        'flex items-start gap-3 rounded-lg border px-3.5 py-3',
        incident
          ? 'border-warning/20 bg-warning/5'
          : 'border-success/20 bg-success/5',
      )}
      role={incident ? 'alert' : 'status'}
    >
      <IconBox tone={incident ? 'warning' : 'positive'}>
        {incident ? <LuTriangleAlert /> : <LuShieldCheck />}
      </IconBox>
      <div className="min-w-0">
        <h2 className="text-foreground text-sm font-semibold tracking-tight">
          {incident ? 'A recent save needs attention' : 'Saving works'}
        </h2>
        <p className="text-foreground-alt/70 mt-0.5 text-xs leading-relaxed">
          {incident
            ? 'Spacewave could not write a save. Free some storage, then retry the save.'
            : 'Spacewave reports no failed saves.'}
        </p>
      </div>
    </div>
  )
}

type Tone = 'neutral' | 'positive' | 'warning'

// IconBox is the fixed 28px tinted square that leads a storage row.
function IconBox({
  tone = 'neutral',
  children,
}: {
  tone?: Tone
  children: ReactNode
}) {
  return (
    <div
      className={cn(
        'flex size-7 shrink-0 items-center justify-center rounded-md [&>svg]:size-3.5',
        tone === 'positive' && 'bg-success/10 text-success',
        tone === 'warning' && 'bg-warning/10 text-warning',
        tone === 'neutral' && 'bg-foreground/5 text-foreground-alt',
      )}
      aria-hidden="true"
    >
      {children}
    </div>
  )
}

// HealthRow shows one storage reading: its label and value, then a muted
// line on what the reading does and does not mean.
function HealthRow({
  icon,
  label,
  value,
  detail,
  tone = 'neutral',
  testId,
  children,
}: {
  icon: ReactNode
  label: string
  value: string
  detail: string
  tone?: Tone
  testId?: string
  children?: ReactNode
}) {
  return (
    <div className="flex items-start gap-3 px-3.5 py-3" data-testid={testId}>
      <IconBox tone={tone}>{icon}</IconBox>
      <div className="min-w-0 flex-1">
        <div className="flex items-baseline justify-between gap-3">
          <div className="text-foreground-alt text-xs">{label}</div>
          <div
            className={cn(
              'text-right text-xs font-medium tabular-nums',
              tone === 'warning' ? 'text-warning' : 'text-foreground',
            )}
          >
            {value}
          </div>
        </div>
        <p className="text-foreground-alt/60 mt-1 text-xs leading-relaxed">
          {detail}
        </p>
        {children}
      </div>
    </div>
  )
}

// TechnicalDetails folds raw readings under a disclosure inside a row.
function TechnicalDetails({ children }: { children: ReactNode }) {
  return (
    <details className="mt-2">
      <summary className="text-foreground-alt hover:text-foreground w-fit cursor-pointer text-xs font-medium transition-colors [@media(pointer:coarse)]:min-h-11 [@media(pointer:coarse)]:py-3.5">
        Technical details
      </summary>
      <div className="text-foreground-alt/60 mt-1 space-y-1 text-xs leading-relaxed">
        {children}
      </div>
    </details>
  )
}

// SolutionRow is one action that creates or protects a copy, with its
// button on the right when the app can start it.
function SolutionRow({
  icon,
  title,
  detail,
  action,
  onAction,
}: {
  icon: ReactNode
  title: string
  detail: string
  action?: string
  onAction?: () => void
}) {
  return (
    <div className="flex items-start gap-3 px-3.5 py-3">
      <IconBox>{icon}</IconBox>
      <div className="min-w-0 flex-1">
        <h3 className="text-foreground text-xs font-medium">{title}</h3>
        <p className="text-foreground-alt/60 mt-1 text-xs leading-relaxed">
          {detail}
        </p>
      </div>
      {action && onAction && (
        <DashboardButton
          icon={<LuArrowRight className="size-3.5" />}
          onClick={onAction}
          className="shrink-0"
        >
          {action}
        </DashboardButton>
      )}
    </div>
  )
}

function transferActivityLabel(sync: StorageHealthView['sync']): string {
  if (sync.error) return 'Needs attention'
  if (sync.loading) return 'Checking'
  if (sync.active) return sync.summaryLabel
  return 'Idle'
}

function transferActivityDetail(sync: StorageHealthView['sync']): string {
  if (sync.error) {
    return sync.lastError || 'Spacewave reported a transfer problem.'
  }
  if (sync.loading) return 'Waiting for the transfer status.'
  if (sync.active) return sync.detailLabel
  return "Idle doesn't mean that another copy exists."
}

function formatOriginUsage(usage: number | null, quota: number | null): string {
  if (usage == null && quota == null) return 'Estimate unavailable'
  if (usage == null) return `Quota about ${formatBytes(quota ?? 0)}`
  if (quota == null || quota <= 0) return `${formatBytes(usage)} used`
  const percent = Math.min(100, Math.round((usage / quota) * 100))
  return `${formatBytes(usage)} of ${formatBytes(quota)} (${percent}%)`
}

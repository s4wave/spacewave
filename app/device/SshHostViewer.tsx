import { useCallback, useMemo, useState } from 'react'
import { isDesktop } from '@aptre/bldr'
import {
  LuArrowUpRight,
  LuCircleAlert,
  LuCircleCheck,
  LuFingerprint,
  LuKeyRound,
  LuPlug,
  LuServer,
  LuTerminal,
  LuTrash2,
  LuCircleX,
} from 'react-icons/lu'

import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { SshHostHandle } from '@s4wave/sdk/sshhost/sshhost.js'
import type {
  SshHost,
  SshHostCredentialRefs,
  SshHostKeyPin,
} from '@s4wave/sdk/sshhost/sshhost.pb.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { InfoCard } from '@s4wave/web/ui/InfoCard.js'
import { Button } from '@s4wave/web/ui/button.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { cn } from '@s4wave/web/style/utils.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import {
  ViewerStatus,
  type ViewerStatusProps,
} from '@s4wave/web/object/ViewerStatus.js'
import { resourceStatus } from '@s4wave/web/object/viewer-status.js'

import {
  NO_SSH_ROUTE_REASON,
  resolveSshRoute,
  type SshRoute,
} from './ssh-route.js'
import { useSshDelegates } from './useSshDelegates.js'
import { buildCreateSshHostTerminalOpData } from './terminal-action.js'
import { CreateTerminalOpTypeID } from '@s4wave/sdk/terminal/terminal_typeid.pb.js'
import { SshHostTypeID } from '@s4wave/sdk/sshhost/sshhost_typeid.pb.js'

import {
  projectSshConnectionStatus,
  type CanonicalSshConnectionStatus,
} from './ssh-connection-status.js'

export type { CanonicalSshConnectionStatus } from './ssh-connection-status.js'

function formatSshRouteHint(route: SshRoute): string {
  if (route.kind === 'delegated') {
    return `SSH connects through ${route.deviceLabel}.`
  }
  if (route.kind === 'none') {
    return NO_SSH_ROUTE_REASON
  }
  return 'Open Terminal connects directly from the Spacewave desktop app.'
}

export function SshHostViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const { navigateToObjects, spaceWorld, spaceWorldResource } =
    SpaceContainerContext.useContext()
  const handle = useAccessTypedHandle(
    worldState,
    objectKey,
    SshHostHandle,
    SshHostTypeID,
  )
  const streamFactory = useCallback(
    (h: SshHostHandle, signal: AbortSignal) => h.watchSshHostState(signal),
    [],
  )
  const stateResource = useStreamingResource(handle, streamFactory, [])
  const state: SshHost | undefined = stateResource.value ?? undefined
  const status = projectSshConnectionStatus(
    state?.lastStatus,
    stateResource.loading,
  )
  const pins = state?.hostKeyPins ?? []
  const sshDelegates = useSshDelegates(spaceWorldResource)
  const sshRoute = useMemo(
    () => resolveSshRoute(isDesktop, sshDelegates),
    [sshDelegates],
  )
  const canOpenTerminal = sshRoute.kind !== 'none'
  const canPromote = canOpenTerminal && pins.length > 0
  const {
    confirmRemove,
    setConfirmRemove,
    deleteSecrets,
    setDeleteSecrets,
    removing,
    linkedSecretCount,
    handleRemove,
  } = useSshHostRemove(spaceWorld, objectKey, state)

  const promotionCommand = useMemo(() => {
    const safeLabel = (state?.label || 'Device').replace(/"/g, '\\"')
    return `uname -sm && spacewave device setup --label "${safeLabel}"`
  }, [state?.label])

  // Until the host arrives, show what is read or why the read failed. A
  // stream that ends without a host offers to read the host again.
  const readStatus: ViewerStatusProps | null = state
    ? null
    : (resourceStatus('the SSH Host', stateResource) ?? {
        state: 'failed',
        message: 'The SSH Host returned no details.',
        retry: stateResource.retry,
      })

  const handleOpenTerminal = async (command?: string) => {
    if (!state) return
    try {
      const terminalOp = await buildCreateSshHostTerminalOpData({
        host: state,
        hostObjectKey: objectKey,
        delegateDeviceObjectKey:
          sshRoute.kind === 'delegated' ? sshRoute.deviceObjectKey : undefined,
        delegateDevicePeerId:
          sshRoute.kind === 'delegated' ? sshRoute.devicePeerId : undefined,
        world: spaceWorld,
        command,
      })
      if (!terminalOp) return
      await spaceWorld.applyWorldOp(
        CreateTerminalOpTypeID,
        terminalOp.opData,
        '',
      )
      navigateToObjects([terminalOp.objectKey])
    } catch {
      toast.error('Could not open the Terminal. Try again.')
    }
  }

  return (
    <div className="bg-background-primary flex h-full w-full min-w-0 flex-col overflow-hidden">
      <ViewerBar
        icon={<LuServer />}
        title={state?.label || 'SSH Host'}
        actions={buildSshHostViewerActions({
          hasState: !!state,
          canOpenTerminal,
          onOpenTerminal: () => void handleOpenTerminal(),
          onToggleRemove: () => setConfirmRemove((prev) => !prev),
        })}
      />
      {state && confirmRemove && (
        <SshHostRemoveNotice
          linkedSecretCount={linkedSecretCount}
          deleteSecrets={deleteSecrets}
          removing={removing}
          onDeleteSecretsChange={setDeleteSecrets}
          onConfirm={() => void handleRemove()}
          onCancel={() => setConfirmRemove(false)}
        />
      )}
      <div
        className={cn(
          '@container min-h-0 flex-1 overflow-auto',
          state && 'viewer-inset',
        )}
      >
        {readStatus ? <ViewerStatus {...readStatus} /> : null}
        {state && (
          <div className="mx-auto flex w-full max-w-4xl flex-col gap-4">
            <SshHostSummaryCard
              host={state}
              status={status}
              trusted={pins.length > 0}
              routeHint={formatSshRouteHint(sshRoute)}
            />

            <InfoCard
              icon={<LuPlug className="text-foreground-alt/60 size-3.5" />}
              title="Connection"
            >
              <div className="flex items-start gap-2">
                <CanonicalStatusIcon state={status.state} />
                <div className="min-w-0">
                  <div className="text-foreground text-sm font-medium">
                    {status.label}
                  </div>
                  <div className="text-foreground-alt/70 mt-1 text-xs leading-relaxed">
                    {status.detail}
                  </div>
                  {status.observedAt && (
                    <div className="text-foreground-alt/50 mt-1 text-xs">
                      Last checked {formatObservedAt(status.observedAt)}
                    </div>
                  )}
                </div>
              </div>
            </InfoCard>

            <InfoCard
              icon={<LuKeyRound className="text-foreground-alt/60 size-3.5" />}
              title="Sign-in"
            >
              <CredentialRows refs={state.credentials} />
            </InfoCard>

            <InfoCard
              icon={
                <LuFingerprint className="text-foreground-alt/60 size-3.5" />
              }
              title="Host identity"
            >
              {pins.length === 0 ? (
                <div className="text-foreground-alt/70 text-xs leading-relaxed">
                  The first connection asks you to confirm this host&apos;s
                  identity. Later connections check it matches.
                </div>
              ) : (
                <div className="divide-foreground/8 divide-y">
                  {pins.map((pin) => (
                    <TrustPinRow
                      key={`${pin.algorithm}:${pin.sha256Fingerprint || pin.publicKey}`}
                      pin={pin}
                    />
                  ))}
                </div>
              )}
            </InfoCard>

            <SshHostPromoteCard
              canPromote={canPromote}
              hasPins={pins.length > 0}
              promotionCommand={promotionCommand}
              onRunPromotion={() => void handleOpenTerminal(promotionCommand)}
            />
          </div>
        )}
      </div>
    </div>
  )
}

// SshHostSummaryCard heads the SSH Host's body: its address and connection
// status, who it signs in as, how, whether its identity is trusted, and how a
// Terminal reaches it.
function SshHostSummaryCard({
  host,
  status,
  trusted,
  routeHint,
}: {
  host: SshHost
  status: CanonicalSshConnectionStatus
  trusted: boolean
  routeHint: string
}) {
  return (
    <InfoCard>
      <div className="flex flex-wrap items-start justify-between gap-x-3 gap-y-2">
        <div className="min-w-0">
          <div className="text-foreground text-sm font-semibold break-all">
            {formatEndpoint(host)}
          </div>
          <div className="text-foreground-alt/70 mt-1 text-xs">
            Reached over SSH
          </div>
        </div>
        <CanonicalStatus status={status} />
      </div>
      <div className="border-foreground/8 mt-3 grid grid-cols-1 gap-2 border-t pt-3 text-xs @md:grid-cols-3">
        <HostMeta label="User" value={host.endpoint?.username || 'Not set'} />
        <HostMeta label="Sign-in" value={credentialSummary(host.credentials)} />
        <HostMeta
          label="Host identity"
          value={trusted ? 'Trusted' : 'Confirmed on first connection'}
        />
      </div>
      <p className="text-foreground-alt/60 mt-3 text-xs leading-relaxed">
        {routeHint}
      </p>
    </InfoCard>
  )
}

function buildSshHostViewerActions({
  hasState,
  canOpenTerminal,
  onOpenTerminal,
  onToggleRemove,
}: {
  hasState: boolean
  canOpenTerminal: boolean
  onOpenTerminal: () => void
  onToggleRemove: () => void
}) {
  if (!hasState) return []
  return [
    {
      id: 'terminal',
      label: 'Open Terminal',
      icon: <LuTerminal />,
      disabled: !canOpenTerminal,
      onClick: onOpenTerminal,
    },
    {
      id: 'remove',
      label: 'Remove',
      icon: <LuTrash2 />,
      onClick: onToggleRemove,
    },
  ]
}

function useSshHostRemove(
  spaceWorld: { deleteObject: (key: string) => Promise<unknown> },
  objectKey: string,
  state: SshHost | undefined,
) {
  const [confirmRemove, setConfirmRemove] = useState(false)
  const [deleteSecrets, setDeleteSecrets] = useState(false)
  const [removing, setRemoving] = useState(false)
  const linkedSecretKeys = useMemo(
    () =>
      [
        state?.credentials?.privateKeySecretObjectKey,
        state?.credentials?.passwordSecretObjectKey,
        state?.credentials?.passphraseSecretObjectKey,
      ].filter((key): key is string => !!key?.trim()),
    [state?.credentials],
  )
  const handleRemove = useCallback(async () => {
    if (removing) return
    setRemoving(true)
    try {
      await spaceWorld.deleteObject(objectKey)
      if (deleteSecrets) {
        await Promise.all(
          linkedSecretKeys.map((key) => spaceWorld.deleteObject(key)),
        )
      }
      toast.success('SSH Host removed')
      setConfirmRemove(false)
    } catch {
      toast.error('Could not remove the SSH Host. Try again.')
    } finally {
      setRemoving(false)
    }
  }, [deleteSecrets, linkedSecretKeys, objectKey, removing, spaceWorld])
  return {
    confirmRemove,
    setConfirmRemove,
    deleteSecrets,
    setDeleteSecrets,
    removing,
    linkedSecretCount: linkedSecretKeys.length,
    handleRemove,
  }
}

// SshHostRemoveNotice asks under the bar before Remove deletes the SSH Host,
// and offers to delete the Secrets its sign-in uses too.
function SshHostRemoveNotice({
  linkedSecretCount,
  deleteSecrets,
  removing,
  onDeleteSecretsChange,
  onConfirm,
  onCancel,
}: {
  linkedSecretCount: number
  deleteSecrets: boolean
  removing: boolean
  onDeleteSecretsChange: (checked: boolean) => void
  onConfirm: () => void
  onCancel: () => void
}) {
  return (
    <ViewerNotice
      testId="ssh-host-remove-confirm"
      tone="alert"
      icon={<LuTrash2 />}
      actions={
        <>
          <Button
            variant="destructive"
            size="xs"
            disabled={removing}
            onClick={onConfirm}
          >
            {removing ? 'Removing…' : 'Confirm remove'}
          </Button>
          <Button
            variant="outline"
            size="xs"
            disabled={removing}
            onClick={onCancel}
          >
            Cancel
          </Button>
        </>
      }
    >
      <span className="block">
        Remove this SSH Host from the Space? Its saved sign-in Secrets stay
        unless you delete them too.
      </span>
      {linkedSecretCount > 0 && (
        <label className="mt-1 flex items-center gap-2 pointer-coarse:min-h-11">
          <input
            type="checkbox"
            checked={deleteSecrets}
            disabled={removing}
            onChange={(e) => onDeleteSecretsChange(e.target.checked)}
          />
          Also delete its {linkedSecretCount} saved Secret
          {linkedSecretCount === 1 ? '' : 's'}
        </label>
      )}
    </ViewerNotice>
  )
}

function SshHostPromoteCard({
  canPromote,
  hasPins,
  promotionCommand,
  onRunPromotion,
}: {
  canPromote: boolean
  hasPins: boolean
  promotionCommand: string
  onRunPromotion: () => void
}) {
  return (
    <InfoCard
      icon={<LuArrowUpRight className="text-foreground-alt/60 size-3.5" />}
      title="Make it a managed Device"
    >
      {!canPromote ? (
        <div className="text-foreground-alt/70 text-xs leading-relaxed">
          {!hasPins
            ? "Connect once and confirm the host's identity before making it a managed Device."
            : NO_SSH_ROUTE_REASON}
        </div>
      ) : (
        <div className="space-y-2">
          <p className="text-foreground-alt/80 text-xs leading-relaxed">
            This command runs on the host over SSH and sets it up as a managed
            Device. The SSH Host stays here as a fallback.
          </p>
          <pre className="border-foreground/8 bg-background/40 text-foreground text-metadata overflow-x-auto rounded border p-2 font-mono">
            {promotionCommand}
          </pre>
          <Button variant="outline" size="sm" onClick={onRunPromotion}>
            <LuTerminal className="size-3.5" />
            Run setup in Terminal
          </Button>
        </div>
      )}
    </InfoCard>
  )
}

function HostMeta({ label, value }: { label: string; value: string }) {
  return (
    <div className="min-w-0">
      <div className="text-foreground-alt/60 text-xs">{label}</div>
      <div
        className="text-foreground mt-0.5 truncate text-xs font-medium"
        title={value}
      >
        {value}
      </div>
    </div>
  )
}

function CanonicalStatus({ status }: { status: CanonicalSshConnectionStatus }) {
  return (
    <div className="flex shrink-0 items-center gap-1.5">
      <CanonicalStatusIcon state={status.state} />
      <span className="text-foreground text-xs font-medium">
        {status.label}
      </span>
    </div>
  )
}

function CanonicalStatusIcon({
  state,
}: {
  state: CanonicalSshConnectionStatus['state']
}) {
  if (state === 'ready') {
    return <LuCircleCheck aria-hidden className="text-success size-3.5" />
  }
  if (state === 'failed') {
    return <LuCircleX aria-hidden className="text-destructive size-3.5" />
  }
  return <LuCircleAlert aria-hidden className="text-warning size-3.5" />
}

function CredentialRows({ refs }: { refs?: SshHostCredentialRefs }) {
  const summary = credentialSummary(refs)
  return (
    <div className="space-y-2">
      <div className="text-foreground text-sm font-medium">{summary}</div>
      <details className="text-xs">
        <summary className="text-foreground-alt/70 cursor-pointer [@media(pointer:coarse)]:min-h-11 [@media(pointer:coarse)]:py-3.5">
          Details
        </summary>
        <div className="text-foreground-alt/60 mt-2 space-y-1 font-mono text-xs break-all">
          <div>Private key: {refs?.privateKeySecretObjectKey || 'none'}</div>
          <div>Password: {refs?.passwordSecretObjectKey || 'none'}</div>
          <div>Passphrase: {refs?.passphraseSecretObjectKey || 'none'}</div>
        </div>
      </details>
    </div>
  )
}

function credentialSummary(refs?: SshHostCredentialRefs): string {
  if (refs?.privateKeySecretObjectKey) return 'Saved private key'
  if (refs?.passwordSecretObjectKey) return 'Saved password'
  return 'Nothing saved'
}

function TrustPinRow({ pin }: { pin: SshHostKeyPin }) {
  return (
    <div className="sm:grid-cols-form grid gap-1 py-2 first:pt-0 last:pb-0">
      <div className="text-foreground-alt/70 text-xs">
        {pin.algorithm || 'Key'}
      </div>
      <div className="text-foreground min-w-0 font-mono text-xs break-all">
        {pin.sha256Fingerprint || pin.publicKey || 'No fingerprint recorded'}
      </div>
    </div>
  )
}

function formatEndpoint(state: SshHost): string {
  const endpoint = state.endpoint
  if (!endpoint?.host) return 'No address set'
  return `${endpoint.host}:${endpoint.port || 22}`
}

function formatObservedAt(timestamp: Date): string {
  return timestamp.toLocaleTimeString([], {
    hour: '2-digit',
    minute: '2-digit',
  })
}

import { useCallback, useMemo, useState } from 'react'
import { isDesktop } from '@aptre/bldr'
import {
  LuArrowUpRight,
  LuCircleAlert,
  LuCircleCheck,
  LuServer,
  LuShield,
  LuTerminal,
  LuTrash2,
  LuCircleX,
} from 'react-icons/lu'

import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { SshHostHandle } from '@s4wave/sdk/sshhost/sshhost.js'
import {
  SshHostProbeState,
  type SshHost,
  type SshHostCredentialRefs,
  type SshHostKeyPin,
} from '@s4wave/sdk/sshhost/sshhost.pb.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { InfoCard } from '@s4wave/web/ui/InfoCard.js'
import { Button } from '@s4wave/web/ui/button.js'
import { toast } from '@s4wave/web/ui/toaster.js'
import { cn } from '@s4wave/web/style/utils.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import {
  resourceStatus,
  ViewerStatus,
  type ViewerStatusProps,
} from '@s4wave/web/object/ViewerStatus.js'

import {
  NO_SSH_ROUTE_REASON,
  resolveSshRoute,
  type SshRoute,
} from './ssh-route.js'
import { useSshDelegates } from './useSshDelegates.js'
import { buildCreateSshHostTerminalOpData } from './terminal-action.js'
import { CreateTerminalOpTypeID } from '@s4wave/sdk/terminal/terminal_typeid.pb.js'
import { SshHostTypeID } from '@s4wave/sdk/sshhost/sshhost_typeid.pb.js'

export interface CanonicalSshConnectionStatus {
  state: 'connecting' | 'ready' | 'failed' | 'unknown'
  label: 'Connecting' | 'Ready' | 'Failed' | 'Unknown'
  detail: string
  observedAt?: Date
}

export function projectSshConnectionStatus(
  lastStatus: SshHost['lastStatus'] | undefined,
  loading = false,
): CanonicalSshConnectionStatus {
  const error = lastStatus?.error?.trim() ?? ''
  const message = lastStatus?.message?.trim() ?? ''
  const hasTimeout = /timeout|timed out|deadline/i.test(`${error} ${message}`)
  if (loading && !lastStatus) {
    return {
      state: 'connecting',
      label: 'Connecting',
      detail: 'Checking the SSH endpoint and host-key trust.',
    }
  }
  if (error || hasTimeout || lastStatus?.state === SshHostProbeState.FAILED) {
    const detail = hasTimeout
      ? 'The last connection attempt timed out. Check the host and network, then try again.'
      : /auth|credential|permission|denied/i.test(`${error} ${message}`)
        ? 'The last connection attempt was not accepted. Check the username and credential.'
        : 'The last connection attempt failed. Check the connection details and try again.'
    return {
      state: 'failed',
      label: 'Failed',
      detail,
      observedAt: lastStatus?.observedAt,
    }
  }
  if (lastStatus?.state === SshHostProbeState.READY) {
    return {
      state: 'ready',
      label: 'Ready',
      detail: 'Connected and host key verified.',
      observedAt: lastStatus.observedAt,
    }
  }
  return {
    state: 'unknown',
    label: 'Unknown',
    detail: 'No connection check has completed yet.',
    observedAt: lastStatus?.observedAt,
  }
}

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
      toast.error('Terminal could not be opened. Try again.')
    }
  }

  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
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
      <div className={cn('min-h-0 flex-1 overflow-auto', state && 'px-4 py-3')}>
        {readStatus ? <ViewerStatus {...readStatus} /> : null}
        {state && (
          <div className="mx-auto flex w-full max-w-4xl flex-col gap-4">
            <InfoCard>
              <div className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
                <div className="min-w-0">
                  <div className="text-foreground text-sm font-semibold">
                    {formatEndpoint(state)}
                  </div>
                  <div className="text-foreground-alt/70 mt-1 text-xs">
                    SSH-only connection
                  </div>
                </div>
                <CanonicalStatus status={status} />
              </div>
              <div className="border-foreground/8 mt-3 grid gap-2 border-t pt-3 text-xs sm:grid-cols-4">
                <HostMeta label="Mode" value="SSH-only" />
                <HostMeta
                  label="User"
                  value={state.endpoint?.username || 'Unknown'}
                />
                <HostMeta
                  label="Credential"
                  value={credentialSummary(state.credentials)}
                />
                <HostMeta
                  label="Trust"
                  value={
                    pins.length ? 'Pinned host key' : 'Ask on first connection'
                  }
                />
              </div>
              <p className="text-foreground-alt/60 mt-3 text-xs leading-relaxed">
                {formatSshRouteHint(sshRoute)}
              </p>
            </InfoCard>

            <InfoCard
              icon={
                <LuCircleAlert className="text-foreground-alt/60 size-3.5" />
              }
              title="Connection status"
            >
              <div className="flex items-start gap-2">
                <CanonicalStatusIcon state={status.state} />
                <div>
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
              icon={<LuShield className="text-foreground-alt/60 size-3.5" />}
              title="Credentials"
            >
              <CredentialRows refs={state.credentials} />
            </InfoCard>

            <InfoCard
              icon={<LuShield className="text-foreground-alt/60 size-3.5" />}
              title="Host-key trust"
            >
              {pins.length === 0 ? (
                <div className="text-foreground-alt/70 text-xs">
                  Ask on first connection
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

            {confirmRemove && (
              <SshHostRemoveCard
                linkedSecretCount={linkedSecretCount}
                deleteSecrets={deleteSecrets}
                removing={removing}
                onDeleteSecretsChange={setDeleteSecrets}
                onConfirm={() => void handleRemove()}
                onCancel={() => setConfirmRemove(false)}
              />
            )}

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
      toast.error('SSH Host could not be removed. Try again.')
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

function SshHostRemoveCard({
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
    <InfoCard
      icon={<LuTrash2 className="text-destructive size-3.5" />}
      title="Remove SSH Host"
    >
      <p className="text-foreground-alt/80 text-xs leading-relaxed">
        Removing this SSH Host deletes its Space entry. Referenced credential
        Secrets are kept by default unless you choose to delete them too.
      </p>
      {linkedSecretCount > 0 && (
        <label className="text-foreground mt-2 flex items-center gap-2 text-xs">
          <input
            type="checkbox"
            checked={deleteSecrets}
            onChange={(e) => onDeleteSecretsChange(e.target.checked)}
          />
          Also delete {linkedSecretCount} linked credential Secret
          {linkedSecretCount === 1 ? '' : 's'}
        </label>
      )}
      <div className="mt-3 flex items-center gap-2">
        <Button
          variant="destructive"
          size="sm"
          disabled={removing}
          onClick={onConfirm}
        >
          {removing ? 'Removing…' : 'Confirm remove'}
        </Button>
        <Button
          variant="outline"
          size="sm"
          disabled={removing}
          onClick={onCancel}
        >
          Cancel
        </Button>
      </div>
    </InfoCard>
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
      title="Promote to Managed Device"
    >
      {!canPromote ? (
        <div className="text-foreground-alt/70 text-xs leading-relaxed">
          {!hasPins
            ? 'Connect once and verify the SSH host key before promoting this host to a managed Device.'
            : NO_SSH_ROUTE_REASON}
        </div>
      ) : (
        <div className="space-y-2">
          <p className="text-foreground-alt/80 text-xs leading-relaxed">
            Host key is pinned. Preview the exact command that will run over SSH
            to start SpaceLink enrollment. This SSH Host stays linked as an
            optional fallback.
          </p>
          <pre className="border-foreground/8 bg-background/40 text-foreground text-metadata overflow-x-auto rounded border p-2 font-mono">
            {promotionCommand}
          </pre>
          <Button variant="outline" size="sm" onClick={onRunPromotion}>
            <LuArrowUpRight className="size-3.5" />
            Run promotion in Terminal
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
      <div className="text-foreground mt-0.5 truncate text-xs font-medium">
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
  const Icon =
    state === 'ready'
      ? LuCircleCheck
      : state === 'failed'
        ? LuCircleX
        : LuCircleAlert
  return (
    <Icon
      className={cn(
        'size-3.5',
        state === 'ready'
          ? 'text-success'
          : state === 'failed'
            ? 'text-destructive'
            : 'text-warning',
      )}
    />
  )
}

function CredentialRows({ refs }: { refs?: SshHostCredentialRefs }) {
  const summary = credentialSummary(refs)
  return (
    <div className="space-y-2">
      <div className="text-foreground text-sm font-medium">{summary}</div>
      <details className="text-xs">
        <summary className="text-foreground-alt/70 cursor-pointer [@media(pointer:coarse)]:min-h-11 [@media(pointer:coarse)]:py-3.5">
          Technical credential details
        </summary>
        <div className="text-foreground-alt/60 mt-2 space-y-1 font-mono text-xs">
          <div>
            Private key: {refs?.privateKeySecretObjectKey || 'not linked'}
          </div>
          <div>Password: {refs?.passwordSecretObjectKey || 'not linked'}</div>
          <div>
            Passphrase: {refs?.passphraseSecretObjectKey || 'not linked'}
          </div>
        </div>
      </details>
    </div>
  )
}

function credentialSummary(refs?: SshHostCredentialRefs): string {
  if (refs?.privateKeySecretObjectKey) return 'Private key linked'
  if (refs?.passwordSecretObjectKey) return 'Password linked'
  return 'No credential linked'
}

function TrustPinRow({ pin }: { pin: SshHostKeyPin }) {
  return (
    <div className="sm:grid-cols-form grid gap-1 py-2 first:pt-0 last:pb-0">
      <div className="text-foreground-alt/70 text-xs">
        {pin.algorithm || 'unknown'}
      </div>
      <div className="text-foreground min-w-0 font-mono text-xs break-all">
        {pin.sha256Fingerprint || pin.publicKey || 'unfingerprinted'}
      </div>
    </div>
  )
}

function formatEndpoint(state: SshHost): string {
  const endpoint = state.endpoint
  if (!endpoint?.host) return 'Unknown endpoint'
  return `${endpoint.host}:${endpoint.port || 22}`
}

function formatObservedAt(timestamp: Date): string {
  return timestamp.toLocaleTimeString([], {
    hour: '2-digit',
    minute: '2-digit',
  })
}

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { useMountAccount } from '@s4wave/web/hooks/useMountAccount.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import {
  ViewerStatus,
  type ViewerStatusProps,
} from '@s4wave/web/object/ViewerStatus.js'
import { resourceStatus } from '@s4wave/web/object/viewer-status.js'
import { ViewerRailGlyph, ViewerSide } from '@s4wave/web/object/ViewerSide.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'
import { useCallback, useState } from 'react'
import {
  LuCamera,
  LuMonitor,
  LuServer,
  LuShieldOff,
  LuTerminal,
  LuTrash2,
  LuTriangleAlert,
} from 'react-icons/lu'
import { Button } from '@s4wave/web/ui/button.js'

import {
  type Device,
  type DeviceCapability,
  DeviceAvailabilityState,
  type DeviceLinkPathClass,
  DeviceSetupState,
  DeviceUpdateState,
  RetireDeviceOp,
} from '@s4wave/sdk/device/device.pb.js'
import { DeviceHandle } from '@s4wave/sdk/device/device.js'
import type { Account } from '@s4wave/sdk/account/account.js'
import type { Session } from '@s4wave/sdk/session/session.js'

import { DeviceCapabilityTable } from './DeviceCapabilityTable.js'
import { DeviceDrive } from './DeviceDrive.js'
import { isBrowsableCheckoutRoot } from './checkout-root.js'
import { describeDeviceLinkPath } from './device-link-path.js'
import { buildCreateFrameOpData, getFrameAction } from './frame-action.js'
import {
  buildCreateTerminalOpData,
  findOpenableTerminalCapability,
  isOpenableTerminalCapability,
} from './terminal-action.js'
import { CreateTerminalOpTypeID } from '@s4wave/sdk/terminal/terminal_typeid.pb.js'
import {
  DeviceTypeID,
  RetireDeviceOpTypeID,
} from '@s4wave/sdk/device/device_typeid.pb.js'

export function DeviceViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  // Open the Device through the current Space's typed resource grant.
  const deviceObjectKey = getObjectKey(objectInfo)
  const { navigateToObjects, spaceWorld } = SpaceContainerContext.useContext()
  const session = useResourceValue(SessionContext.useContext()) as
    | Session
    | undefined
  const { providerId, accountId, isCloud } = useSessionInfo(session)
  const localAccount = useResourceValue(
    useMountAccount(providerId, accountId, !isCloud),
  )
  const handle = useAccessTypedHandle(
    worldState,
    deviceObjectKey,
    DeviceHandle,
    DeviceTypeID,
  )

  // Observe transport reachability and the durable record through one projection.
  const streamFactory = useCallback(
    (h: DeviceHandle, signal: AbortSignal) => h.watchDeviceAvailability(signal),
    [],
  )
  const stateResource = useStreamingResource(handle, streamFactory, [])
  const state = stateResource.value?.device
  const isRevoked = state?.setupState === DeviceSetupState.REVOKED
  const capabilities = isRevoked ? [] : (state?.capabilities ?? [])
  const terminalCapability = isRevoked
    ? undefined
    : findOpenableTerminalCapability(state)
  const frameCapabilities = capabilities.flatMap((capability) => {
    const action = getFrameAction(capability)
    return action ? [{ capability, action }] : []
  })
  const {
    confirmRetire,
    setConfirmRetire,
    retiring,
    handleRetire,
    confirmPurge,
    setConfirmPurge,
    purging,
    handlePurge,
  } = useDeviceLifecycle({
    spaceWorld,
    localAccount,
    deviceObjectKey,
    peerId: state?.peerId,
    isRevoked,
  })

  // A browsed root stays selected while its Device disconnects and returns.
  const [checkout, setCheckout] = useState<DeviceCapability | null>(null)
  const closeCheckout = useCallback(() => setCheckout(null), [])

  // Open a Terminal from the Device's declared capability.
  const handleOpenTerminal = async () => {
    if (!state || !terminalCapability) return
    try {
      const terminalOp = await buildCreateTerminalOpData({
        device: state,
        deviceObjectKey,
        world: spaceWorld,
      })
      if (!terminalOp) return
      await spaceWorld.applyWorldOp(
        CreateTerminalOpTypeID,
        terminalOp.opData,
        '',
      )
      navigateToObjects([terminalOp.objectKey])
    } catch (err) {
      toast.error(
        err instanceof Error ? err.message : 'Failed to open terminal',
      )
    }
  }

  // Open a Camera or Display linked to the selected Device capability.
  const handleOpenFrame = async (capability: DeviceCapability) => {
    if (!state) return
    try {
      const frameOp = await buildCreateFrameOpData({
        device: state,
        deviceObjectKey,
        capability,
        world: spaceWorld,
      })
      if (!frameOp) return
      await spaceWorld.applyWorldOp(frameOp.typename, frameOp.opData, '')
      navigateToObjects([frameOp.objectKey])
    } catch (err) {
      toast.error(
        err instanceof Error ? err.message : 'Failed to open the viewer',
      )
    }
  }

  // Open what an opened capability row serves. Other rows only become selected.
  const handleOpenCapability = (capability: DeviceCapability) => {
    if (isBrowsableCheckoutRoot(capability)) {
      setCheckout(capability)
      return
    }
    if (isOpenableTerminalCapability(capability)) {
      void handleOpenTerminal()
      return
    }
    void handleOpenFrame(capability)
  }

  // List the device's facts in the side column and the Details popover.
  const platform = [state?.platform?.os, state?.platform?.arch]
    .filter(Boolean)
    .join(', ')
  const updateFailed = state?.updateState === DeviceUpdateState.FAILED
  const statusError = state?.lastStatus?.error
  const facts = state ? (
    <DeviceFacts
      device={state}
      liveness={stateResource.value?.state}
      linkPath={stateResource.value?.linkPathClass}
      platform={platform}
    />
  ) : null

  // Until the device arrives, show what is read or why the read failed. A
  // stream that ends without a device offers to read the device again.
  const status: ViewerStatusProps | null = state
    ? null
    : (resourceStatus('the device', stateResource) ?? {
        state: 'failed',
        message: 'The Device returned no details.',
        retry: stateResource.retry,
      })

  if (checkout) {
    return (
      <DeviceDrive
        handle={handle}
        device={stateResource}
        selection={checkout}
        back={closeCheckout}
      />
    )
  }

  const actions = buildDeviceViewerActions({
    hasState: !!state,
    terminalCapability,
    frameCapabilities,
    isRevoked,
    onOpenTerminal: () => void handleOpenTerminal(),
    onOpenFrame: (cap) => void handleOpenFrame(cap),
    onToggleRetire: () => setConfirmRetire((prev) => !prev),
    onTogglePurge: () => setConfirmPurge((prev) => !prev),
  })

  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <ViewerBar
        icon={<LuServer />}
        title={state?.label || 'Device'}
        description={platform || undefined}
        details={facts ? { label: 'Device', facts, narrow: true } : undefined}
        actions={actions}
      />
      <DeviceLifecycleBanner
        isRevoked={isRevoked}
        confirmRetire={confirmRetire}
        retiring={retiring}
        confirmPurge={confirmPurge}
        purging={purging}
        onConfirmRetire={() => void handleRetire()}
        onCancelRetire={() => setConfirmRetire(false)}
        onConfirmPurge={() => void handlePurge()}
        onCancelPurge={() => setConfirmPurge(false)}
      />
      <DeviceStatusErrorBanner error={statusError} />
      {status ? <ViewerStatus {...status} /> : null}
      {state && (
        <ViewerSide
          label="Device"
          facts={facts}
          rail={
            updateFailed ? (
              <ViewerRailGlyph
                label="Update failed"
                icon={<LuTriangleAlert className="text-destructive" />}
              />
            ) : null
          }
        >
          <DeviceCapabilityTable
            capabilities={capabilities}
            onOpenCapability={handleOpenCapability}
            onBrowse={setCheckout}
          />
        </ViewerSide>
      )}
    </div>
  )
}

function buildDeviceViewerActions({
  hasState,
  terminalCapability,
  frameCapabilities,
  isRevoked,
  onOpenTerminal,
  onOpenFrame,
  onToggleRetire,
  onTogglePurge,
}: {
  hasState: boolean
  terminalCapability: DeviceCapability | undefined
  frameCapabilities: Array<{
    capability: DeviceCapability
    action: { prefix: string; label: string }
  }>
  isRevoked: boolean
  onOpenTerminal: () => void
  onOpenFrame: (capability: DeviceCapability) => void
  onToggleRetire: () => void
  onTogglePurge: () => void
}) {
  if (!hasState) return []
  return [
    ...(terminalCapability
      ? [
          {
            id: 'terminal',
            label: 'Open Terminal',
            icon: <LuTerminal />,
            onClick: onOpenTerminal,
          },
        ]
      : []),
    ...frameCapabilities.map(({ capability, action }) => ({
      id: `${action.prefix}${capability.id}`,
      label: `Open ${capability.label || action.label}`,
      icon: action.label === 'Display' ? <LuMonitor /> : <LuCamera />,
      onClick: () => onOpenFrame(capability),
    })),
    ...(isRevoked
      ? [
          {
            id: 'purge',
            label: 'Purge',
            icon: <LuTrash2 />,
            onClick: onTogglePurge,
          },
        ]
      : [
          {
            id: 'retire',
            label: 'Retire',
            icon: <LuShieldOff />,
            onClick: onToggleRetire,
          },
        ]),
  ]
}

function useDeviceLifecycle({
  spaceWorld,
  localAccount,
  deviceObjectKey,
  peerId,
  isRevoked,
}: {
  spaceWorld: {
    applyWorldOp: (
      opId: string,
      opData: Uint8Array,
      msg: string,
    ) => Promise<unknown>
    deleteObject: (key: string) => Promise<unknown>
  }
  localAccount: Account | null | undefined
  deviceObjectKey: string
  peerId: string | undefined
  isRevoked: boolean
}) {
  const [confirmRetire, setConfirmRetire] = useState(false)
  const [retiring, setRetiring] = useState(false)
  const [confirmPurge, setConfirmPurge] = useState(false)
  const [purging, setPurging] = useState(false)

  const handleRetire = useCallback(async () => {
    if (retiring || isRevoked) return
    setRetiring(true)
    try {
      if (peerId && localAccount) {
        await localAccount
          .revokeSession({ sessionPeerId: peerId })
          .catch(() => {})
      }
      await spaceWorld.applyWorldOp(
        RetireDeviceOpTypeID,
        RetireDeviceOp.toBinary({
          objectKey: deviceObjectKey,
          timestamp: new Date(),
        }),
        '',
      )
      toast.success('Device retired')
      setConfirmRetire(false)
    } catch {
      toast.error('Device could not be retired. Try again.')
    } finally {
      setRetiring(false)
    }
  }, [deviceObjectKey, isRevoked, localAccount, peerId, retiring, spaceWorld])

  const handlePurge = useCallback(async () => {
    if (purging || !isRevoked) return
    setPurging(true)
    try {
      await spaceWorld.deleteObject(deviceObjectKey)
      toast.success('Revoked Device purged')
      setConfirmPurge(false)
    } catch {
      toast.error('Revoked Device could not be purged. Try again.')
    } finally {
      setPurging(false)
    }
  }, [deviceObjectKey, isRevoked, purging, spaceWorld])

  return {
    confirmRetire,
    setConfirmRetire,
    retiring,
    handleRetire,
    confirmPurge,
    setConfirmPurge,
    purging,
    handlePurge,
  }
}

function DeviceStatusErrorBanner({ error }: { error?: string }) {
  if (!error) return null
  return (
    <div
      role="alert"
      className="border-foreground/8 text-destructive viewer-inset-x flex shrink-0 items-center gap-2 border-b py-1 text-xs [&_svg]:size-3.5"
    >
      <LuTriangleAlert aria-hidden className="shrink-0" />
      <span className="min-w-0">{error}</span>
    </div>
  )
}

function DeviceLifecycleBanner({
  isRevoked,
  confirmRetire,
  retiring,
  confirmPurge,
  purging,
  onConfirmRetire,
  onCancelRetire,
  onConfirmPurge,
  onCancelPurge,
}: {
  isRevoked: boolean
  confirmRetire: boolean
  retiring: boolean
  confirmPurge: boolean
  purging: boolean
  onConfirmRetire: () => void
  onCancelRetire: () => void
  onConfirmPurge: () => void
  onCancelPurge: () => void
}) {
  if (!isRevoked) {
    if (!confirmRetire) return null
    return (
      <div className="border-foreground/8 bg-background-card/30 viewer-inset-x flex shrink-0 items-center justify-between gap-2 border-b py-2 text-xs">
        <span className="text-foreground-alt">
          Retire this Device? Its session and Space access will be revoked while
          its history remains readable.
        </span>
        <div className="flex items-center gap-2">
          <Button
            variant="destructive"
            size="sm"
            disabled={retiring}
            onClick={onConfirmRetire}
          >
            {retiring ? 'Retiring…' : 'Confirm retire'}
          </Button>
          <Button
            variant="outline"
            size="sm"
            disabled={retiring}
            onClick={onCancelRetire}
          >
            Cancel
          </Button>
        </div>
      </div>
    )
  }
  return (
    <>
      <div
        role="status"
        className="border-foreground/8 bg-background-card/30 text-foreground-alt viewer-inset-x flex shrink-0 items-center justify-between gap-2 border-b py-1.5 text-xs"
      >
        <span className="flex items-center gap-2">
          <LuShieldOff aria-hidden className="shrink-0" />
          This Device is revoked. Its access is removed and its history stays
          readable.
        </span>
      </div>
      {confirmPurge ? (
        <div className="border-foreground/8 bg-background-card/30 viewer-inset-x flex shrink-0 items-center justify-between gap-2 border-b py-2 text-xs">
          <span className="text-foreground-alt">
            Delete this revoked Device record from the Space?
          </span>
          <div className="flex items-center gap-2">
            <Button
              variant="destructive"
              size="sm"
              disabled={purging}
              onClick={onConfirmPurge}
            >
              {purging ? 'Purging…' : 'Confirm purge'}
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={purging}
              onClick={onCancelPurge}
            >
              Cancel
            </Button>
          </div>
        </div>
      ) : null}
    </>
  )
}

// DeviceFacts lists a device's facts as FactRows, for the side column and
// the Details popover. A missing value shows as a text placeholder.
function DeviceFacts({
  device,
  liveness,
  linkPath,
  platform,
}: {
  device: Device
  liveness?: DeviceAvailabilityState
  linkPath?: DeviceLinkPathClass
  platform: string
}) {
  const link = describeDeviceLinkPath(linkPath)
  return (
    <>
      <FactRow
        label="Liveness"
        value={formatLiveness(liveness)}
        kind="text"
        control={null}
      />
      {link ? (
        <FactRow label="Link" value={link.label} kind="text" control={null} />
      ) : null}
      <FactRow
        label="Setup"
        value={formatSetupState(device.setupState)}
        kind="text"
        control={null}
      />
      <FactRow
        label="Update"
        value={formatUpdateState(device.updateState)}
        kind="text"
        control={null}
      />
      {device.peerId ? (
        <FactRow label="Peer ID" value={device.peerId} />
      ) : (
        <FactRow label="Peer ID" value="Unknown" kind="text" control={null} />
      )}
      <FactRow
        label="Platform"
        value={platform || 'Unknown'}
        kind="text"
        control={null}
      />
      {device.daemonVersion ? (
        <FactRow label="Version" value={device.daemonVersion} kind="text" />
      ) : null}
      <FactRow
        label="Status"
        value={device.lastStatus?.message || 'No status reported'}
        kind="text"
        control={null}
      />
    </>
  )
}

function formatSetupState(state?: DeviceSetupState): string {
  switch (state) {
    case DeviceSetupState.WAITING_FOR_COMPLETION:
      return 'Waiting'
    case DeviceSetupState.COMPLETION_IMPORTED:
      return 'Imported'
    case DeviceSetupState.DEVICE_SESSION_READY:
      return 'Ready'
    case DeviceSetupState.FAILED:
      return 'Failed'
    case DeviceSetupState.REVOKED:
      return 'Revoked'
    default:
      return 'Unknown'
  }
}

function formatUpdateState(state?: DeviceUpdateState): string {
  switch (state) {
    case DeviceUpdateState.IDLE:
      return 'Idle'
    case DeviceUpdateState.READY:
      return 'Ready'
    case DeviceUpdateState.STAGING:
      return 'Staging'
    case DeviceUpdateState.APPLYING:
      return 'Applying'
    case DeviceUpdateState.UPDATED:
      return 'Updated'
    case DeviceUpdateState.FAILED:
      return 'Failed'
    default:
      return 'Unknown'
  }
}

function formatLiveness(state?: DeviceAvailabilityState): string {
  switch (state) {
    case DeviceAvailabilityState.ONLINE:
      return 'Online'
    case DeviceAvailabilityState.OFFLINE:
      return 'Offline'
    default:
      return 'Unknown'
  }
}

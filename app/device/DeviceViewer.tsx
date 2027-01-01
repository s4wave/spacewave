import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import {
  ViewerStatus,
  type ViewerStatusProps,
} from '@s4wave/web/object/ViewerStatus.js'
import { resourceStatus } from '@s4wave/web/object/viewer-status.js'
import { ViewerRailGlyph, ViewerSide } from '@s4wave/web/object/ViewerSide.js'
import { ObjectFlowgraphs } from '@s4wave/web/object/relations/ObjectFlowgraphs.js'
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
} from '@s4wave/sdk/device/device.pb.js'
import {
  DeviceCapabilityKindPaper,
  DeviceHandle,
} from '@s4wave/sdk/device/device.js'
import type { Session } from '@s4wave/sdk/session/session.js'

import { DevicePaper } from '../paper/DevicePaper.js'
import { DeviceCapabilityTable } from './DeviceCapabilityTable.js'
import { DeviceDrive } from './DeviceDrive.js'
import { isBrowsableCheckoutRoot } from './checkout-root.js'
import { isBrowsablePaper } from './paper-capability.js'
import { describeDeviceLinkPath } from './device-link-path.js'
import { formatDevicePlatform } from './device-platform.js'
import { buildCreateFrameOpData, getFrameAction } from './frame-action.js'
import {
  buildCreateTerminalOpData,
  findOpenableTerminalCapability,
  isOpenableTerminalCapability,
} from './terminal-action.js'
import { CreateTerminalOpTypeID } from '@s4wave/sdk/terminal/terminal_typeid.pb.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'

export function DeviceViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  // Open the Device through the current Space's typed resource grant.
  const deviceObjectKey = getObjectKey(objectInfo)
  const { navigateToObjects, spaceId, spaceWorld } =
    SpaceContainerContext.useContext()
  const session = useResourceValue(SessionContext.useContext()) as
    | Session
    | undefined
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
    session,
    spaceId,
    spaceWorld,
    deviceObjectKey,
    isRevoked,
  })

  // A browsed capability stays selected while its Device disconnects and
  // returns.
  const [browsed, setBrowsed] = useState<DeviceCapability | null>(null)
  const closeBrowsed = useCallback(() => setBrowsed(null), [])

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
      toast.error(failureMessage('Could not open the Terminal', err))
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
      const action = getFrameAction(capability)
      const name = capability.label || action?.label || 'viewer'
      toast.error(failureMessage(`Could not open ${name}`, err))
    }
  }

  // Open what an opened capability row serves. Other rows only become selected.
  const handleOpenCapability = (capability: DeviceCapability) => {
    if (isBrowsableCheckoutRoot(capability) || isBrowsablePaper(capability)) {
      setBrowsed(capability)
      return
    }
    if (isOpenableTerminalCapability(capability)) {
      void handleOpenTerminal()
      return
    }
    void handleOpenFrame(capability)
  }

  // List the device's facts in the side column and the Details popover.
  const platform = formatDevicePlatform(state?.platform)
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

  if (browsed?.kind === DeviceCapabilityKindPaper) {
    return (
      <DevicePaper
        handle={handle}
        device={stateResource}
        deviceObjectKey={deviceObjectKey}
        world={spaceWorld}
        onOpenObject={(key) => navigateToObjects([key])}
        back={closeBrowsed}
      />
    )
  }
  if (browsed) {
    return (
      <DeviceDrive
        handle={handle}
        device={stateResource}
        selection={browsed}
        back={closeBrowsed}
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
    <div className="bg-background-primary flex h-full w-full min-w-0 flex-col overflow-hidden">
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
          facts={
            <>
              {facts}
              <ObjectFlowgraphs
                world={worldState}
                objectKey={deviceObjectKey}
                onOpenObject={(route) => navigateToObjects([route])}
              />
            </>
          }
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
            onBrowse={setBrowsed}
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
            label: 'Remove',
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
  session,
  spaceId,
  spaceWorld,
  deviceObjectKey,
  isRevoked,
}: {
  session: Session | null | undefined
  spaceId: string
  spaceWorld: {
    deleteObject: (key: string) => Promise<unknown>
  }
  deviceObjectKey: string
  isRevoked: boolean
}) {
  const [confirmRetire, setConfirmRetire] = useState(false)
  const [retiring, setRetiring] = useState(false)
  const [confirmPurge, setConfirmPurge] = useState(false)
  const [purging, setPurging] = useState(false)

  const handleRetire = useCallback(async () => {
    if (retiring || isRevoked || !session) return
    setRetiring(true)
    try {
      await session.retireDevice({ resourceId: spaceId, deviceObjectKey })
      toast.success('Device retired')
      setConfirmRetire(false)
    } catch (err) {
      toast.error(failureMessage('Could not retire the Device', err))
    } finally {
      setRetiring(false)
    }
  }, [deviceObjectKey, isRevoked, retiring, session, spaceId])

  const handlePurge = useCallback(async () => {
    if (purging || !isRevoked) return
    setPurging(true)
    try {
      await spaceWorld.deleteObject(deviceObjectKey)
      toast.success('Retired Device removed')
      setConfirmPurge(false)
    } catch {
      toast.error('Could not remove the retired Device. Try again.')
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

// failureMessage names a failed press, then the error's own words when it
// carries any.
function failureMessage(failure: string, err: unknown): string {
  const reason = err instanceof Error ? err.message.trim() : ''
  return reason ? `${failure}: ${reason}` : `${failure}. Try again.`
}

// DeviceStatusErrorBanner shows the error the Device last reported, in its
// own words after a plain lead.
function DeviceStatusErrorBanner({ error }: { error?: string }) {
  if (!error) return null
  return (
    <ViewerNotice
      testId="device-status-error"
      role="alert"
      tone="alert"
      icon={<LuTriangleAlert />}
    >
      {`This Device reported a problem: ${error}`}
    </ViewerNotice>
  )
}

// DeviceLifecycleBanner asks before Retire, and once the Device is retired
// says so and asks before Remove deletes its record.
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
      <ViewerNotice
        testId="device-retire-confirm"
        tone="alert"
        icon={<LuShieldOff />}
        actions={
          <ConfirmPresses
            confirm={retiring ? 'Retiring…' : 'Confirm retire'}
            busy={retiring}
            onConfirm={onConfirmRetire}
            onCancel={onCancelRetire}
          />
        }
      >
        Retire this Device? It can no longer reach this Space. Its history stays
        readable. To use it here again, add it as a new Device.
      </ViewerNotice>
    )
  }
  return (
    <>
      <ViewerNotice
        testId="device-revoked-notice"
        role="status"
        icon={<LuShieldOff />}
      >
        This Device is retired. It can no longer reach this Space, and its
        history stays readable.
      </ViewerNotice>
      {confirmPurge ? (
        <ViewerNotice
          testId="device-remove-confirm"
          tone="alert"
          icon={<LuTrash2 />}
          actions={
            <ConfirmPresses
              confirm={purging ? 'Removing…' : 'Confirm remove'}
              busy={purging}
              onConfirm={onConfirmPurge}
              onCancel={onCancelPurge}
            />
          }
        >
          Remove this retired Device from the Space? This cannot be undone.
        </ViewerNotice>
      ) : null}
    </>
  )
}

// ConfirmPresses are a confirmation notice's destructive press and Cancel,
// both held while the change runs.
function ConfirmPresses({
  confirm,
  busy,
  onConfirm,
  onCancel,
}: {
  confirm: string
  busy: boolean
  onConfirm: () => void
  onCancel: () => void
}) {
  return (
    <>
      <Button
        variant="destructive"
        size="xs"
        disabled={busy}
        onClick={onConfirm}
      >
        {confirm}
      </Button>
      <Button variant="outline" size="xs" disabled={busy} onClick={onCancel}>
        Cancel
      </Button>
    </>
  )
}

// DeviceFacts lists a device's facts as FactRows, for the side column and
// the Details popover: plain states first, then the raw Peer ID to copy. A
// missing value shows as a text placeholder.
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
        label="Connection"
        value={formatLiveness(liveness)}
        kind="text"
        control={null}
      />
      {link ? (
        <FactRow
          label="Connected via"
          value={link.label}
          kind="text"
          control={null}
        />
      ) : null}
      <FactRow
        label="Setup"
        value={formatSetupState(device.setupState)}
        kind="text"
        control={null}
      />
      <FactRow
        label="Updates"
        value={formatUpdateState(device.updateState)}
        kind="text"
        control={null}
      />
      <FactRow
        label="Platform"
        value={platform || 'Not reported'}
        kind="text"
        control={null}
      />
      {device.daemonVersion ? (
        <FactRow label="Version" value={device.daemonVersion} kind="text" />
      ) : null}
      <FactRow
        label="Last report"
        value={device.lastStatus?.message || 'Nothing reported yet'}
        kind="text"
        control={null}
      />
      {device.peerId ? (
        <FactRow label="Peer ID" value={device.peerId} />
      ) : (
        <FactRow
          label="Peer ID"
          value="Not known yet"
          kind="text"
          control={null}
        />
      )}
    </>
  )
}

// formatSetupState names a Device's setup state in the owner's words.
function formatSetupState(state?: DeviceSetupState): string {
  switch (state) {
    case DeviceSetupState.WAITING_FOR_COMPLETION:
      return 'Waiting for approval'
    case DeviceSetupState.COMPLETION_IMPORTED:
      return 'Finishing setup'
    case DeviceSetupState.DEVICE_SESSION_READY:
      return 'Set up'
    case DeviceSetupState.FAILED:
      return 'Setup failed'
    case DeviceSetupState.REVOKED:
      return 'Retired'
    default:
      return 'Not reported'
  }
}

// formatUpdateState names a Device's update state in the owner's words.
function formatUpdateState(state?: DeviceUpdateState): string {
  switch (state) {
    case DeviceUpdateState.IDLE:
      return 'No update pending'
    case DeviceUpdateState.READY:
      return 'Update ready'
    case DeviceUpdateState.STAGING:
      return 'Preparing update'
    case DeviceUpdateState.APPLYING:
      return 'Installing update'
    case DeviceUpdateState.UPDATED:
      return 'Updated'
    case DeviceUpdateState.FAILED:
      return 'Update failed'
    default:
      return 'Not reported'
  }
}

// formatLiveness names whether this Session reaches the Device right now.
function formatLiveness(state?: DeviceAvailabilityState): string {
  switch (state) {
    case DeviceAvailabilityState.ONLINE:
      return 'Online'
    case DeviceAvailabilityState.OFFLINE:
      return 'Offline'
    default:
      return 'Not known yet'
  }
}

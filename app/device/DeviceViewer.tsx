import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { toast } from '@s4wave/web/ui/toaster.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import {
  resourceStatus,
  ViewerStatus,
  type ViewerStatusProps,
} from '@s4wave/web/object/ViewerStatus.js'
import { ViewerRailGlyph, ViewerSide } from '@s4wave/web/object/ViewerSide.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'
import { useCallback, useState } from 'react'
import {
  LuCamera,
  LuMonitor,
  LuServer,
  LuTerminal,
  LuTriangleAlert,
} from 'react-icons/lu'

import {
  type Device,
  type DeviceCapability,
  DeviceAvailabilityState,
  DeviceSetupState,
  DeviceUpdateState,
} from '@s4wave/sdk/device/device.pb.js'
import { DeviceHandle } from '@s4wave/sdk/device/device.js'

import { DeviceCapabilityTable } from './DeviceCapabilityTable.js'
import { DeviceDrive } from './DeviceDrive.js'
import { isBrowsableCheckoutRoot } from './checkout-root.js'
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
  const { navigateToObjects, spaceWorld } = SpaceContainerContext.useContext()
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
  const capabilities = state?.capabilities ?? []
  const terminalCapability = findOpenableTerminalCapability(state)
  const frameCapabilities = capabilities.flatMap((capability) => {
    const action = getFrameAction(capability)
    return action ? [{ capability, action }] : []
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

  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <ViewerBar
        icon={<LuServer />}
        title={state?.label || 'Device'}
        description={platform || undefined}
        details={facts ? { label: 'Device', facts, narrow: true } : undefined}
        actions={[
          ...(terminalCapability
            ? [
                {
                  id: 'terminal',
                  label: 'Open Terminal',
                  icon: <LuTerminal />,
                  onClick: () => void handleOpenTerminal(),
                },
              ]
            : []),
          ...frameCapabilities.map(({ capability, action }) => ({
            id: `${action.prefix}${capability.id}`,
            label: `Open ${capability.label || action.label}`,
            icon: action.label === 'Display' ? <LuMonitor /> : <LuCamera />,
            onClick: () => void handleOpenFrame(capability),
          })),
        ]}
      />
      {statusError ? (
        <div
          role="alert"
          className="border-foreground/8 text-destructive viewer-inset-x flex shrink-0 items-center gap-2 border-b py-1 text-xs [&_svg]:size-3.5"
        >
          <LuTriangleAlert aria-hidden className="shrink-0" />
          <span className="min-w-0">{statusError}</span>
        </div>
      ) : null}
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

// DeviceFacts lists a device's facts as FactRows, for the side column and
// the Details popover. A missing value shows as a text placeholder.
function DeviceFacts({
  device,
  liveness,
  platform,
}: {
  device: Device
  liveness?: DeviceAvailabilityState
  platform: string
}) {
  return (
    <>
      <FactRow
        label="Liveness"
        value={formatLiveness(liveness)}
        kind="text"
        control={null}
      />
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

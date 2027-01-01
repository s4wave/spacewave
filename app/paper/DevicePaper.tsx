import { useCallback, useMemo } from 'react'
import { LuWifiOff } from 'react-icons/lu'

import {
  type Resource,
  useResource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import {
  type DeviceHandle,
  type DevicePaperHandle,
} from '@s4wave/sdk/device/device.js'
import {
  type DeviceAvailability,
  DeviceAvailabilityState,
} from '@s4wave/sdk/device/device.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import {
  resourceStatus,
  type ViewerStatusProps,
} from '@s4wave/web/object/ViewerStatus.js'
import { toast } from '@s4wave/web/ui/toaster.js'

import { DevicePaperView, type FoundMachine } from './DevicePaperView.js'
import { buildAddMachineOp, type MachineKind } from './machine-action.js'
import type { PaperStatus } from './paper-path.js'

/** DevicePaperProps selects the Device and where its machines open. */
interface DevicePaperProps {
  handle: Resource<DeviceHandle>
  device: Resource<DeviceAvailability>
  deviceObjectKey: string
  world: IWorldState
  onOpenObject: (objectKey: string) => void
  back: () => void
}

/** DevicePaper finds the printers and scanners on a Device's network. */
export function DevicePaper({
  handle,
  device,
  deviceObjectKey,
  world,
  onOpenObject,
  back,
}: DevicePaperProps) {
  // Watch both kinds through one connection to the Device.
  const online = device.value?.state === DeviceAvailabilityState.ONLINE
  const paper = useResource(
    handle,
    async (h, signal, cleanup) =>
      h && online ? cleanup(await h.accessPaper(signal)) : null,
    [online],
  )
  const printers = useStreamingResource(
    paper,
    useCallback(
      (p: DevicePaperHandle, signal: AbortSignal) => p.watchPrinters(signal),
      [],
    ),
    [],
  )
  const scanners = useStreamingResource(
    paper,
    useCallback(
      (p: DevicePaperHandle, signal: AbortSignal) => p.watchScanners(signal),
      [],
    ),
    [],
  )

  // Add a machine with this Device's Connection, then show it.
  const open = useCallback(
    async ({ kind, identity }: FoundMachine) => {
      try {
        const op = await buildAddMachineOp(
          world,
          kind,
          identity,
          deviceObjectKey,
        )
        await world.applyWorldOp(op.typename, op.opData, '')
        onOpenObject(op.objectKey)
      } catch (err) {
        const message = err instanceof Error ? err.message : String(err)
        toast.error(`Could not open ${identity.name}: ${message}`)
      }
    },
    [world, deviceObjectKey, onOpenObject],
  )
  const foundPrinters = printers.value?.printers
  const foundScanners = scanners.value?.scanners
  const machines = useMemo(
    () => [
      ...listMachines('printer', foundPrinters),
      ...listMachines('scanner', foundScanners),
    ],
    [foundPrinters, foundScanners],
  )

  // A Device that is away returns on its own. A failure offers Retry.
  const reading = resourceStatus(
    'the printers and scanners',
    handle,
    device,
    paper,
    printers,
    scanners,
  )
  const away: ViewerStatusProps = {
    state: 'empty',
    message: 'Device offline. The search starts when it returns.',
    icon: <LuWifiOff />,
  }
  const status = device.value && !online ? away : reading
  return (
    <DevicePaperView
      device={device.value?.device?.label || 'Device'}
      status={status?.state === 'waiting' ? null : status}
      machines={machines}
      searching={!foundPrinters || !foundScanners}
      onOpen={(machine) => void open(machine)}
      back={back}
    />
  )
}

/** listMachines returns the machines of one kind that a Device reported. */
function listMachines(
  kind: MachineKind,
  found: PaperStatus[] = [],
): FoundMachine[] {
  return found.map((status) => ({
    kind,
    identity: status.identity ?? {},
    status,
  }))
}

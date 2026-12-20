import type { RegisterCleanup } from '@aptre/bldr-sdk/hooks/useResource.js'
import {
  findSelectableDeviceForgeWorker,
  findSelectableDeviceOSHost,
  DeviceHandle,
  buildOSServicesProtocolId,
  OSBuildServiceID,
  OSSourcesServiceID,
  OSWorkspaceAuthoringServiceID,
  isDeviceSelectable,
} from '@s4wave/sdk/device/device.js'
import {
  DeviceAvailabilityState,
  type DeviceAvailability,
} from '@s4wave/sdk/device/device.pb.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import type { Space } from '@s4wave/sdk/space/space.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

// The OS host is the one Linux Device that resolves an OS Config's drafts,
// reads its catalogs and sources and runs its builds. OSHost.tla models the
// picker; hostStatus and hostStatusLabel follow its Hint.

/** OSHostTransport is the part of a mounted resource an OS client binds. */
export type OSHostTransport = Pick<Space, 'client' | 'released'>

/**
 * OSHostConnection is a linked host's OS services: the local Space itself,
 * or a child resource of the chosen Device that forwards only the three OS
 * services. Disposing it releases the child.
 */
export type OSHostConnection = OSHostTransport & Disposable

/**
 * OSHostConnector opens the OS services of the Device at deviceKey in world.
 * It rejects with a reason a person can read when the host refuses.
 */
export type OSHostConnector = (
  world: IWorldState,
  deviceKey: string,
  signal: AbortSignal,
  spaceId: string,
  peerId: string,
  cleanup: RegisterCleanup,
) => Promise<OSHostConnection>

/** OSHostDevice is one Device of the Space as the host picker offers it. */
export interface OSHostDevice {
  key: string
  label: string
  peerId: string
  // local is whether this is the Device this client runs as, which needs no
  // access to reach.
  local: boolean
  // problem says why the Device cannot host now; empty when it can.
  problem: string
}

/**
 * osHostDevice reads one Device's availability as a host. It is the one
 * readiness check: a set up Device with a sandboxed Forge Worker that is
 * reachable. A null availability is a key that is not a readable Device.
 */
export function osHostDevice(
  key: string,
  availability: DeviceAvailability | null,
  localPeer: string,
  spaceId?: string,
): OSHostDevice {
  const device = availability?.device
  const label = device?.label?.trim() || key
  const peerId = device?.peerId ?? ''
  const local = !!localPeer && peerId === localPeer
  const problem = !device
    ? `${label} could not be read.`
    : !isDeviceSelectable(device)
      ? `${label} has not finished setting up.`
      : !findSelectableDeviceForgeWorker(device)
        ? `${label} offers no sandboxed Forge Worker.`
        : !local && availability?.state === DeviceAvailabilityState.OFFLINE
          ? `${label} is offline.`
          : !local && (!peerId || !findSelectableDeviceOSHost(device, spaceId))
            ? `${label} has no ready OS host for this Space.`
            : ''
  return { key, label, peerId, local, problem }
}

/** OSHostList is the read of the Space's Devices as hosts. */
export type OSHostList =
  | { state: 'reading' }
  | { state: 'failed'; message: string }
  | { state: 'loaded'; items: OSHostDevice[] }

/** OSHostLink is the editor's link to the chosen host. */
export type OSHostLink =
  | { state: 'idle' }
  | { state: 'connecting' }
  | { state: 'linked'; connection: OSHostTransport }
  | { state: 'refused'; message: string }

/** OSHostStatus is what the picker says about the chosen host. */
export type OSHostStatus =
  | { kind: 'reading' }
  | { kind: 'unreadable'; message: string }
  | { kind: 'none' }
  | { kind: 'unchosen' }
  | { kind: 'removed'; key: string }
  | { kind: 'unavailable'; host: OSHostDevice }
  | { kind: 'connecting'; host: OSHostDevice }
  | { kind: 'refused'; host: OSHostDevice; message: string }
  | { kind: 'ready'; host: OSHostDevice; connection: OSHostTransport }

/**
 * hostStatus derives the picker's status from the Device list, the
 * remembered choice and the link. A chosen host that is gone or unready
 * stays chosen; nothing falls back to another Device.
 */
export function hostStatus(
  list: OSHostList,
  chosen: string,
  link: OSHostLink,
): OSHostStatus {
  if (list.state === 'reading') return { kind: 'reading' }
  if (list.state === 'failed')
    return { kind: 'unreadable', message: list.message }
  if (!chosen)
    return list.items.some((d) => !d.problem)
      ? { kind: 'unchosen' }
      : { kind: 'none' }
  const host = list.items.find((d) => d.key === chosen)
  if (!host) return { kind: 'removed', key: chosen }
  if (host.problem) return { kind: 'unavailable', host }
  if (link.state === 'linked')
    return { kind: 'ready', host, connection: link.connection }
  if (link.state === 'refused')
    return { kind: 'refused', host, message: link.message }
  return { kind: 'connecting', host }
}

/** hostStatusLabel names a status, as OSHost.tla's Hint. */
export function hostStatusLabel(s: OSHostStatus): string {
  return statusLabels[s.kind]
}

const statusLabels: Record<OSHostStatus['kind'], string> = {
  reading: 'Reading Devices',
  unreadable: 'Could not read Devices',
  none: 'No OS host',
  unchosen: 'Choose a host',
  removed: 'Host removed',
  unavailable: 'Host unavailable',
  connecting: 'Connecting',
  refused: 'Host refused',
  ready: 'Connected',
}

/**
 * OSHostScope is where a status shows: the editor, which chooses a host
 * for its drafts, sources and builds, or a run, which stays on its host.
 */
export type OSHostScope = 'editor' | 'run'

/** hostStatusDetail states a status as a sentence beside its label. */
export function hostStatusDetail(
  s: OSHostStatus,
  scope: OSHostScope = 'editor',
): string {
  if (scope === 'run') return runHostDetail(s)
  switch (s.kind) {
    case 'reading':
      return "Reading this Space's Devices."
    case 'unreadable':
      return `Could not read this Space's Devices: ${s.message}`
    case 'none':
      return 'No Device in this Space can host OS work. Add a Linux Device with a sandboxed Forge Worker.'
    case 'unchosen':
      return 'Choose the Device that resolves drafts, reads sources and runs builds for this OS Config.'
    case 'removed':
      return 'The chosen host left this Space. Choose another host.'
    case 'unavailable':
      return `${s.host.problem} Choose another host or wait for it to return.`
    case 'connecting':
      return `Connecting to ${s.host.label}.`
    case 'refused':
      return `${s.host.label} refused: ${s.message}`
    case 'ready':
      return s.host.local
        ? `Drafts, sources and builds run on ${s.host.label}, this Device.`
        : `Drafts, sources and builds run on ${s.host.label}.`
  }
}

// runHostDetail states a run's host, which the run never leaves.
function runHostDetail(s: OSHostStatus): string {
  switch (s.kind) {
    case 'removed':
      return "This run's host left this Space; its progress cannot be read."
    case 'unavailable':
      return `${s.host.problem} The run stays on it; its progress returns when it does.`
    case 'ready':
      return s.host.local
        ? `This run is on ${s.host.label}, this Device.`
        : `This run is on ${s.host.label}.`
    default:
      return hostStatusDetail(s)
  }
}

/** hostRetry is whether Retry shows: a refused link or a failed list. */
export function hostRetry(s: OSHostStatus): boolean {
  return s.kind === 'refused' || s.kind === 'unreadable'
}

/** connectOSHost binds the child to the chosen Space and authenticated peer.
 * Keep its parent alive until the child is released, including on a late abort.
 */
export const connectOSHost: OSHostConnector = async (
  world,
  key,
  signal,
  spaceId,
  peerId,
  cleanup,
) => {
  if (!spaceId || !peerId) throw new Error('Missing OS host identity')
  const access = await world.accessTypedObject(key, signal)
  if (!access.resourceId) throw new Error('Could not open the selected Device')
  const device = cleanup(
    new DeviceHandle(world.getResourceRef().createRef(access.resourceId)),
  )
  if (access.typeId !== DeviceTypeID)
    throw new Error('The selected object is not a Device')
  signal.throwIfAborted()
  const { handle, response } = await device.accessOSServices(
    { expectedSpaceId: spaceId },
    signal,
  )
  try {
    signal.throwIfAborted()
    const required = [
      OSBuildServiceID,
      OSSourcesServiceID,
      OSWorkspaceAuthoringServiceID,
    ]
    if (
      response.spaceId !== spaceId ||
      response.peerId !== peerId ||
      response.protocolId !== buildOSServicesProtocolId(spaceId) ||
      !required.every((id) => response.services?.includes(id))
    )
      throw new Error(
        'The OS host did not match the selected Space, Device or services',
      )
    return handle
  } catch (err) {
    handle.release()
    throw err
  }
}

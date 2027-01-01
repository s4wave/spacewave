import type { ClientResourceRef } from '@aptre/bldr-sdk/resource/client.js'
import { Resource } from '@aptre/bldr-sdk/resource/resource.js'
import type { WatchPrintersResponse } from '../../paper/printer/printer.pb.js'
import { PrinterServiceClient } from '../../paper/printer/printer_srpc.pb.js'
import type { WatchScannersResponse } from '../../paper/scanner/scanner.pb.js'
import { ScannerServiceClient } from '../../paper/scanner/scanner_srpc.pb.js'
import { DeviceResourceServiceClient } from './device_srpc.pb.js'
import {
  DeviceCapabilityState,
  DeviceCheckoutRootAccess,
  DeviceCapabilityGrantState,
  DeviceCapabilityLocalState,
  DeviceSetupState,
  type Device,
  type DeviceAvailability,
  type AccessCheckoutRootRequest,
  type AccessCheckoutRootResponse,
  type AccessOSServicesRequest,
  type AccessOSServicesResponse,
  type DeviceCapability,
  type DeviceCheckoutRootCapability,
  type WatchDeviceStateResponse,
} from './device.pb.js'
import { FSHandle } from '../unixfs/handle.js'

export const DeviceCapabilityKindFilesystem = 'filesystem'
export const DeviceCapabilityKindForgeWorker = 'forge-worker'
export const DeviceCapabilityKindRemoteShell = 'remote-shell'
export const DeviceCapabilityKindSshClient = 'ssh-client'
export const DeviceCapabilityKindCamera = 'camera'

/** DeviceCapabilityKindDisplay identifies a display track with input. */
export const DeviceCapabilityKindDisplay = 'display'

/** DeviceCapabilityKindPaper identifies the printers and scanners a Device can reach. */
export const DeviceCapabilityKindPaper = 'paper'
/** DeviceCapabilityKindOSHost identifies a Space-scoped Linux OS services host. */
export const DeviceCapabilityKindOSHost = 'os-host'

/** OSServicesProtocolPrefix is the Bifrost protocol prefix for remote OS RPCs. */
const OSServicesProtocolPrefix = 'spacewave/os-services/1/'

/** OSWorkspaceAuthoringServiceID is the StarPC service ID for WorkspaceAuthoringService. */
export const OSWorkspaceAuthoringServiceID =
  'os.workspace.WorkspaceAuthoringService'

/** OSSourcesServiceID is the StarPC service ID for OSSourcesService. */
export const OSSourcesServiceID = 'os.sources.service.OSSourcesService'

/** OSBuildServiceID is the StarPC service ID for OSBuildService. */
export const OSBuildServiceID = 'os.build.service.OSBuildService'

/** buildOSServicesProtocolId returns the Bifrost protocol ID for a Space's OS services. */
export function buildOSServicesProtocolId(spaceId: string): string {
  const clean = spaceId.trim()
  if (!clean || /[/\\\s]/.test(clean)) {
    return ''
  }
  return OSServicesProtocolPrefix + clean
}

// isDeviceSelectable reports whether a Device can be presented as a target by
// Forge or a workflow builder.
export function isDeviceSelectable(device: Device | null | undefined): boolean {
  return (
    (device?.peerId ?? '').trim() !== '' &&
    (device?.label ?? '').trim() !== '' &&
    device?.setupState === DeviceSetupState.DEVICE_SESSION_READY
  )
}

export function findDeviceCapabilityByKind(
  device: Device | null | undefined,
  kind: string,
): DeviceCapability | undefined {
  return (device?.capabilities ?? []).find(
    (capability) => (capability.kind ?? '').trim() === kind,
  )
}

export function isDeviceCapabilitySelectable(
  capability: DeviceCapability | null | undefined,
): boolean {
  return (
    capability?.state === DeviceCapabilityState.AVAILABLE ||
    capability?.state === DeviceCapabilityState.ACTIVE
  )
}

export function isDeviceCapabilityPolicyWriteAllowed(
  capability: DeviceCapability | null | undefined,
): boolean {
  return (
    capability?.policy?.localState === DeviceCapabilityLocalState.ENABLED &&
    capability?.policy?.grantState === DeviceCapabilityGrantState.ALLOWED
  )
}

export function hasSelectableDeviceCapabilityKind(
  device: Device | null | undefined,
  kind: string,
): boolean {
  return (device?.capabilities ?? []).some(
    (capability) =>
      (capability.kind ?? '').trim() === kind &&
      isDeviceCapabilitySelectable(capability),
  )
}

export function findSelectableDeviceCheckoutRoot(
  device: Device | null | undefined,
  name?: string,
): DeviceCapability | undefined {
  const selector = name?.trim() ?? ''
  return (device?.capabilities ?? []).find((capability) => {
    const checkoutRoot = capability.checkoutRoot
    if (!checkoutRoot) return false
    if ((capability.kind ?? '').trim() !== DeviceCapabilityKindFilesystem) {
      return false
    }
    if (!isDeviceCapabilitySelectable(capability)) return false
    return !selector || (checkoutRoot.name ?? '').trim() === selector
  })
}

export function deviceCheckoutRootCanRead(
  checkoutRoot: DeviceCheckoutRootCapability | null | undefined,
): boolean {
  return (
    !!checkoutRoot?.readAvailable &&
    (checkoutRoot.access === DeviceCheckoutRootAccess.READ_ONLY ||
      checkoutRoot.access === DeviceCheckoutRootAccess.READ_WRITE)
  )
}

export function deviceCheckoutRootCanWrite(
  checkoutRoot: DeviceCheckoutRootCapability | null | undefined,
): boolean {
  return (
    checkoutRoot?.access === DeviceCheckoutRootAccess.READ_WRITE &&
    !!checkoutRoot.readAvailable &&
    !!checkoutRoot.writeAvailable
  )
}

export function deviceCapabilityCanWriteCheckoutRoot(
  capability: DeviceCapability | null | undefined,
): boolean {
  return (
    deviceCheckoutRootCanWrite(capability?.checkoutRoot) &&
    isDeviceCapabilityPolicyWriteAllowed(capability)
  )
}

/**
 * hasCheckoutRootLink reports whether the root references a Device protocol or
 * a World object.
 */
function hasCheckoutRootLink(
  capability: DeviceCapability | undefined,
): boolean {
  const link = capability?.link
  return (
    !!link?.protocolId?.trim() ||
    (!!link?.objectKey?.trim() && !!link?.typeId?.trim())
  )
}

/** findReadableDeviceCheckoutRoot returns a selectable root linked to a filesystem. */
export function findReadableDeviceCheckoutRoot(
  device: Device | null | undefined,
  name?: string,
): DeviceCapability | undefined {
  const capability = findSelectableDeviceCheckoutRoot(device, name)
  if (
    deviceCheckoutRootCanRead(capability?.checkoutRoot) &&
    hasCheckoutRootLink(capability)
  )
    return capability
}

/** findWritableDeviceCheckoutRoot returns a selectable root whose policy allows writes. */
export function findWritableDeviceCheckoutRoot(
  device: Device | null | undefined,
  name?: string,
): DeviceCapability | undefined {
  const capability = findSelectableDeviceCheckoutRoot(device, name)
  if (
    deviceCapabilityCanWriteCheckoutRoot(capability) &&
    hasCheckoutRootLink(capability)
  )
    return capability
}

export function findSelectableDeviceForgeWorker(
  device: Device | null | undefined,
): DeviceCapability | undefined {
  return (device?.capabilities ?? []).find((capability) => {
    if ((capability.kind ?? '').trim() !== DeviceCapabilityKindForgeWorker) {
      return false
    }
    if (!isDeviceCapabilitySelectable(capability)) return false
    const objectKey = capability.link?.objectKey?.trim() ?? ''
    const typeId = capability.link?.typeId?.trim() ?? ''
    return !!objectKey && !!typeId
  })
}

/** isDeviceOSHostCapabilitySelectable reports whether a capability is a ready os-host for spaceId. */
export function isDeviceOSHostCapabilitySelectable(
  capability: DeviceCapability | null | undefined,
  spaceId?: string,
): boolean {
  if ((capability?.kind ?? '').trim() !== DeviceCapabilityKindOSHost) {
    return false
  }
  if (!isDeviceCapabilitySelectable(capability)) return false
  if (
    capability?.policy?.localState === DeviceCapabilityLocalState.DISABLED ||
    capability?.policy?.grantState === DeviceCapabilityGrantState.BLOCKED
  ) {
    return false
  }
  const osHost = capability?.osHost
  if (
    !osHost ||
    !(osHost.bwrapAvailable ?? false) ||
    !(osHost.authoringReady ?? false) ||
    !(osHost.sourcesReady ?? false) ||
    !(osHost.buildReady ?? false)
  ) {
    return false
  }
  const capSpaceId = (osHost.spaceId ?? '').trim()
  if (!capSpaceId) return false
  const wantSpaceId = (spaceId ?? '').trim()
  if (wantSpaceId && capSpaceId !== wantSpaceId) return false
  const wantProto = buildOSServicesProtocolId(capSpaceId)
  if (!wantProto) return false
  return (capability?.link?.protocolId ?? '').trim() === wantProto
}

/** findSelectableDeviceOSHost returns the first selectable os-host capability for spaceId. */
export function findSelectableDeviceOSHost(
  device: Device | null | undefined,
  spaceId?: string,
): DeviceCapability | undefined {
  if (!isDeviceSelectable(device) || device?.revokedAt) {
    return undefined
  }
  return (device?.capabilities ?? []).find((capability) =>
    isDeviceOSHostCapabilitySelectable(capability, spaceId),
  )
}

/** hasSelectableDeviceOSHost reports whether device advertises a ready os-host for spaceId. */
export function hasSelectableDeviceOSHost(
  device: Device | null | undefined,
  spaceId?: string,
): boolean {
  return !!findSelectableDeviceOSHost(device, spaceId)
}

/**
 * findSelectableDevicePaper returns the capability by which a Device serves its
 * printers and scanners.
 */
export function findSelectableDevicePaper(
  device: Device | null | undefined,
): DeviceCapability | undefined {
  if (!isDeviceSelectable(device) || device?.revokedAt) return undefined
  return device?.capabilities?.find(
    (capability) =>
      capability.kind === DeviceCapabilityKindPaper &&
      isDeviceCapabilitySelectable(capability),
  )
}

/** DevicePaperHandle finds the printers and scanners one Device reaches. */
export class DevicePaperHandle extends Resource {
  private printers: PrinterServiceClient
  private scanners: ScannerServiceClient

  constructor(resourceRef: ClientResourceRef) {
    super(resourceRef)
    this.printers = new PrinterServiceClient(resourceRef.client)
    this.scanners = new ScannerServiceClient(resourceRef.client)
  }

  /** watchPrinters streams the Device's printers, whole on each change. */
  public watchPrinters(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchPrintersResponse> {
    return this.printers.WatchPrinters({}, abortSignal)
  }

  /** watchScanners streams the Device's scanners, whole on each change. */
  public watchScanners(
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchScannersResponse> {
    return this.scanners.WatchScanners({}, abortSignal)
  }
}

/** AccessOSServicesOptions configures Space-scoped remote OS service attachment. */
export interface AccessOSServicesOptions {
  expectedSpaceId?: string
  abortSignal?: AbortSignal
}

/** DeviceOSServicesHandle owns the child resource forwarding the three OS services to one Device. */
export class DeviceOSServicesHandle extends Resource {
  public readonly response: AccessOSServicesResponse

  constructor(
    resourceRef: ClientResourceRef,
    response: AccessOSServicesResponse,
  ) {
    super(resourceRef)
    this.response = response
  }

  /** client returns the StarPC client forwarding only the three OS services. */
  public get client() {
    return this.resourceRef.client
  }
}

/** AccessCheckoutRootOptions selects the root and the requested access mode. */
export interface AccessCheckoutRootOptions {
  name?: string
  write?: boolean
  abortSignal?: AbortSignal
}

// IDeviceHandle contains the DeviceHandle interface.
export interface IDeviceHandle {
  /** watchDeviceAvailability streams durable Device and live transport changes. */
  watchDeviceAvailability(
    abortSignal?: AbortSignal,
  ): AsyncIterable<DeviceAvailability>

  // watchDeviceState streams Device state changes.
  watchDeviceState(abortSignal?: AbortSignal): AsyncIterable<Device | undefined>

  // accessCheckoutRoot opens a selected checkout root as a filesystem handle.
  accessCheckoutRoot(
    nameOrOptions?: string | AccessCheckoutRootOptions,
    abortSignal?: AbortSignal,
  ): Promise<{ handle: FSHandle; response: AccessCheckoutRootResponse }>

  // accessOSServices opens a Space-scoped proxy resource for the three OS services on this Device.
  accessOSServices(
    options?: AccessOSServicesOptions,
    abortSignal?: AbortSignal,
  ): Promise<{
    handle: DeviceOSServicesHandle
    response: AccessOSServicesResponse
  }>

  /** accessPaper opens the printers and scanners the Device reaches. */
  accessPaper(abortSignal?: AbortSignal): Promise<DevicePaperHandle>

  // release releases the resource.
  release(): void

  // Symbol.dispose supports the 'using' statement.
  [Symbol.dispose](): void
}

// DeviceHandle represents a handle to a Device resource.
export class DeviceHandle extends Resource implements IDeviceHandle {
  private service: DeviceResourceServiceClient

  constructor(resourceRef: ClientResourceRef) {
    super(resourceRef)
    this.service = new DeviceResourceServiceClient(resourceRef.client)
  }

  /** watchDeviceAvailability observes reachability without durable status writes. */
  public watchDeviceAvailability(
    abortSignal?: AbortSignal,
  ): AsyncIterable<DeviceAvailability> {
    return this.service.WatchDeviceAvailability({}, abortSignal)
  }

  // watchDeviceState streams Device state changes.
  public async *watchDeviceState(
    abortSignal?: AbortSignal,
  ): AsyncIterable<Device | undefined> {
    const stream = this.service.WatchDeviceState({}, abortSignal)
    for await (const resp of stream as AsyncIterable<WatchDeviceStateResponse>) {
      yield resp.state
    }
  }

  // accessCheckoutRoot opens a selected checkout root as a filesystem handle.
  public async accessCheckoutRoot(
    nameOrOptions?: string | AccessCheckoutRootOptions,
    abortSignal?: AbortSignal,
  ): Promise<{ handle: FSHandle; response: AccessCheckoutRootResponse }> {
    const request: AccessCheckoutRootRequest =
      typeof nameOrOptions === 'object'
        ? {
            name: nameOrOptions.name ?? '',
            write: nameOrOptions.write ?? false,
          }
        : { name: nameOrOptions ?? '' }
    const signal =
      typeof nameOrOptions === 'object'
        ? nameOrOptions.abortSignal
        : abortSignal
    const response = await this.service.AccessCheckoutRoot(request, signal)
    return {
      handle: this.resourceRef.createResource(
        response.resourceId ?? 0,
        FSHandle,
        { path: '' },
      ),
      response,
    }
  }

  /** accessPaper opens the printers and scanners the Device reaches. */
  public async accessPaper(
    abortSignal?: AbortSignal,
  ): Promise<DevicePaperHandle> {
    const { resourceId } = await this.service.AccessPaper({}, abortSignal)
    if (!resourceId) throw new Error('Device returned no resource')
    return new DevicePaperHandle(this.resourceRef.createRef(resourceId))
  }

  // accessOSServices opens a Space-scoped proxy resource for the three OS services on this Device.
  public async accessOSServices(
    options?: AccessOSServicesOptions,
    abortSignal?: AbortSignal,
  ): Promise<{
    handle: DeviceOSServicesHandle
    response: AccessOSServicesResponse
  }> {
    const request: AccessOSServicesRequest = {
      expectedSpaceId: options?.expectedSpaceId ?? '',
    }
    const signal = options?.abortSignal ?? abortSignal
    const response = await this.service.AccessOSServices(request, signal)
    if (!response.resourceId) throw new Error('OS host returned no resource')
    const ref = this.resourceRef.createRef(response.resourceId ?? 0)
    return {
      handle: new DeviceOSServicesHandle(ref, response),
      response,
    }
  }
}

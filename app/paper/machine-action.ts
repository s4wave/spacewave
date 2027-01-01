import type { Identity } from '@go/github.com/s4wave/spacewave/paper/paper.pb.js'
import {
  CreatePrinterOpTypeID,
  CreateScannerOpTypeID,
  machineKey,
} from '@s4wave/sdk/paper/paper.js'
import { CreatePrinterOp, CreateScannerOp } from '@s4wave/sdk/paper/paper.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import { buildObjectKey } from '../space/create-op-builders.js'

/** machineKinds are the objects a found machine becomes. */
export const machineKinds = {
  printer: {
    name: 'Printer',
    typename: CreatePrinterOpTypeID,
    codec: CreatePrinterOp,
  },
  scanner: {
    name: 'Scanner',
    typename: CreateScannerOpTypeID,
    codec: CreateScannerOp,
  },
}

/** MachineKind selects a printer or a scanner. */
export type MachineKind = keyof typeof machineKinds

/**
 * buildAddMachineOp returns the operation that adds a machine with the
 * Connection of the Device that found it. A machine with a UUID has one key in
 * the Space, where adding it again only connects the Device.
 */
export async function buildAddMachineOp(
  world: IWorldState,
  kind: MachineKind,
  identity: Identity,
  deviceObjectKey: string,
) {
  // Use the UUID as the key, or a free key without one.
  const { typename, codec, name: fallback } = machineKinds[kind]
  const name = identity.name || identity.makeAndModel || fallback
  const objectKey = identity.uuid
    ? machineKey(kind, identity.uuid)
    : await buildObjectKey(world, `${kind}/`, name)

  // Encode the operation.
  const opData = codec.toBinary({
    objectKey,
    name,
    uuid: identity.uuid,
    deviceObjectKey,
    equipmentId: identity.id,
    timestamp: new Date(),
  })
  return { typename, objectKey, opData }
}

import {
  CanvasInitOp,
  InitObjectLayoutOp,
  InitUnixFSOp,
} from '@s4wave/core/space/world/ops/ops.pb.js'
import { CreateChatChannelOp } from '@s4wave/sdk/chat/chat.pb.js'
import { CreateComputersDashboardOp } from '@s4wave/sdk/device/device.pb.js'
import { CreateFlowgraphOp } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import { CreateForgeDashboardOp } from '@s4wave/core/forge/dashboard/dashboard.pb.js'
import { ClusterCreateOp } from '@go/github.com/s4wave/spacewave/forge/cluster/cluster.pb.js'
import { ForgeJobCreateOp } from '@s4wave/core/forge/job/job.pb.js'
import { ForgeTaskCreateOp } from '@s4wave/core/forge/task/task.pb.js'
import { CreateGitRepoWizardOp } from '@s4wave/core/git/git.pb.js'
import { CreateTimelineOp } from '@s4wave/sdk/timeline/timeline.pb.js'
import { CreateTimelineOpTypeID } from '@s4wave/sdk/timeline/timeline_typeid.pb.js'
import { CreateObjectOpArgs } from '@s4wave/sdk/world/wizard/wizard.pb.js'
import type { PeerKeyBundle } from '@s4wave/net/peer/peer.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import {
  CanvasInitOpTypeID,
  InitObjectLayoutOpTypeID,
  InitUnixFSOpTypeID,
} from '@s4wave/core/space/world/ops/ops_typeid.pb.js'
import { CreateChatChannelOpTypeID } from '@s4wave/sdk/chat/chat_typeid.pb.js'
import { CreateComputersDashboardOpTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import { CreateFlowgraphOpTypeID } from '@s4wave/sdk/flowgraph/flowgraph_typeid.pb.js'
import { CreateForgeDashboardOpTypeID } from '@s4wave/core/forge/dashboard/dashboard_typeid.pb.js'

type BuildCreateOpFn = (
  objectKey: string,
  name: string,
  configData?: Uint8Array,
  sessionKeyBundle?: PeerKeyBundle,
) => Uint8Array

// createOpBuilders encodes the built-in create operations, whose messages
// predate CreateObjectOpArgs. Any other create operation, such as a plugin's,
// receives CreateObjectOpArgs.
const createOpBuilders = new Map<string, BuildCreateOpFn>([
  [
    CanvasInitOpTypeID,
    (objectKey) => CanvasInitOp.toBinary({ objectKey, timestamp: new Date() }),
  ],
  [
    InitObjectLayoutOpTypeID,
    (objectKey) =>
      InitObjectLayoutOp.toBinary({ objectKey, timestamp: new Date() }),
  ],
  [
    InitUnixFSOpTypeID,
    (objectKey) => InitUnixFSOp.toBinary({ objectKey, timestamp: new Date() }),
  ],
  [
    CreateChatChannelOpTypeID,
    (objectKey, name) =>
      CreateChatChannelOp.toBinary({
        objectKey,
        name,
        topic: '',
        timestamp: new Date(),
      }),
  ],
  [
    CreateForgeDashboardOpTypeID,
    (objectKey, name) =>
      CreateForgeDashboardOp.toBinary({
        objectKey,
        name,
        timestamp: new Date(),
      }),
  ],
  [
    CreateComputersDashboardOpTypeID,
    (objectKey, name) =>
      CreateComputersDashboardOp.toBinary({
        objectKey,
        name,
        timestamp: new Date(),
      }),
  ],
  [
    CreateFlowgraphOpTypeID,
    (objectKey, name) =>
      CreateFlowgraphOp.toBinary({
        objectKey,
        name,
      }),
  ],
  [
    'forge/cluster/create',
    // The sender, which is the session, runs the new Cluster. A peer ID that
    // hashes the session's keys needs the bundle to name them.
    (objectKey, name, _configData, sessionKeyBundle) =>
      ClusterCreateOp.toBinary({
        clusterKey: objectKey,
        name,
        peerId: '',
        keyBundle: sessionKeyBundle,
      }),
  ],
  [
    'spacewave/forge/job/create',
    (objectKey, name, configData) => {
      if (configData?.length) {
        const config = ForgeJobCreateOp.fromBinary(configData)
        return ForgeJobCreateOp.toBinary({
          ...config,
          jobKey: objectKey,
          timestamp: new Date(),
        })
      }
      return ForgeJobCreateOp.toBinary({
        jobKey: objectKey,
        clusterKey: '',
        taskDefs: [{ name }],
        timestamp: new Date(),
      })
    },
  ],
  [
    'spacewave/forge/task/create',
    (objectKey, name, configData) => {
      if (configData?.length) {
        const config = ForgeTaskCreateOp.fromBinary(configData)
        return ForgeTaskCreateOp.toBinary({
          ...config,
          taskKey: objectKey,
          name,
          timestamp: new Date(),
        })
      }
      return ForgeTaskCreateOp.toBinary({
        taskKey: objectKey,
        name,
        jobKey: '',
        timestamp: new Date(),
      })
    },
  ],
  [
    'spacewave/git/repo/create',
    (objectKey, name, configData) => {
      if (configData?.length) {
        const config = CreateGitRepoWizardOp.fromBinary(configData)
        return CreateGitRepoWizardOp.toBinary({
          ...config,
          objectKey,
          name,
          timestamp: new Date(),
        })
      }
      return CreateGitRepoWizardOp.toBinary({
        objectKey,
        name,
        timestamp: new Date(),
      })
    },
  ],
  [
    CreateTimelineOpTypeID,
    // A new Timeline counts 30 frames per second until its author sets the
    // show's timebase. Its field 3 is that timebase, so CreateObjectOpArgs
    // cannot stand in for it.
    (objectKey, name) =>
      CreateTimelineOp.toBinary({
        objectKey,
        name,
        timebase: { fpsNum: 30, fpsDen: 1 },
        timestamp: new Date(),
      }),
  ],
])

// buildCreateOpData encodes the createOpId operation that creates objectKey
// named name. A built-in operation uses its own message; any other receives
// CreateObjectOpArgs carrying the wizard's configData. sessionKeyBundle is the
// bundle that the sending session reports, if it has one.
export function buildCreateOpData(
  createOpId: string,
  objectKey: string,
  name: string,
  configData?: Uint8Array,
  sessionKeyBundle?: PeerKeyBundle,
): Uint8Array {
  const build = createOpBuilders.get(createOpId)
  if (build) return build(objectKey, name, configData, sessionKeyBundle)
  return CreateObjectOpArgs.toBinary({
    objectKey,
    name,
    timestamp: new Date(),
    configData,
  })
}

// The key builders read the taken keys under their candidate prefix from the
// World when an object is created, so naming never needs the whole listing.

// buildObjectKey returns the first free numbered key for name.
export async function buildObjectKey(
  world: IWorldState,
  prefix: string,
  name: string,
  signal?: AbortSignal,
): Promise<string> {
  const base = slugObjectKeySegment(name) || buildObjectKeyBase(prefix)
  const taken = await listObjectKeys(world, `${base}-`, signal)
  return firstFreeKey(taken, (n) => `${base}-${n}`, 1)
}

// buildRequestedObjectKey returns the key a person asked for by name, numbered
// only when it is taken.
export async function buildRequestedObjectKey(
  world: IWorldState,
  prefix: string,
  name: string,
  signal?: AbortSignal,
): Promise<string> {
  const base = slugObjectKeySegment(name) || buildObjectKeyBase(prefix)
  const taken = await listObjectKeys(world, base, signal)
  if (!taken.has(base)) return base
  return firstFreeKey(taken, (n) => `${base}-${n}`, 2)
}

// buildWizardObjectKey returns the first free numbered wizard key for name.
export async function buildWizardObjectKey(
  world: IWorldState,
  name: string,
  signal?: AbortSignal,
): Promise<string> {
  const prefix = wizardObjectKey(name, 0).slice(0, -1)
  const taken = await listObjectKeys(world, prefix, signal)
  return firstFreeKey(taken, (n) => wizardObjectKey(name, n), 1)
}

// wizardObjectKey returns the nth numbered wizard key for name. A caller
// whose name is already unique, such as a timestamped quickstart, uses the
// first key without reading the World.
export function wizardObjectKey(name: string, n = 1): string {
  return `wizard/${slugObjectKeySegment(name) || 'wizard'}-${n}`
}

// listObjectKeys returns every key under prefix, one listing page at a time.
async function listObjectKeys(
  world: IWorldState,
  prefix: string,
  signal?: AbortSignal,
): Promise<Set<string>> {
  const keys = new Set<string>()
  let startAfter = ''
  for (;;) {
    const page = await world.listObjects(
      { prefix, startAfter, limit: 1000 },
      signal,
    )
    for (const object of page.objects ?? []) {
      if (object.objectKey) keys.add(object.objectKey)
    }
    const last = page.objects?.at(-1)?.objectKey
    if (!page.more || !last) return keys
    startAfter = last
  }
}

// firstFreeKey returns the first candidate from first upward that is not taken.
function firstFreeKey(
  taken: Set<string>,
  candidate: (n: number) => string,
  first: number,
): string {
  let n = first
  while (taken.has(candidate(n))) n++
  return candidate(n)
}

function buildObjectKeyBase(prefix: string): string {
  const segments = prefix.split('/').filter(Boolean)
  const prefixBase = segments[segments.length - 1]
  return slugObjectKeySegment(prefixBase || 'object')
}

// slugObjectKeySegment reduces value to lowercase letters, digits and single
// dashes for use in an object key.
export function slugObjectKeySegment(value: string): string {
  return value
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
}

import { Client as SRPCClient } from 'starpc'
import type { BackendAPI } from '@aptre/bldr-sdk'
import {
  Client as ResourcesClient,
  ResourceServiceClient,
  type ClientResourceRef,
} from '@aptre/bldr-sdk/resource/index.js'
import {
  V86RuntimeStatus,
  type ReportV86RuntimeStatusResponse,
} from '@s4wave/sdk/vm/v86.pb.js'
import {
  V86RuntimeStatusServiceClient,
  V86RuntimeStatusServiceServiceName,
} from '@s4wave/sdk/vm/v86_srpc.pb.js'
import { V86fsServiceServiceName } from '@go/github.com/s4wave/spacewave/db/unixfs/v86fs/v86fs_srpc.pb.js'
import {
  startBrowserV86Runtime,
  type BrowserV86Runtime,
} from './browser-runner.js'
import { createV86fsSrpcAdapter, type V86fsAdapter } from './v86fs-bridge.js'

const V86_RUNTIME_V86FS_SERVICE_PREFIX = 'vm/v86-runtime/v86fs/'
const V86_RUNTIME_STATUS_SERVICE_PREFIX = 'vm/v86-runtime/status/'
// V86_RUNTIME_INSTANCE_PREFIX marks the plugin instances that run one VmV86.
// The rest of the instance key is the VM object key. Other instances, such as
// the one each Space loads, only register the viewer.
const V86_RUNTIME_INSTANCE_PREFIX = 'vm/v86-runtime/instance/'

function retainUntilAbort(
  signal: AbortSignal,
  refs: ClientResourceRef[],
  retained: unknown[],
): void {
  let released = false
  const release = () => {
    if (released) return
    released = true
    for (let i = refs.length - 1; i >= 0; --i) {
      refs[i][Symbol.dispose]()
    }
    retained.length = 0
  }
  if (signal.aborted) {
    release()
    return
  }
  signal.addEventListener('abort', release, { once: true })
}

const S_IFMT = 0o170000
const S_IFDIR = 0o040000

function isDirectoryMode(mode: number): boolean {
  return (mode & S_IFMT) === S_IFDIR
}

// readV86fsMountFile mounts a named v86fs asset and reads the binary file.
// Imported V86Image single-file assets are FS_NODE directories containing the
// original filename. Direct file roots remain supported for per-VM overrides.
function readV86fsMountFile(
  adapter: V86fsAdapter,
  mountName: string,
  fileName: string,
): Promise<Uint8Array> {
  // readInode reads size bytes, repeating the read because the server
  // returns at most a bounded chunk per request.
  const readInode = (inodeId: number, size: number) =>
    new Promise<Uint8Array>((resolve, reject) => {
      adapter.onOpen(inodeId, 0, (status: number, handleId: number) => {
        if (status !== 0) {
          reject(
            new Error(
              'v86fs open "' + mountName + '" failed: status ' + status,
            ),
          )
          return
        }
        const buf = new Uint8Array(size)
        const readFrom = (offset: number) => {
          adapter.onRead(
            handleId,
            offset,
            size - offset,
            (status: number, data: Uint8Array) => {
              if (status !== 0) {
                adapter.onClose(handleId, () => {})
                reject(
                  new Error(
                    'v86fs read "' + mountName + '" failed: status ' + status,
                  ),
                )
                return
              }
              buf.set(data, offset)
              const next = offset + data.byteLength
              if (data.byteLength !== 0 && next < size) {
                readFrom(next)
                return
              }
              adapter.onClose(handleId, () => {})
              resolve(buf.subarray(0, next))
            },
          )
        }
        readFrom(0)
      })
    })

  return new Promise((resolve, reject) => {
    adapter.onMount(mountName, (status: number, rootInodeId: number) => {
      if (status !== 0) {
        reject(
          new Error('v86fs mount "' + mountName + '" failed: status ' + status),
        )
        return
      }
      adapter.onGetattr(
        rootInodeId,
        (status: number, _mode: number, size: number) => {
          if (status !== 0) {
            reject(
              new Error(
                'v86fs getattr "' + mountName + '" failed: status ' + status,
              ),
            )
            return
          }

          if (!isDirectoryMode(_mode)) {
            readInode(rootInodeId, size).then(resolve, reject)
            return
          }

          adapter.onLookup(
            rootInodeId,
            fileName,
            (
              status: number,
              inodeId: number,
              _mode: number,
              fileSize: number,
            ) => {
              if (status !== 0) {
                reject(
                  new Error(
                    'v86fs lookup "' +
                      mountName +
                      '/' +
                      fileName +
                      '" failed: status ' +
                      status,
                  ),
                )
                return
              }
              readInode(inodeId, fileSize).then(resolve, reject)
            },
          )
        },
      )
    })
  })
}

function formatErrorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

function v86RuntimeV86fsServiceID(objectKey: string): string {
  return (
    V86_RUNTIME_V86FS_SERVICE_PREFIX + objectKey + '/' + V86fsServiceServiceName
  )
}
function v86RuntimeStatusServiceID(objectKey: string): string {
  return (
    V86_RUNTIME_STATUS_SERVICE_PREFIX +
    objectKey +
    '/' +
    V86RuntimeStatusServiceServiceName
  )
}

function waitForAbort(signal: AbortSignal): Promise<void> {
  if (signal.aborted) return Promise.resolve()
  const gate = Promise.withResolvers<void>()
  const onAbort = () => {
    signal.removeEventListener('abort', onAbort)
    gate.resolve()
  }
  signal.addEventListener('abort', onAbort, { once: true })
  return gate.promise
}

async function reportRuntimeStatus(
  client: V86RuntimeStatusServiceClient,
  objectKey: string,
  generation: bigint,
  status: V86RuntimeStatus,
  errorMessage: string,
  signal?: AbortSignal,
): Promise<ReportV86RuntimeStatusResponse> {
  const response = await client.ReportStatus(
    {
      objectKey,
      runGeneration: generation,
      status,
      errorMessage,
    },
    signal,
  )
  if (!response.accepted) {
    throw new Error(
      'v86 runtime status report rejected: ' +
        (response.rejection || 'unknown reason'),
    )
  }
  return response
}

async function tryReportRuntimeStatus(
  client: V86RuntimeStatusServiceClient,
  objectKey: string,
  generation: bigint,
  status: V86RuntimeStatus,
  errorMessage: string,
): Promise<void> {
  try {
    await reportRuntimeStatus(
      client,
      objectKey,
      generation,
      status,
      errorMessage,
    )
  } catch (err) {
    console.error(
      '[spacewave-v86] runtime status report failed:',
      formatErrorMessage(err),
    )
  }
}
function waitForRuntimeReady(
  runtime: BrowserV86Runtime,
  signal: AbortSignal,
): Promise<void> {
  if (signal.aborted) {
    runtime.stop()
    return Promise.reject(new Error('v86 runtime startup aborted'))
  }
  const gate = Promise.withResolvers<void>()
  let settled = false
  const finish = (err?: unknown) => {
    if (settled) return
    settled = true
    signal.removeEventListener('abort', onAbort)
    if (err) {
      gate.reject(
        err instanceof Error
          ? err
          : new Error(typeof err === 'string' ? err : 'v86 runtime error'),
      )
    } else {
      gate.resolve()
    }
  }
  const onAbort = () => {
    finish(new Error('v86 runtime startup aborted'))
    runtime.stop()
  }
  signal.addEventListener('abort', onAbort, { once: true })
  runtime.ready.then(
    () => finish(),
    (err: unknown) => finish(err),
  )
  return gate.promise
}

// V86CoreConnection holds the core resource clients that keep the v86 runtime
// plugin connected until signal aborts.
interface V86CoreConnection {
  coreClient: SRPCClient
  resourcesClient: ResourcesClient
  rootRef: ClientResourceRef
}

// connectV86Core opens the core Resource tree for the v86 runtime backend.
// Lifecycle viewing is handled by the unified spacewave/sandbox ObjectViewer.
async function connectV86Core(
  api: BackendAPI,
  signal: AbortSignal,
): Promise<V86CoreConnection> {
  if (!api.startInfo.pluginId) {
    throw new Error('missing plugin id in backend start info')
  }

  const coreClient = new SRPCClient(api.buildPluginOpenStream('spacewave-core'))
  const resourcesService = new ResourceServiceClient(coreClient)
  const resourcesClient = new ResourcesClient(resourcesService, signal)
  const rootRef = await resourcesClient.accessRootResource()
  return {
    coreClient,
    resourcesClient,
    rootRef,
  }
}

// main is the V86 backend entry point. A VM runtime instance boots its VM and
// runs it until signal aborts. Every other instance holds its core connection
// until then. A failed startup reports through startup alone.
export default function main(
  api: BackendAPI,
  signal: AbortSignal,
): { startup: Promise<void>; done: Promise<void> } {
  const connection = connectV86Core(api, signal)
  const instanceKey = api.startInfo.instanceKey ?? ''
  const objectKey = instanceKey.startsWith(V86_RUNTIME_INSTANCE_PREFIX)
    ? instanceKey.slice(V86_RUNTIME_INSTANCE_PREFIX.length)
    : ''
  const done = connection.then(
    (connected) => {
      if (objectKey) {
        return runV86Runtime(connected, objectKey, signal)
      }
      retainUntilAbort(
        signal,
        [connected.rootRef],
        [connected.coreClient, connected.resourcesClient],
      )
    },
    () => undefined,
  )
  return { startup: connection.then(() => undefined), done }
}

// runV86Runtime boots the VM at objectKey and runs it until signal aborts,
// reporting each runtime status to the VM's controller.
async function runV86Runtime(
  { coreClient, rootRef }: V86CoreConnection,
  objectKey: string,
  signal: AbortSignal,
): Promise<void> {
  using _rootRef = rootRef

  const statusClient = new V86RuntimeStatusServiceClient(coreClient, {
    service: v86RuntimeStatusServiceID(objectKey),
  })
  let generation = 0n
  let runtime: BrowserV86Runtime | undefined
  let v86fsBridge: ReturnType<typeof createV86fsSrpcAdapter> | undefined
  const releaseV86fsBridge = () => {
    if (!v86fsBridge) return
    v86fsBridge[Symbol.dispose]()
    v86fsBridge = undefined
  }

  try {
    const booting = await reportRuntimeStatus(
      statusClient,
      objectKey,
      generation,
      V86RuntimeStatus.V86RuntimeStatus_BOOTING,
      '',
      signal,
    )
    generation = booting.runGeneration ?? 0n
    if (generation === 0n) {
      throw new Error('v86 runtime status route did not return a generation')
    }

    const bridge = createV86fsSrpcAdapter(coreClient, {
      service: v86RuntimeV86fsServiceID(objectKey),
    })
    v86fsBridge = bridge

    console.log('[spacewave-v86] loading v86 binaries from UnixFS...')
    const [wasmBuf, biosBuf, vgaBiosBuf, kernelBuf] = await Promise.all([
      readV86fsMountFile(bridge.adapter, 'wasm', 'v86.wasm'),
      readV86fsMountFile(bridge.adapter, 'seabios', 'seabios.bin'),
      readV86fsMountFile(bridge.adapter, 'vgabios', 'vgabios.bin'),
      readV86fsMountFile(bridge.adapter, 'kernel', 'bzImage'),
    ])

    console.log(
      '[spacewave-v86] binaries loaded:',
      `wasm=${wasmBuf.byteLength}`,
      `bios=${biosBuf.byteLength}`,
      `vga=${vgaBiosBuf.byteLength}`,
      `kernel=${kernelBuf.byteLength}`,
    )

    runtime = await startBrowserV86Runtime({
      assets: {
        wasm: wasmBuf,
        bios: biosBuf,
        vgaBios: vgaBiosBuf,
        kernel: kernelBuf,
      },
      config: booting.config,
      objectKey,
      v86fsAdapter: bridge.adapter,
      attachV86fsNotifier: bridge.attachNotifier,
    })
    await waitForRuntimeReady(runtime, signal)
    const readyReport = await reportRuntimeStatus(
      statusClient,
      objectKey,
      generation,
      V86RuntimeStatus.V86RuntimeStatus_READY,
      '',
      signal,
    )
    generation = readyReport.runGeneration ?? generation
  } catch (err) {
    const errorMessage = formatErrorMessage(err)
    console.error('[spacewave-v86] runtime failed:', errorMessage)
    runtime?.stop()
    releaseV86fsBridge()
    await tryReportRuntimeStatus(
      statusClient,
      objectKey,
      generation,
      signal.aborted
        ? V86RuntimeStatus.V86RuntimeStatus_STOPPED
        : V86RuntimeStatus.V86RuntimeStatus_ERROR,
      signal.aborted ? '' : errorMessage,
    )
    if (signal.aborted) return
    throw err
  }

  console.log(
    '[spacewave-v86] v86 emulator ready, serial channel:',
    runtime.serialChannelName,
  )
  try {
    await waitForAbort(signal)
    runtime.stop()
    await tryReportRuntimeStatus(
      statusClient,
      objectKey,
      generation,
      V86RuntimeStatus.V86RuntimeStatus_STOPPED,
      '',
    )
  } finally {
    releaseV86fsBridge()
  }
}

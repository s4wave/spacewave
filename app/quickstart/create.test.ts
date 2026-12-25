import { beforeEach, describe, expect, it, vi } from 'vitest'

import { TypePred, buildTypeObjectKey } from '@s4wave/sdk/world/types/types.js'
import { keyToIRI } from '@s4wave/sdk/world/graph-utils.js'
import { KNOWN_ERROR_CODE } from '@s4wave/sdk/world/known-error-code.js'
import {
  PluginOpTimeoutError,
  WorldCommitError,
} from '@s4wave/sdk/world/errors.js'
import {
  WorldErrorCode,
  type WorldMutation,
} from '@s4wave/sdk/world/world.pb.js'
import { SPACE_SETTINGS_OBJECT_KEY } from '@s4wave/core/space/world/world.js'
import { SpaceSettings } from '@s4wave/core/space/world/world.pb.js'
import { UNIXFS_OBJECT_KEY } from '@s4wave/core/space/world/ops/init-unixfs.js'
import {
  AddSpacePluginsOp,
  InitCanvasDemoOp,
  InitUnixFSOp,
  SetSpaceIndexPathOp,
} from '@s4wave/core/space/world/ops/ops.pb.js'
import { CANVAS_DEMO_OBJECT_KEY } from '@s4wave/core/space/world/ops/init-canvas-demo.js'
import {
  buildV86QuickstartWizardConfig,
  V86_WIZARD_TARGET_KEY_PREFIX,
  V86_WIZARD_TYPE_ID,
} from '@s4wave/app/vm/v86-wizard-config.js'
import { CreateWizardObjectOp } from '@s4wave/sdk/world/wizard/wizard.pb.js'
import { CreateComputersDashboardOp } from '@s4wave/sdk/device/device.pb.js'
import {
  AddDeviceDefaultName,
  AddDeviceWizardTargetKeyPrefix,
  AddDeviceWizardTypeID,
} from '@s4wave/app/device/add-device-wizard.js'
import { InitChatDemoOp } from '@s4wave/sdk/chat/chat.pb.js'
import { CHAT_DEMO_CHANNEL_KEY } from '@s4wave/sdk/chat/init-chat-demo.js'
import { InitForgeQuickstartOp } from '@s4wave/core/forge/dashboard/dashboard.pb.js'
import { V86WizardConfig } from '@s4wave/sdk/vm/v86-wizard.pb.js'
import { VmV86TypeID } from '@s4wave/sdk/vm/v86_typeid.pb.js'
import type { RegisterCleanup } from '@aptre/bldr-sdk/hooks/useResource.js'

import { asyncValues } from '@s4wave/web/test/async-values.js'

import type { QuickstartSpaceCreateId } from './options.js'
import {
  buildQuickstartSpaceRoutePath,
  createLocalSession,
  createQuickstartSetupFromSession,
  createQuickstartSetup,
  createDrive,
  createSpaceSettingsObject,
  executeDynamicQuickstart,
  getQuickstartInitialObjectRouteHandoff,
  getQuickstartSpaceName,
  populateSpace,
  type QuickstartProgressState,
  type QuickstartSetupTiming,
} from './create.js'
import {
  AddSpacePluginsOpTypeID,
  SetSpaceIndexPathOpTypeID,
  InitUnixFSOpTypeID,
  InitCanvasDemoOpTypeID,
} from '@s4wave/core/space/world/ops/ops_typeid.pb.js'
import { CreateWizardObjectOpTypeID } from '@s4wave/sdk/world/wizard/wizard_typeid.pb.js'
import { InitChatDemoOpTypeID } from '@s4wave/sdk/chat/chat_typeid.pb.js'
import {
  CreateComputersDashboardOpTypeID,
  DeviceTypeID,
} from '@s4wave/sdk/device/device_typeid.pb.js'
import { InitForgeQuickstartOpTypeID } from '@s4wave/core/forge/dashboard/dashboard_typeid.pb.js'
import { FSNodeTypeID } from '@go/github.com/s4wave/spacewave/db/unixfs/block/fstree_typeid.pb.js'

const quickstartRegistryMocks = vi.hoisted(() => ({
  ListQuickstarts: vi.fn(),
  WatchQuickstarts: vi.fn(),
  ExecuteQuickstart: vi.fn(),
}))
const objectTypeRegistryMocks = vi.hoisted(() => ({
  WatchObjectTypes: vi.fn(),
}))

// SPACE_INSTANCE_KEY is the world engine id that scopes Space plugin
// registrations.
const SPACE_INSTANCE_KEY = 'space/local/test-account/test-space'
const getEngineInfo = () =>
  Promise.resolve({ engineInfo: { engineId: SPACE_INSTANCE_KEY } })

const localProviderMocks = vi.hoisted(() => ({
  createAccount: vi.fn(),
}))

const spaceMocks = vi.hoisted(() => ({
  mountSpace: vi.fn(),
}))

const fsHandleMocks = vi.hoisted(() => ({
  mknod: vi.fn(),
  lookup: vi.fn(),
  writeAt: vi.fn(),
  uploadFile: vi.fn(),
  release: vi.fn(),
}))

const fsFileHandleMocks = vi.hoisted(() => ({
  writeAt: vi.fn(),
  release: vi.fn(),
}))

const uploadedFiles = vi.hoisted(
  (): Array<{
    name: string
    totalSize: bigint
    bytes: Uint8Array
    mode?: number
    abortSignal?: AbortSignal
  }> => [],
)

const kvStoreMocks = vi.hoisted(() => ({
  constructor: vi.fn(),
  withTransaction: vi.fn(),
  release: vi.fn(),
  tx: {
    set: vi.fn<(key: Uint8Array, value: Uint8Array) => void>(),
  },
}))

vi.mock('@s4wave/sdk/quickstart/registry/registry_srpc.pb.js', () => ({
  QuickstartRegistryResourceServiceClient: vi.fn(function () {
    return quickstartRegistryMocks
  }),
}))

vi.mock('@s4wave/sdk/objecttype/registry/registry_srpc.pb.js', () => ({
  ObjectTypeRegistryResourceServiceClient: vi.fn(function () {
    return objectTypeRegistryMocks
  }),
}))

vi.mock('@s4wave/sdk/provider/local/local.js', () => ({
  LocalProvider: vi.fn(function () {
    return localProviderMocks
  }),
}))

vi.mock('@s4wave/app/space/space.js', () => ({
  mountSpace: spaceMocks.mountSpace,
}))

vi.mock('@s4wave/sdk/unixfs/index.js', () => ({
  MknodType: {
    FILE: 1,
  },
  FSHandle: vi.fn(function () {
    return fsHandleMocks
  }),
}))

vi.mock('@s4wave/sdk/kv/index.js', () => ({
  KvStore: vi.fn(function () {
    kvStoreMocks.constructor()
    return kvStoreMocks
  }),
}))

type ApplyWorldOp = (
  opTypeId: string,
  opData: Uint8Array,
  sender?: string,
  abortSignal?: AbortSignal,
) => Promise<{ seqno: bigint; sysErr: boolean }>

interface TypedAccessFixture {
  resourceId: number
  typeId: string
}

function buildQuickstartWorld(
  accessByKey: Record<string, TypedAccessFixture> = {},
) {
  const applyWorldOp = vi.fn<ApplyWorldOp>().mockResolvedValue({
    seqno: 1n,
    sysErr: false,
  })
  const releaseCursor = vi.fn()
  const releaseObject = vi.fn()
  const transactionWrite = vi.fn().mockResolvedValue({
    rootRef: { hash: { hashType: 1, hash: new Uint8Array([1]) } },
  })
  const blockCursorSetBlock = vi.fn().mockResolvedValue(undefined)
  const blockCursorMarkDirty = vi.fn().mockResolvedValue(undefined)
  const buildTransaction = vi.fn().mockResolvedValue({
    transaction: { write: transactionWrite },
    cursor: {
      markDirty: blockCursorMarkDirty,
      setBlock: blockCursorSetBlock,
    },
  })
  const createObject = vi.fn().mockResolvedValue({
    release: releaseObject,
    [Symbol.dispose]: releaseObject,
  })
  const setGraphQuad = vi.fn().mockResolvedValue(undefined)
  const accessTypedObject = vi.fn((objectKey: string) =>
    Promise.resolve(
      accessByKey[objectKey] ?? {
        resourceId: 71,
        typeId: 'unixfs/fs-node',
      },
    ),
  )
  const getObject = vi
    .fn<(objectKey: string) => Promise<unknown>>()
    .mockResolvedValue(null)
  const createRef = vi.fn((resourceId: number) => ({ resourceId, client: {} }))
  const executeWorldBatch = batchThrough(applyWorldOp)
  return {
    world: {
      getEngine: vi.fn(() => ({
        executeWorldBatch,
        getEngineInfo,
      })),
      applyWorldOp,
      getObject,
      lookupGraphQuads: vi.fn().mockResolvedValue({ quads: [] }),
      deleteGraphQuad: vi.fn().mockResolvedValue(undefined),
      setGraphQuad,
      stageWorldState: vi.fn(() =>
        Promise.resolve({
          buildStorageCursor: vi.fn(() =>
            Promise.resolve({
              buildTransaction,
              putBlock: vi.fn().mockResolvedValue({ ref: {} }),
              getRef: vi.fn().mockResolvedValue({ ref: { bucketId: 'world' } }),
              release: releaseCursor,
              [Symbol.dispose]: releaseCursor,
            }),
          ),
          [Symbol.dispose]: vi.fn(),
        }),
      ),
      createObject,
      accessTypedObject,
      getResourceRef: vi.fn(() => ({
        createRef,
      })),
    },
    applyWorldOp,
    executeWorldBatch,
    createRef,
    accessTypedObject,
    blockCursorSetBlock,
    createObject,
    setGraphQuad,
  }
}

// storeObjects makes the world hold objectKeys, and the Space settings when
// settings is given, as a Space a seed already wrote.
function storeObjects(
  world: {
    getObject: ReturnType<typeof vi.fn<(objectKey: string) => Promise<unknown>>>
  },
  objectKeys: string[],
  settings?: SpaceSettings,
) {
  world.getObject.mockImplementation((objectKey: string) => {
    if (objectKey === SPACE_SETTINGS_OBJECT_KEY && settings) {
      const cursor = {
        unmarshal: vi.fn().mockResolvedValue({
          found: true,
          data: SpaceSettings.toBinary(settings),
        }),
        [Symbol.dispose]: vi.fn(),
      }
      return Promise.resolve({
        accessWorldState: vi.fn().mockResolvedValue(cursor),
        release: vi.fn(),
      })
    }
    if (objectKeys.includes(objectKey)) {
      return Promise.resolve({ release: vi.fn() })
    }
    return Promise.resolve(null)
  })
}

// batchThrough mocks executeWorldBatch by applying each op through applyWorldOp,
// so a test reads batch entries and single ops from one call list.
function batchThrough(applyWorldOp: ReturnType<typeof vi.fn<ApplyWorldOp>>) {
  return vi.fn(async (mutations: WorldMutation[]) => {
    for (const m of mutations) {
      if (m.mutation?.case !== 'op') {
        throw new Error('unexpected batch mutation ' + m.mutation?.case)
      }
      const op = m.mutation.value
      await applyWorldOp(
        op.opTypeId ?? '',
        op.opData ?? new Uint8Array(),
        op.opSender ?? '',
      )
    }
    return { seqno: 1n }
  })
}

function loadedSpaceContents(...pluginIds: string[]) {
  const release = vi.fn()
  return {
    release,
    [Symbol.dispose]: release,
    watchState: vi.fn(() =>
      asyncValues({
        plugins: pluginIds.map((pluginId) => ({ pluginId, loaded: true })),
      }),
    ),
  }
}

// getSettingsIndexPath returns the index path the last index path op set.
function getSettingsIndexPath(applyWorldOp: ReturnType<typeof vi.fn>) {
  const call = applyWorldOp.mock.calls
    .filter((call) => call[0] === SetSpaceIndexPathOpTypeID)
    .at(-1)
  if (!call) {
    throw new Error('expected index path op call')
  }
  return SetSpaceIndexPathOp.fromBinary(call[1] as Uint8Array).indexPath ?? ''
}

// getAddedPluginIds returns the plugin ids each add plugins op sent, in order.
function getAddedPluginIds(applyWorldOp: ReturnType<typeof vi.fn>) {
  return applyWorldOp.mock.calls
    .filter((call) => call[0] === AddSpacePluginsOpTypeID)
    .map(
      (call) =>
        AddSpacePluginsOp.fromBinary(call[1] as Uint8Array).pluginIds ?? [],
    )
}

function notesQuickstartSetup(
  world: unknown,
  spaceResourceId: number,
): {
  root: { client: Record<string, never> }
  space: { id: number }
  spaceWorld: unknown
} {
  return {
    root: { client: {} },
    space: { id: spaceResourceId },
    spaceWorld: world,
  }
}

function registeredNotesQuickstart(id: string) {
  return { quickstartId: id, pluginId: 'spacewave-notes' }
}

function watchQuickstartRegistrations(
  ...registrations: Array<Array<{ quickstartId: string; pluginId: string }>>
) {
  const cursor = { index: 0 }
  return {
    [Symbol.asyncIterator]() {
      return {
        next() {
          if (cursor.index >= registrations.length) {
            return Promise.resolve({
              done: true,
              value: undefined,
            } as IteratorResult<{
              registrations: Array<{ quickstartId: string; pluginId: string }>
            }>)
          }
          const batch = registrations[cursor.index]
          cursor.index += 1
          return Promise.resolve({
            done: false,
            value: { registrations: batch },
          } as IteratorResult<{
            registrations: Array<{ quickstartId: string; pluginId: string }>
          }>)
        },
      }
    },
  }
}

function mockNotesQuickstart(quickstartId: string, indexPath: string): void {
  quickstartRegistryMocks.ListQuickstarts.mockResolvedValue({
    registrations: [registeredNotesQuickstart(quickstartId)],
  })
  quickstartRegistryMocks.ExecuteQuickstart.mockResolvedValue({
    indexPath,
    pluginIds: ['spacewave-notes'],
  })
}

function watchObjectTypeRegistrations(
  ...registrations: Array<Array<{ typeId: string }>>
): AsyncIterable<{ registrations: Array<{ typeId: string }> }> {
  return asyncValues(
    ...registrations.map((batch) => ({ registrations: batch })),
  )
}

const SQL_QUICKSTART_TYPE_IDS = [
  { typeId: 'sql/db' },
  { typeId: 'sql/query' },
  { typeId: 'sql/query-result' },
  { typeId: 'sql/schema' },
  { typeId: 'sql/table-view' },
  { typeId: 'sql/workbench' },
]

function mockSqlQuickstart(): void {
  quickstartRegistryMocks.ListQuickstarts.mockResolvedValue({
    registrations: [{ quickstartId: 'sql', pluginId: 'spacewave-sql' }],
  })
  objectTypeRegistryMocks.WatchObjectTypes.mockReturnValue(
    watchObjectTypeRegistrations(SQL_QUICKSTART_TYPE_IDS),
  )
  quickstartRegistryMocks.ExecuteQuickstart.mockResolvedValue({
    indexPath: 'sql/db',
    pluginIds: ['spacewave-sql'],
  })
}

describe('quickstart create', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
    localProviderMocks.createAccount.mockReset()
    spaceMocks.mountSpace.mockReset()
    fsHandleMocks.mknod.mockReset()
    fsHandleMocks.lookup.mockReset()
    fsHandleMocks.writeAt.mockReset()
    fsHandleMocks.uploadFile.mockReset()
    fsHandleMocks.release.mockReset()
    fsFileHandleMocks.writeAt.mockReset()
    fsFileHandleMocks.release.mockReset()
    uploadedFiles.length = 0
    fsHandleMocks.mknod.mockResolvedValue(undefined)
    fsHandleMocks.lookup.mockResolvedValue(fsFileHandleMocks)
    fsFileHandleMocks.writeAt.mockResolvedValue(0n)
    fsHandleMocks.uploadFile.mockImplementation(
      async (
        name: string,
        totalSize: bigint,
        stream: ReadableStream<Uint8Array>,
        mode?: number,
        _onProgress?: (bytesWritten: bigint) => void,
        abortSignal?: AbortSignal,
      ) => {
        const bytes = new Uint8Array(await new Response(stream).arrayBuffer())
        uploadedFiles.push({ name, totalSize, bytes, mode, abortSignal })
        return BigInt(bytes.byteLength)
      },
    )
    kvStoreMocks.constructor.mockReset()
    kvStoreMocks.withTransaction.mockReset()
    kvStoreMocks.release.mockReset()
    kvStoreMocks.tx.set.mockReset()
    kvStoreMocks.tx.set.mockResolvedValue(undefined)
    kvStoreMocks.withTransaction.mockImplementation(
      async (_write: boolean, fn: (tx: typeof kvStoreMocks.tx) => unknown) =>
        await fn(kvStoreMocks.tx),
    )
    quickstartRegistryMocks.ListQuickstarts.mockReset()
    quickstartRegistryMocks.WatchQuickstarts.mockReset()
    quickstartRegistryMocks.ExecuteQuickstart.mockReset()
    objectTypeRegistryMocks.WatchObjectTypes.mockReset()
    objectTypeRegistryMocks.WatchObjectTypes.mockReturnValue(
      watchObjectTypeRegistrations([]),
    )
    quickstartRegistryMocks.ListQuickstarts.mockResolvedValue({
      registrations: [],
    })
    quickstartRegistryMocks.WatchQuickstarts.mockReturnValue(
      watchQuickstartRegistrations([]),
    )
    quickstartRegistryMocks.ExecuteQuickstart.mockResolvedValue({
      indexPath: '',
      pluginIds: [],
    })
  })

  it('skips existing session lookup when local storage has no session hint', async () => {
    const storage = new Map<string, string>()
    const localStorage = {
      getItem: vi.fn((key: string) => storage.get(key) ?? null),
      setItem: vi.fn((key: string, value: string) => {
        storage.set(key, value)
      }),
      removeItem: vi.fn((key: string) => {
        storage.delete(key)
      }),
    }
    vi.stubGlobal('localStorage', localStorage)
    localProviderMocks.createAccount.mockResolvedValue({
      sessionListEntry: {
        sessionIndex: 7,
        sessionRef: { providerResourceRef: { providerId: 'local' } },
      },
    })
    const root = {
      listSessions: vi.fn().mockResolvedValue({ sessions: [] }),
      lookupProvider: vi.fn().mockResolvedValue({
        resourceRef: { providerId: 'local' },
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
      mountSessionByIdx: vi.fn(),
      mountSession: vi.fn().mockResolvedValue({
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    }
    const cleanup: RegisterCleanup = (value) => value
    const timeoutSpy = vi.spyOn(AbortSignal, 'timeout')

    await createLocalSession(
      root as never,
      new AbortController().signal,
      cleanup,
    )

    expect(timeoutSpy).toHaveBeenNthCalledWith(1, 120000)
    timeoutSpy.mockRestore()
    expect(root.listSessions).not.toHaveBeenCalled()
    expect(root.lookupProvider).toHaveBeenCalledWith(
      'local',
      expect.any(AbortSignal),
    )
    expect(localProviderMocks.createAccount).toHaveBeenCalled()
    expect(root.mountSession).toHaveBeenCalledWith(
      {
        sessionRef: { providerResourceRef: { providerId: 'local' } },
      },
      expect.any(AbortSignal),
    )
  })

  it('mounts the first local session when first-run create account aborts after side effects', async () => {
    vi.stubGlobal('localStorage', {
      getItem: vi.fn(() => null),
      setItem: vi.fn(),
      removeItem: vi.fn(),
    })
    const sessionRef = { providerResourceRef: { providerId: 'local' } }
    localProviderMocks.createAccount.mockRejectedValue(
      new Error('ERR_RPC_ABORT'),
    )
    const session = {
      release: vi.fn(),
      [Symbol.dispose]: vi.fn(),
    }
    const root = {
      listSessions: vi.fn().mockResolvedValue({
        sessions: [
          {
            sessionIndex: 8,
            sessionRef,
          },
        ],
      }),
      lookupProvider: vi.fn().mockResolvedValue({
        resourceRef: { providerId: 'local' },
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
      mountSessionByIdx: vi.fn().mockResolvedValue({
        session,
        sessionRef,
      }),
      mountSession: vi.fn().mockResolvedValue({
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    }
    const cleanup: RegisterCleanup = (value) => value

    const setup = await createLocalSession(
      root as never,
      new AbortController().signal,
      cleanup,
    )

    expect(setup.sessionIndex).toBe(1)
    expect(localProviderMocks.createAccount).toHaveBeenCalledTimes(1)
    expect(root.listSessions).not.toHaveBeenCalled()
    expect(root.mountSessionByIdx).toHaveBeenCalledWith(
      { sessionIdx: 1 },
      expect.any(AbortSignal),
    )
    expect(root.mountSession).not.toHaveBeenCalled()
  })

  describe('dynamic quickstart failures', () => {
    async function runDynamic(): Promise<void> {
      const { world } = buildQuickstartWorld()
      await executeDynamicQuickstart(
        { client: {} } as never,
        'gizmo-workspace',
        { space: { id: 42 }, spaceWorld: world, spaceContents: {} } as never,
      )
    }

    it('throws a plugin timeout as its typed error', async () => {
      quickstartRegistryMocks.ExecuteQuickstart.mockResolvedValue({
        errorCode: WorldErrorCode.PLUGIN_OP_TIMEOUT,
        errorMessage: 'seed quickstart plugin_id=gizmo: timed out',
      })
      const err: unknown = await runDynamic().catch((e: unknown) => e)
      expect(err).toBeInstanceOf(PluginOpTimeoutError)
      expect(err).not.toBeInstanceOf(WorldCommitError)
    })

    it('throws a refusal as a different class than a timeout', async () => {
      quickstartRegistryMocks.ExecuteQuickstart.mockResolvedValue({
        errorCode: WorldErrorCode.ROOT_NOT_HELD,
        errorMessage: 'seed quickstart: refused',
      })
      const err: unknown = await runDynamic().catch((e: unknown) => e)
      expect(err).toBeInstanceOf(WorldCommitError)
      expect(err).not.toBeInstanceOf(PluginOpTimeoutError)
    })

    it('throws a code this build does not decode as a plain Error', async () => {
      quickstartRegistryMocks.ExecuteQuickstart.mockResolvedValue({
        errorCode: KNOWN_ERROR_CODE + 50,
        errorMessage: 'a newer failure',
      })
      const err: unknown = await runDynamic().catch((e: unknown) => e)
      expect(err).toBeInstanceOf(Error)
      expect((err as Error).constructor).toBe(Error)
      expect((err as Error).message).toBe('a newer failure')
    })

    it('keeps a plain RPC error from an older plugin as Error(message)', async () => {
      quickstartRegistryMocks.ExecuteQuickstart.mockRejectedValue(
        new Error('seed quickstart: old plugin failure'),
      )
      const err: unknown = await runDynamic().catch((e: unknown) => e)
      expect((err as Error).constructor).toBe(Error)
      expect((err as Error).message).toBe('seed quickstart: old plugin failure')
    })

    it('reads a response with no error code as a seed that ran', async () => {
      quickstartRegistryMocks.ExecuteQuickstart.mockResolvedValue({
        indexPath: 'gizmo/operator-home',
        pluginIds: ['gizmo-core'],
      })
      await expect(runDynamic()).resolves.toBeUndefined()
    })
  })

  it('executes dynamic quickstarts through the registry and applies returned routing', async () => {
    quickstartRegistryMocks.ExecuteQuickstart.mockResolvedValue({
      indexPath: 'gizmo/operator-home',
      pluginIds: ['gizmo-core', 'gizmo-web'],
    })
    const { world, applyWorldOp } = buildQuickstartWorld()
    const timing: QuickstartSetupTiming = {
      quickstartId: 'notebook',
      state: 'loading',
      startedMs: 0,
      phases: [],
    }
    await executeDynamicQuickstart(
      { client: {} } as never,
      'gizmo-workspace',
      {
        space: { id: 42 },
        spaceWorld: world,
        spaceContents: {},
      } as never,
      undefined,
      timing,
    )

    expect(quickstartRegistryMocks.ExecuteQuickstart).toHaveBeenCalledWith(
      {
        quickstartId: 'gizmo-workspace',
        spaceResourceId: 42,
        knownErrorCode: KNOWN_ERROR_CODE,
      },
      undefined,
    )
    expect(getSettingsIndexPath(applyWorldOp)).toBe('gizmo/operator-home')
    expect(getSettingsIndexPath(applyWorldOp)).not.toBe('gizmo/org-chart')
    expect(getAddedPluginIds(applyWorldOp)).toEqual([
      ['gizmo-core', 'gizmo-web'],
    ])
    // The plugin's seed and the settings write after it are timed as phases.
    expect(timing.phases.map((phase) => phase.name)).toEqual([
      'execute-quickstart',
      'create-space-settings-apply-op',
    ])
  })

  it('waits for the Notes plugin quickstart before executing public Notes launchers', async () => {
    quickstartRegistryMocks.ListQuickstarts.mockResolvedValue({
      registrations: [],
    })
    quickstartRegistryMocks.WatchQuickstarts.mockReturnValue(
      watchQuickstartRegistrations([], [registeredNotesQuickstart('notebook')]),
    )
    quickstartRegistryMocks.ExecuteQuickstart.mockResolvedValue({
      indexPath: 'notebook',
      pluginIds: ['spacewave-notes'],
    })
    const { world, applyWorldOp } = buildQuickstartWorld()

    await populateSpace('notebook', notesQuickstartSetup(world, 55) as never)

    expect(quickstartRegistryMocks.WatchQuickstarts).toHaveBeenCalledWith(
      { instanceKey: SPACE_INSTANCE_KEY },
      expect.any(AbortSignal),
    )
    expect(quickstartRegistryMocks.ExecuteQuickstart).toHaveBeenCalledWith(
      {
        quickstartId: 'notebook',
        spaceResourceId: 55,
        knownErrorCode: KNOWN_ERROR_CODE,
      },
      undefined,
    )
    expect(getSettingsIndexPath(applyWorldOp)).toBe('notebook')
  })

  it('maps quickstarts to friendly seeded space names', () => {
    const cases: [QuickstartSpaceCreateId, string][] = [
      ['space', 'My Space'],
      ['drive', 'My Drive'],
      ['git', 'My Git Repository'],
      ['notebook', 'My Notebook'],
      ['canvas', 'My Canvas'],
      ['chat', 'My Chat'],
      ['docs', 'My Docs'],
      ['blog', 'My Blog'],
      ['v86', 'My VM'],
      ['device', 'My Computers'],
      ['forge', 'My Forge Dashboard'],
      ['kv', 'My Key-Value Store'],
      ['sql', 'My SQL Database'],
    ]

    for (const [quickstartId, name] of cases) {
      expect(getQuickstartSpaceName(quickstartId)).toBe(name)
    }
  })

  it('routes Drive quickstart through the Space default route', () => {
    expect(buildQuickstartSpaceRoutePath('/u/2/so/space-1', 'drive')).toBe(
      '/u/2/so/space-1',
    )
    expect(getQuickstartInitialObjectRouteHandoff('drive')).toBeUndefined()
    expect(getQuickstartInitialObjectRouteHandoff('notebook')).toBeUndefined()
    expect(getQuickstartInitialObjectRouteHandoff('docs')).toBeUndefined()
    expect(getQuickstartInitialObjectRouteHandoff('blog')).toBeUndefined()
    expect(getQuickstartInitialObjectRouteHandoff('git')).toBeUndefined()
    expect(buildQuickstartSpaceRoutePath('/u/2/so/space-1/', 'canvas')).toBe(
      '/u/2/so/space-1/-/canvas-1',
    )
    expect(getQuickstartInitialObjectRouteHandoff('canvas')).toEqual({
      objectKey: 'canvas-1',
      objectType: 'canvas',
    })
    expect(buildQuickstartSpaceRoutePath('/u/2/so/space-1', 'kv')).toBe(
      '/u/2/so/space-1/-/kv/store',
    )
    expect(getQuickstartInitialObjectRouteHandoff('kv')).toEqual({
      objectKey: 'kv/store',
      objectType: 'kv/store',
    })
    expect(buildQuickstartSpaceRoutePath('/u/2/so/space-1', 'sql')).toBe(
      '/u/2/so/space-1/-/sql/db',
    )
    expect(getQuickstartInitialObjectRouteHandoff('sql')).toEqual({
      objectKey: 'sql/db',
      objectType: 'sql/db',
    })
    expect(getQuickstartInitialObjectRouteHandoff('forge')).toEqual({
      objectKey: 'forge',
      objectType: 'alpha/object-layout',
    })
    expect(buildQuickstartSpaceRoutePath('/u/2/so/space-1', 'space')).toBe(
      '/u/2/so/space-1',
    )
  })

  it('does not hold a world-state cursor while Drive content is seeded', async () => {
    vi.stubGlobal('__s4waveQuickstartTiming', undefined)
    vi.stubGlobal('__s4wave_debug', {})
    const abortSignal = new AbortController().signal
    const cleanup: RegisterCleanup = (value) => value
    localProviderMocks.createAccount.mockResolvedValue({
      sessionListEntry: {
        sessionIndex: 3,
        sessionRef: { providerResourceRef: { providerId: 'local' } },
      },
    })
    const root = {
      listSessions: vi.fn().mockResolvedValue({ sessions: [] }),
      lookupProvider: vi.fn().mockResolvedValue({
        resourceRef: { providerId: 'local' },
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
      mountSession: vi.fn().mockResolvedValue({
        createSpace: vi.fn().mockResolvedValue({
          sharedObjectRef: { providerResourceRef: { id: 'space-1' } },
        }),
        watchResourcesList: vi
          .fn()
          .mockReturnValue(asyncValues({ spacesList: [] })),
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    }
    const { world, applyWorldOp } = buildQuickstartWorld()
    const spaceContents = {
      release: vi.fn(),
      [Symbol.dispose]: vi.fn(),
    }
    const accessWorldState = vi.fn().mockResolvedValue(world)
    spaceMocks.mountSpace.mockResolvedValue({
      accessWorldState,
      mountSpaceContents: vi.fn().mockResolvedValue(spaceContents),
    })

    const progressEvents: QuickstartProgressState[] = []

    const result = await createQuickstartSetup(
      root as never,
      'drive',
      abortSignal,
      cleanup,
      (state) => {
        progressEvents.push(state)
      },
    )

    expect(result.initialObjectRoute).toEqual({
      objectKey: UNIXFS_OBJECT_KEY,
      objectType: FSNodeTypeID,
    })
    expect(
      buildQuickstartSpaceRoutePath(
        '/u/3/so/space-1',
        'drive',
        result.initialObjectRoute?.objectKey,
      ),
    ).toBe('/u/3/so/space-1/-/files')

    const timing = globalThis.__s4waveQuickstartTiming
    expect(timing?.state).toBe('content-ready')
    expect(timing?.progressReadyMs).toEqual(expect.any(Number))
    expect(timing?.contentReadyMs).toEqual(timing?.finishedMs)
    expect(timing?.finishedMs).toEqual(expect.any(Number))
    expect(timing?.finishedMs ?? 0).toBeGreaterThanOrEqual(
      timing?.progressReadyMs ?? 0,
    )
    const populatePhase = timing?.phases.find(
      (phase) => phase.name === 'populate-space',
    )
    expect(populatePhase?.finishedMs).toEqual(expect.any(Number))
    expect(timing?.progressReadyMs ?? 0).toBeGreaterThanOrEqual(
      populatePhase?.finishedMs ?? 0,
    )
    expect(applyWorldOp.mock.calls[0]?.[0]).toBe(InitUnixFSOpTypeID)
    expect(accessWorldState).toHaveBeenCalledTimes(1)
    expect(globalThis.__s4wave_debug?.quickstartTiming?.progressReadyMs).toBe(
      timing?.progressReadyMs,
    )
    expect(progressEvents.map((event) => event.step)).toEqual(
      expect.arrayContaining(['session', 'space', 'frame', 'content']),
    )
    expect(
      progressEvents.findIndex((event) => event.step === 'content'),
    ).toBeGreaterThan(
      progressEvents.findIndex((event) => event.step === 'frame'),
    )
    expect(progressEvents.at(-1)).toEqual(
      expect.objectContaining({
        step: 'content',
        detail: 'Seeding My Drive content',
      }),
    )
  })

  it('records a seed error without marking progress-ready or content-ready', async () => {
    vi.stubGlobal('__s4waveQuickstartTiming', undefined)
    vi.stubGlobal('__s4wave_debug', {})
    const abortSignal = new AbortController().signal
    const cleanup: RegisterCleanup = (value) => value
    localProviderMocks.createAccount.mockResolvedValue({
      sessionListEntry: {
        sessionIndex: 3,
        sessionRef: { providerResourceRef: { providerId: 'local' } },
      },
    })
    const root = {
      listSessions: vi.fn().mockResolvedValue({ sessions: [] }),
      lookupProvider: vi.fn().mockResolvedValue({
        resourceRef: { providerId: 'local' },
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
      mountSession: vi.fn().mockResolvedValue({
        createSpace: vi.fn().mockResolvedValue({
          sharedObjectRef: { providerResourceRef: { id: 'space-1' } },
        }),
        watchResourcesList: vi
          .fn()
          .mockReturnValue(asyncValues({ spacesList: [] })),
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    }
    const { world, applyWorldOp } = buildQuickstartWorld()
    const seedError = new Error('drive seed failed')
    applyWorldOp.mockRejectedValue(seedError)
    spaceMocks.mountSpace.mockResolvedValue({
      accessWorldState: vi.fn().mockResolvedValue(world),
      mountSpaceContents: vi.fn().mockResolvedValue({
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    })

    await expect(
      createQuickstartSetup(root as never, 'drive', abortSignal, cleanup),
    ).rejects.toThrow('drive seed failed')

    const timing = globalThis.__s4waveQuickstartTiming
    expect(timing?.state).toBe('error')
    expect(timing?.progressReadyMs).toBeUndefined()
    expect(timing?.contentReadyMs).toBeUndefined()
    expect(timing?.finishedMs).toEqual(expect.any(Number))
    expect(timing?.error).toBe('drive seed failed')
    expect(globalThis.__s4wave_debug?.quickstartTiming?.state).toBe('error')
  })

  it('records aborted setup as cancelled without progress-ready or content-ready', async () => {
    vi.stubGlobal('__s4waveQuickstartTiming', undefined)
    vi.stubGlobal('__s4wave_debug', {})
    vi.stubGlobal('localStorage', {
      getItem: vi.fn(() => null),
      setItem: vi.fn(),
      removeItem: vi.fn(),
    })
    const abort = new AbortController()
    abort.abort()
    const cleanup: RegisterCleanup = (value) => value
    localProviderMocks.createAccount.mockRejectedValue(
      new DOMException('Aborted', 'AbortError'),
    )
    const root = {
      listSessions: vi.fn().mockResolvedValue({ sessions: [] }),
      lookupProvider: vi.fn().mockResolvedValue({
        resourceRef: { providerId: 'local' },
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
      mountSession: vi.fn(),
    }

    await expect(
      createQuickstartSetup(root as never, 'drive', abort.signal, cleanup),
    ).rejects.toThrow('Aborted')

    const timing = globalThis.__s4waveQuickstartTiming
    expect(timing?.state).toBe('cancelled')
    expect(timing?.progressReadyMs).toBeUndefined()
    expect(timing?.contentReadyMs).toBeUndefined()
    expect(timing?.finishedMs).toEqual(expect.any(Number))
    expect(timing?.error).toBe('Aborted')
    expect(globalThis.__s4wave_debug?.quickstartTiming?.state).toBe('cancelled')
  })

  it('reuses an existing quickstart space instead of creating another', async () => {
    const cleanup: RegisterCleanup = (value) => value
    localProviderMocks.createAccount.mockResolvedValue({
      sessionListEntry: {
        sessionIndex: 3,
        sessionRef: { providerResourceRef: { providerId: 'local' } },
      },
    })
    const createSpace = vi.fn().mockResolvedValue({
      sharedObjectRef: { providerResourceRef: { id: 'space-duplicate' } },
    })
    const applyWorldOp = vi.fn<ApplyWorldOp>().mockResolvedValue({
      seqno: 1n,
      sysErr: false,
    })
    const { world } = buildQuickstartWorld()
    storeObjects(world, [], { indexPath: 'seeded', pluginIds: [] })
    const root = {
      listSessions: vi.fn().mockResolvedValue({ sessions: [] }),
      lookupProvider: vi.fn().mockResolvedValue({
        resourceRef: { providerId: 'local' },
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
      mountSession: vi.fn().mockResolvedValue({
        createSpace,
        watchResourcesList: vi.fn().mockReturnValue(
          asyncValues({
            spacesList: [
              {
                entry: {
                  ref: {
                    providerResourceRef: {
                      providerId: 'local',
                      id: 'space-existing',
                    },
                  },
                  source: 'created',
                },
                spaceMeta: { name: 'My Notebook' },
              },
              {
                entry: {
                  ref: {
                    providerResourceRef: {
                      providerId: 'local',
                      id: 'space-other',
                    },
                  },
                  source: 'created',
                },
                spaceMeta: { name: 'My Drive' },
              },
            ],
          }),
        ),
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    }
    spaceMocks.mountSpace.mockResolvedValue({
      accessWorldState: vi.fn().mockResolvedValue(world),
      mountSpaceContents: vi.fn().mockResolvedValue({
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    })

    const result = await createQuickstartSetup(
      root as never,
      'notebook',
      new AbortController().signal,
      cleanup,
    )

    expect(createSpace).not.toHaveBeenCalled()
    expect(result.spaceResp.sharedObjectRef?.providerResourceRef?.id).toBe(
      'space-existing',
    )
    // Reuse skips the seed pipeline entirely.
    expect(applyWorldOp).not.toHaveBeenCalled()
  })

  it('reuses an existing quickstart space without reseeding its content', async () => {
    const cleanup: RegisterCleanup = (value) => value
    localProviderMocks.createAccount.mockResolvedValue({
      sessionListEntry: {
        sessionIndex: 3,
        sessionRef: { providerResourceRef: { providerId: 'local' } },
      },
    })
    quickstartRegistryMocks.ListQuickstarts.mockResolvedValue({
      registrations: [],
    })
    const createSpace = vi.fn().mockResolvedValue({
      sharedObjectRef: { providerResourceRef: { id: 'space-duplicate' } },
    })
    const applyWorldOp = vi.fn<ApplyWorldOp>()
    const { world } = buildQuickstartWorld()
    storeObjects(world, [], { indexPath: 'seeded', pluginIds: [] })
    const root = {
      listSessions: vi.fn().mockResolvedValue({ sessions: [] }),
      lookupProvider: vi.fn().mockResolvedValue({
        resourceRef: { providerId: 'local' },
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
      mountSession: vi.fn().mockResolvedValue({
        createSpace,
        watchResourcesList: vi.fn().mockReturnValue(
          asyncValues({
            spacesList: [
              {
                entry: {
                  ref: {
                    providerResourceRef: {
                      providerId: 'local',
                      id: 'space-drive',
                    },
                  },
                  source: 'created',
                },
                spaceMeta: { name: 'My Drive' },
              },
            ],
          }),
        ),
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    }
    spaceMocks.mountSpace.mockImplementation(async () => ({
      accessWorldState: vi.fn().mockResolvedValue(world),
      mountSpaceContents: vi.fn().mockResolvedValue({
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    }))

    const result = await createQuickstartSetup(
      root as never,
      'drive',
      new AbortController().signal,
      cleanup,
    )

    expect(result.initialObjectRoute).toBeUndefined()
    expect(createSpace).not.toHaveBeenCalled()
    expect(quickstartRegistryMocks.ExecuteQuickstart).not.toHaveBeenCalled()
    expect(applyWorldOp).not.toHaveBeenCalled()
  })

  it('sets initialObjectRoute on warm reopen when seeded Drive uses files index', async () => {
    const cleanup: RegisterCleanup = (value) => value
    localProviderMocks.createAccount.mockResolvedValue({
      sessionListEntry: {
        sessionIndex: 3,
        sessionRef: { providerResourceRef: { providerId: 'local' } },
      },
    })
    const createSpace = vi.fn()
    const { world } = buildQuickstartWorld()
    storeObjects(world, [], { indexPath: 'files', pluginIds: [] })
    const root = {
      listSessions: vi.fn().mockResolvedValue({ sessions: [] }),
      lookupProvider: vi.fn().mockResolvedValue({
        resourceRef: { providerId: 'local' },
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
      mountSession: vi.fn().mockResolvedValue({
        createSpace,
        watchResourcesList: vi.fn().mockReturnValue(
          asyncValues({
            spacesList: [
              {
                entry: {
                  ref: {
                    providerResourceRef: {
                      providerId: 'local',
                      id: 'space-drive',
                    },
                  },
                  source: 'created',
                },
                spaceMeta: { name: 'My Drive' },
              },
            ],
          }),
        ),
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    }
    spaceMocks.mountSpace.mockImplementation(async () => ({
      accessWorldState: vi.fn().mockResolvedValue(world),
      mountSpaceContents: vi.fn().mockResolvedValue({
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    }))

    const result = await createQuickstartSetup(
      root as never,
      'drive',
      new AbortController().signal,
      cleanup,
    )

    expect(result.initialObjectRoute).toEqual({
      objectKey: 'files',
      objectType: FSNodeTypeID,
    })
    expect(createSpace).not.toHaveBeenCalled()
  })

  it('seeds again a quickstart Space whose seed failed part way', async () => {
    const cleanup: RegisterCleanup = (value) => value
    localProviderMocks.createAccount.mockResolvedValue({
      sessionListEntry: {
        sessionIndex: 3,
        sessionRef: { providerResourceRef: { providerId: 'local' } },
      },
    })
    const createSpace = vi.fn().mockResolvedValue({
      sharedObjectRef: { providerResourceRef: { id: 'space-kv' } },
    })
    const { world, applyWorldOp, createObject } = buildQuickstartWorld({
      'kv/store': { resourceId: 201, typeId: 'kv/store' },
    })
    const spacesList: unknown[] = []
    const root = {
      listSessions: vi.fn().mockResolvedValue({ sessions: [] }),
      lookupProvider: vi.fn().mockResolvedValue({
        resourceRef: { providerId: 'local' },
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
      mountSession: vi.fn().mockResolvedValue({
        createSpace,
        watchResourcesList: vi.fn(() =>
          asyncValues({ spacesList: [...spacesList] }),
        ),
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    }
    spaceMocks.mountSpace.mockResolvedValue({
      accessWorldState: vi.fn().mockResolvedValue(world),
      mountSpaceContents: vi.fn().mockResolvedValue({
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    })

    // The first attempt creates the Space and its store, then fails at the
    // settings write that indexes the store.
    applyWorldOp.mockRejectedValueOnce(new Error('settings write failed'))
    await expect(
      createQuickstartSetup(
        root as never,
        'kv',
        new AbortController().signal,
        cleanup,
      ),
    ).rejects.toThrow('settings write failed')
    expect(createObject.mock.calls.map((call) => call[0])).toContain('kv/store')

    // The retry finds the created but unseeded Space and seeds it again,
    // skipping the store that landed.
    spacesList.push({
      entry: {
        ref: { providerResourceRef: { providerId: 'local', id: 'space-kv' } },
        source: 'created',
      },
      spaceMeta: { name: 'My Key-Value Store' },
    })
    storeObjects(world, ['kv/store'])
    createObject.mockClear()
    applyWorldOp.mockClear()

    await createQuickstartSetup(
      root as never,
      'kv',
      new AbortController().signal,
      cleanup,
    )

    expect(createSpace).toHaveBeenCalledTimes(1)
    expect(createObject.mock.calls.map((call) => call[0])).not.toContain(
      'kv/store',
    )
    expect(getSettingsIndexPath(applyWorldOp)).toBe('kv/store')

    // A Drive whose guide upload failed is not indexed, so it stays unseeded.
    // The retry keeps the filesystem, uploads the missing guide, then indexes
    // the Drive.
    const drive = buildQuickstartWorld()
    fsHandleMocks.uploadFile.mockRejectedValueOnce(new Error('upload failed'))
    await expect(createDrive(drive.world as never)).rejects.toThrow(
      'upload failed',
    )
    expect(drive.applyWorldOp.mock.calls.map((call) => call[0])).toEqual([
      InitUnixFSOpTypeID,
    ])

    storeObjects(drive.world, [UNIXFS_OBJECT_KEY])
    drive.applyWorldOp.mockClear()
    fsHandleMocks.lookup.mockRejectedValueOnce(new Error('not found'))
    await createDrive(drive.world as never)
    expect(fsHandleMocks.lookup).toHaveBeenCalledWith(
      'getting-started.md',
      undefined,
    )
    expect(uploadedFiles.map((file) => file.name)).toEqual([
      'getting-started.md',
    ])
    expect(getSettingsIndexPath(drive.applyWorldOp)).toBe(UNIXFS_OBJECT_KEY)
    expect(drive.applyWorldOp.mock.calls.map((call) => call[0])).toEqual([
      SetSpaceIndexPathOpTypeID,
    ])

    // A retry that finds the guide in place leaves it for the person's edits.
    await createDrive(drive.world as never)
    expect(uploadedFiles).toHaveLength(1)
  })

  it('creates a new quickstart space when no matching space exists', async () => {
    const cleanup: RegisterCleanup = (value) => value
    localProviderMocks.createAccount.mockResolvedValue({
      sessionListEntry: {
        sessionIndex: 3,
        sessionRef: { providerResourceRef: { providerId: 'local' } },
      },
    })
    const createSpace = vi.fn().mockResolvedValue({
      sharedObjectRef: { providerResourceRef: { id: 'space-new' } },
    })
    const { world, applyWorldOp } = buildQuickstartWorld()
    const root = {
      listSessions: vi.fn().mockResolvedValue({ sessions: [] }),
      lookupProvider: vi.fn().mockResolvedValue({
        resourceRef: { providerId: 'local' },
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
      mountSession: vi.fn().mockResolvedValue({
        createSpace,
        watchResourcesList: vi
          .fn()
          .mockReturnValue(asyncValues({ spacesList: [] })),
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    }
    spaceMocks.mountSpace.mockResolvedValue({
      accessWorldState: vi.fn().mockResolvedValue(world),
      mountSpaceContents: vi.fn().mockResolvedValue({
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    })

    const result = await createQuickstartSetup(
      root as never,
      'space',
      new AbortController().signal,
      cleanup,
    )

    expect(createSpace).toHaveBeenCalledTimes(1)
    expect(createSpace).toHaveBeenCalledWith(
      { spaceName: 'My Space' },
      expect.any(AbortSignal),
    )
    expect(result.spaceResp.sharedObjectRef?.providerResourceRef?.id).toBe(
      'space-new',
    )
    // The seed pipeline still runs for a genuinely missing space.
    expect(applyWorldOp).toHaveBeenCalled()
  })

  it('creates Drive storage and indexes the Space at the files object', async () => {
    const {
      world: spaceWorld,
      applyWorldOp,
      createRef,
    } = buildQuickstartWorld()

    await createDrive(spaceWorld as never)

    expect(spaceWorld.getEngine().executeWorldBatch).toHaveBeenCalledTimes(2)
    expect(applyWorldOp).toHaveBeenCalledTimes(2)
    expect(applyWorldOp.mock.calls[0]?.[0]).toBe(InitUnixFSOpTypeID)

    const indexCall = applyWorldOp.mock.calls[1]
    if (!indexCall) {
      throw new Error('expected index path op call')
    }
    expect(indexCall[0]).toBe(SetSpaceIndexPathOpTypeID)
    expect(SetSpaceIndexPathOp.fromBinary(indexCall[1]).indexPath).toBe(
      UNIXFS_OBJECT_KEY,
    )
    expect(spaceWorld.accessTypedObject).toHaveBeenCalledWith(
      UNIXFS_OBJECT_KEY,
      undefined,
    )
    expect(createRef).toHaveBeenCalledWith(71)
    const starterGuide = uploadedFiles[0]
    if (!starterGuide) {
      throw new Error('expected starter guide upload')
    }
    expect(fsHandleMocks.uploadFile).toHaveBeenCalledWith(
      'getting-started.md',
      BigInt(starterGuide.bytes.byteLength),
      expect.any(ReadableStream),
      0o644,
      undefined,
      undefined,
    )
    expect(fsHandleMocks.mknod).not.toHaveBeenCalled()
    expect(fsHandleMocks.lookup).not.toHaveBeenCalled()
    expect(fsFileHandleMocks.writeAt).not.toHaveBeenCalled()
    const expectedStarterGuide = `# Getting Started

Welcome to your new drive! This starter guide is written by the Drive
Quickstart after the generic UnixFS filesystem is initialized.

## Next steps

Try uploading a few files and opening them here. Video files are the best ones
to try first.
`
    expect(starterGuide.name).toBe('getting-started.md')
    expect(starterGuide.totalSize).toBe(
      BigInt(new TextEncoder().encode(expectedStarterGuide).byteLength),
    )
    expect(starterGuide.mode).toBe(0o644)
    expect(starterGuide.abortSignal).toBeUndefined()
    expect(new TextDecoder().decode(starterGuide.bytes)).toBe(
      expectedStarterGuide,
    )
    expect(fsFileHandleMocks.release).not.toHaveBeenCalled()
    expect(fsHandleMocks.release).toHaveBeenCalled()
  })

  it('reuses the CreateSpace world resource instead of remounting it', async () => {
    const abortSignal = new AbortController().signal
    const cleanup: RegisterCleanup = (value) => value
    const engine = {
      release: vi.fn(),
      [Symbol.dispose]: vi.fn(),
    }
    const createResource = vi.fn(() => engine)
    const accessWorldState = vi.fn()
    const spaceContents = {
      release: vi.fn(),
      [Symbol.dispose]: vi.fn(),
    }
    spaceMocks.mountSpace.mockResolvedValue({
      accessWorldState,
      mountSpaceContents: vi.fn().mockResolvedValue(spaceContents),
    })

    const setup = await createQuickstartSetupFromSession({
      session: {
        resourceRef: {
          createResource,
        },
      } as never,
      spaceResp: {
        spaceWorldResourceId: 99,
      },
      abortSignal,
      cleanup,
    })

    expect(createResource).toHaveBeenCalledWith(99, expect.any(Function))
    expect(accessWorldState).not.toHaveBeenCalled()
    expect(setup.spaceWorld.getEngine()).toBe(engine)
  })

  it('installs the SQL plugin before plugin SQL quickstart content is seeded', async () => {
    const abortSignal = new AbortController().signal
    const cleanup: RegisterCleanup = (value) => value
    localProviderMocks.createAccount.mockResolvedValue({
      sessionListEntry: {
        sessionIndex: 3,
        sessionRef: { providerResourceRef: { providerId: 'local' } },
      },
    })
    const root = {
      client: {},
      listSessions: vi.fn().mockResolvedValue({ sessions: [] }),
      lookupProvider: vi.fn().mockResolvedValue({
        resourceRef: { providerId: 'local' },
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
      mountSession: vi.fn().mockResolvedValue({
        createSpace: vi.fn().mockResolvedValue({
          id: 73,
          sharedObjectRef: { providerResourceRef: { id: 'space-1' } },
        }),
        watchResourcesList: vi
          .fn()
          .mockReturnValue(asyncValues({ spacesList: [] })),
        release: vi.fn(),
        [Symbol.dispose]: vi.fn(),
      }),
    }
    const { world, applyWorldOp } = buildQuickstartWorld({
      'sql/db': { resourceId: 81, typeId: 'sql/db' },
      'sql/query/example': { resourceId: 82, typeId: 'sql/query' },
    })
    spaceMocks.mountSpace.mockResolvedValue({
      id: 73,
      accessWorldState: vi.fn().mockResolvedValue(world),
      mountSpaceContents: vi
        .fn()
        .mockResolvedValue(loadedSpaceContents('spacewave-sql')),
    })

    objectTypeRegistryMocks.WatchObjectTypes.mockReturnValue(
      watchObjectTypeRegistrations([
        { typeId: 'sql/db' },
        { typeId: 'sql/query' },
        { typeId: 'sql/query-result' },
        { typeId: 'sql/schema' },
        { typeId: 'sql/table-view' },
        { typeId: 'sql/workbench' },
      ]),
    )
    quickstartRegistryMocks.WatchQuickstarts.mockReturnValue(
      watchQuickstartRegistrations([
        { quickstartId: 'sql', pluginId: 'spacewave-sql' },
      ]),
    )
    quickstartRegistryMocks.ExecuteQuickstart.mockResolvedValue({
      indexPath: 'sql/db',
      pluginIds: ['spacewave-sql'],
    })

    await createQuickstartSetup(root as never, 'sql', abortSignal, cleanup)

    // The sql plugin is installed through the space settings before the
    // dynamic quickstart seeds content, so the first settings write must
    // precede the ExecuteQuickstart call.
    const installSettingsIndex = applyWorldOp.mock.calls.findIndex(
      (call) => call[0] === AddSpacePluginsOpTypeID,
    )
    expect(installSettingsIndex).toBeGreaterThanOrEqual(0)
    expect(
      applyWorldOp.mock.invocationCallOrder[installSettingsIndex],
    ).toBeLessThan(
      quickstartRegistryMocks.ExecuteQuickstart.mock.invocationCallOrder[0] ??
        0,
    )
    expect(quickstartRegistryMocks.ExecuteQuickstart).toHaveBeenCalledWith(
      {
        quickstartId: 'sql',
        spaceResourceId: 73,
        knownErrorCode: KNOWN_ERROR_CODE,
      },
      abortSignal,
    )
    expect(getAddedPluginIds(applyWorldOp).at(-1)).toEqual(['spacewave-sql'])
    expect(getSettingsIndexPath(applyWorldOp)).toBe('sql/db')
  })

  it('records the Drive batch phase when timing is available', async () => {
    const applyWorldOp = vi.fn<ApplyWorldOp>().mockResolvedValue({
      seqno: 1n,
      sysErr: false,
    })
    const executeWorldBatch = batchThrough(applyWorldOp)
    const spaceWorld = {
      getEngine: vi.fn(() => ({ executeWorldBatch, getEngineInfo })),
      getObject: vi.fn(() => Promise.resolve(null)),
      lookupGraphQuads: vi.fn().mockResolvedValue({ quads: [] }),
      setGraphQuad: vi.fn().mockResolvedValue(undefined),
      accessTypedObject: vi.fn().mockResolvedValue({
        resourceId: 71,
        typeId: 'unixfs/fs-node',
      }),
      getResourceRef: vi.fn(() => ({
        createRef: vi.fn((resourceId: number) => ({
          resourceId,
          client: {},
        })),
      })),
      applyWorldOp,
    }
    const timing: QuickstartSetupTiming = {
      quickstartId: 'drive',
      state: 'loading',
      startedMs: 0,
      phases: [],
    }

    await createDrive(spaceWorld as never, undefined, timing)

    expect(executeWorldBatch).toHaveBeenCalledTimes(2)
    expect(applyWorldOp.mock.calls.map((call) => call[0])).toEqual([
      InitUnixFSOpTypeID,
      SetSpaceIndexPathOpTypeID,
    ])
    expect(timing.phases.map((phase) => phase.name)).toEqual([
      'init-drive-batch',
      'write-drive-starter-guide-access',
      'write-drive-starter-guide-upload',
      'index-drive-batch',
    ])
    const uploadOrder = fsHandleMocks.uploadFile.mock.invocationCallOrder[0]
    expect(executeWorldBatch.mock.invocationCallOrder[0]).toBeLessThan(
      uploadOrder ?? 0,
    )
    expect(executeWorldBatch.mock.invocationCallOrder[1]).toBeGreaterThan(
      uploadOrder ?? Infinity,
    )
  })

  it('seeds the KV quickstart with examples and indexes the store', async () => {
    const { world, applyWorldOp, createObject, setGraphQuad } =
      buildQuickstartWorld({
        'kv/store': { resourceId: 201, typeId: 'kv/store' },
      })

    await populateSpace('kv', { spaceWorld: world } as never)

    expect(createObject).toHaveBeenCalledWith('kv/store', {}, undefined)
    expect(createObject).toHaveBeenCalledWith(
      buildTypeObjectKey('kv/store'),
      {},
      undefined,
    )
    expect(setGraphQuad).toHaveBeenCalledWith(
      keyToIRI('kv/store'),
      TypePred,
      keyToIRI(buildTypeObjectKey('kv/store')),
      undefined,
      undefined,
    )
    expect(kvStoreMocks.constructor).toHaveBeenCalledTimes(1)
    expect(kvStoreMocks.withTransaction).toHaveBeenCalledTimes(1)
    expect(kvStoreMocks.withTransaction.mock.calls[0]?.[0]).toBe(true)
    expect(kvStoreMocks.tx.set).toHaveBeenCalledTimes(3)

    const decoder = new TextDecoder()
    const entries = kvStoreMocks.tx.set.mock.calls.map((call) => ({
      key: decoder.decode(call[0]),
      value: call[1],
    }))
    expect(
      entries.map((entry) => [
        entry.key,
        entry.key === 'binary/blob'
          ? Array.from(entry.value)
          : decoder.decode(entry.value),
      ]),
    ).toEqual([
      ['hello', 'world'],
      [
        'profile.json',
        '{"name":"Ada Lovelace","role":"analyst","active":true}',
      ],
      ['binary/blob', [0, 1, 2, 3, 5, 8, 13]],
    ])
    expect(kvStoreMocks.release).toHaveBeenCalledTimes(1)
    expect(getSettingsIndexPath(applyWorldOp)).toBe('kv/store')
  })

  it('delegates SQL quickstart seeding to the SQL plugin and applies returned routing', async () => {
    const { world, applyWorldOp } = buildQuickstartWorld()
    mockSqlQuickstart()

    await populateSpace('sql', {
      root: { client: {} },
      space: { id: 301 },
      spaceWorld: world,
    } as never)

    expect(
      quickstartRegistryMocks.ListQuickstarts.mock.invocationCallOrder[0],
    ).toBeLessThan(
      quickstartRegistryMocks.ExecuteQuickstart.mock.invocationCallOrder[0] ??
        0,
    )
    expect(objectTypeRegistryMocks.WatchObjectTypes).toHaveBeenCalledTimes(1)
    expect(quickstartRegistryMocks.ExecuteQuickstart).toHaveBeenCalledWith(
      {
        quickstartId: 'sql',
        spaceResourceId: 301,
        knownErrorCode: KNOWN_ERROR_CODE,
      },
      undefined,
    )
    expect(getSettingsIndexPath(applyWorldOp)).toBe('sql/db')
    expect(getAddedPluginIds(applyWorldOp).at(-1)).toEqual(['spacewave-sql'])
  })

  it('indexes every quickstart to the object it creates or seeds', async () => {
    {
      const { world, applyWorldOp } = buildQuickstartWorld()
      await populateSpace('space', { spaceWorld: world } as never)
      // The plain Space only ensures its settings exist. It sets no index.
      expect(getAddedPluginIds(applyWorldOp)).toEqual([[]])
      expect(
        applyWorldOp.mock.calls.some(
          (call) => call[0] === SetSpaceIndexPathOpTypeID,
        ),
      ).toBe(false)
    }
    {
      const { world, applyWorldOp } = buildQuickstartWorld()
      await populateSpace('drive', { spaceWorld: world } as never)
      expect(getSettingsIndexPath(applyWorldOp)).toBe(UNIXFS_OBJECT_KEY)
      const unixfsCall = applyWorldOp.mock.calls.find(
        (call) => call[0] === InitUnixFSOpTypeID,
      )
      expect(InitUnixFSOp.fromBinary(unixfsCall?.[1]).objectKey).toBe(
        UNIXFS_OBJECT_KEY,
      )
      const settingsIndex = applyWorldOp.mock.calls.findIndex(
        (call) => call[0] === SetSpaceIndexPathOpTypeID,
      )
      const unixfsIndex = applyWorldOp.mock.calls.findIndex(
        (call) => call[0] === InitUnixFSOpTypeID,
      )
      expect(unixfsIndex).toBeGreaterThanOrEqual(0)
      expect(settingsIndex).toBeGreaterThan(unixfsIndex)
    }
    {
      const { world, applyWorldOp } = buildQuickstartWorld()
      mockNotesQuickstart('notebook', 'notebook')
      await populateSpace('notebook', notesQuickstartSetup(world, 101) as never)
      expect(getSettingsIndexPath(applyWorldOp)).toBe('notebook')
      expect(getAddedPluginIds(applyWorldOp).at(-1)).toEqual([
        'spacewave-notes',
      ])
      expect(quickstartRegistryMocks.ListQuickstarts).toHaveBeenCalledWith(
        { instanceKey: SPACE_INSTANCE_KEY },
        undefined,
      )
      expect(quickstartRegistryMocks.ExecuteQuickstart).toHaveBeenCalledWith(
        {
          quickstartId: 'notebook',
          spaceResourceId: 101,
          knownErrorCode: KNOWN_ERROR_CODE,
        },
        undefined,
      )
      expect(getAddedPluginIds(applyWorldOp)[0]).toEqual(['spacewave-notes'])
    }
    {
      const { world, applyWorldOp } = buildQuickstartWorld()
      await populateSpace('canvas', { spaceWorld: world } as never)
      expect(getSettingsIndexPath(applyWorldOp)).toBe(CANVAS_DEMO_OBJECT_KEY)
      const canvasCall = applyWorldOp.mock.calls.find(
        (call) => call[0] === InitCanvasDemoOpTypeID,
      )
      expect(
        InitCanvasDemoOp.fromBinary(canvasCall?.[1] as Uint8Array).objectKey,
      ).toBe(CANVAS_DEMO_OBJECT_KEY)
      const settingsIndex = applyWorldOp.mock.calls.findIndex(
        (call) => call[0] === SetSpaceIndexPathOpTypeID,
      )
      const canvasIndex = applyWorldOp.mock.calls.findIndex(
        (call) => call[0] === InitCanvasDemoOpTypeID,
      )
      expect(canvasIndex).toBeGreaterThanOrEqual(0)
      expect(settingsIndex).toBeGreaterThan(canvasIndex)
    }
    {
      const { world, applyWorldOp } = buildQuickstartWorld()
      await populateSpace('chat', { spaceWorld: world } as never)
      expect(getSettingsIndexPath(applyWorldOp)).toBe(CHAT_DEMO_CHANNEL_KEY)
      const chatCall = applyWorldOp.mock.calls.find(
        (call) => call[0] === InitChatDemoOpTypeID,
      )
      expect(
        InitChatDemoOp.fromBinary(chatCall?.[1] as Uint8Array).channelObjectKey,
      ).toBe(CHAT_DEMO_CHANNEL_KEY)
      const settingsIndex = applyWorldOp.mock.calls.findIndex(
        (call) => call[0] === SetSpaceIndexPathOpTypeID,
      )
      const chatIndex = applyWorldOp.mock.calls.findIndex(
        (call) => call[0] === InitChatDemoOpTypeID,
      )
      expect(chatIndex).toBeGreaterThanOrEqual(0)
      expect(settingsIndex).toBeGreaterThan(chatIndex)
    }
    {
      const { world, applyWorldOp } = buildQuickstartWorld({
        'kv/store': { resourceId: 201, typeId: 'kv/store' },
      })
      await populateSpace('kv', { spaceWorld: world } as never)
      expect(getSettingsIndexPath(applyWorldOp)).toBe('kv/store')
    }
    {
      const { world, applyWorldOp } = buildQuickstartWorld()
      mockSqlQuickstart()
      await populateSpace('sql', {
        root: { client: {} },
        space: { id: 301 },
        spaceWorld: world,
      } as never)
      expect(getSettingsIndexPath(applyWorldOp)).toBe('sql/db')
    }
    {
      const { world, applyWorldOp } = buildQuickstartWorld()
      mockNotesQuickstart('docs', 'documentation')
      await populateSpace('docs', notesQuickstartSetup(world, 102) as never)
      expect(getSettingsIndexPath(applyWorldOp)).toBe('documentation')
      expect(getAddedPluginIds(applyWorldOp).at(-1)).toEqual([
        'spacewave-notes',
      ])
      expect(quickstartRegistryMocks.ExecuteQuickstart).toHaveBeenCalledWith(
        {
          quickstartId: 'docs',
          spaceResourceId: 102,
          knownErrorCode: KNOWN_ERROR_CODE,
        },
        undefined,
      )
    }
    {
      const { world, applyWorldOp } = buildQuickstartWorld()
      mockNotesQuickstart('blog', 'blog/site')
      await populateSpace('blog', notesQuickstartSetup(world, 103) as never)
      expect(getSettingsIndexPath(applyWorldOp)).toBe('blog/site')
      expect(getAddedPluginIds(applyWorldOp).at(-1)).toEqual([
        'spacewave-notes',
      ])
      expect(quickstartRegistryMocks.ExecuteQuickstart).toHaveBeenCalledWith(
        {
          quickstartId: 'blog',
          spaceResourceId: 103,
          knownErrorCode: KNOWN_ERROR_CODE,
        },
        undefined,
      )
    }
    {
      const { world, applyWorldOp } = buildQuickstartWorld()
      await populateSpace('forge', {
        spaceWorld: world,
        session: {
          getSessionInfo: vi.fn().mockResolvedValue({
            peerId: '12D3KooWForgePeer',
            cryptoInfo: { keyBundle: { bundleSignature: new Uint8Array([7]) } },
          }),
        },
      } as never)
      expect(getSettingsIndexPath(applyWorldOp)).toBe('forge')
      const forgeCall = applyWorldOp.mock.calls.find(
        (call) => call[0] === InitForgeQuickstartOpTypeID,
      )
      const forgeOp = InitForgeQuickstartOp.fromBinary(
        forgeCall?.[1] as Uint8Array,
      )
      expect(forgeOp.layoutKey).toBe('forge')
      expect(forgeOp.sessionPeerId).toBe('12D3KooWForgePeer')
      expect(forgeOp.sessionKeyBundle?.bundleSignature).toEqual(
        new Uint8Array([7]),
      )
    }
  })

  it('leaves the settings merge to the World without reading settings', async () => {
    const { world, applyWorldOp, executeWorldBatch } = buildQuickstartWorld()

    await createSpaceSettingsObject(world as never, undefined, 'blog', [
      'spacewave-app',
    ])

    // One batch adds the plugin and sets the index path. The World merges
    // both into the stored settings, so the client reads nothing first.
    expect(world.getObject).not.toHaveBeenCalled()
    expect(executeWorldBatch).toHaveBeenCalledTimes(1)
    expect(applyWorldOp.mock.calls.map((call) => call[0])).toEqual([
      AddSpacePluginsOpTypeID,
      SetSpaceIndexPathOpTypeID,
    ])
    expect(getAddedPluginIds(applyWorldOp)).toEqual([['spacewave-app']])
    expect(getSettingsIndexPath(applyWorldOp)).toBe('blog')
  })

  it('rejects invalid plugin ids returned by dynamic quickstarts', async () => {
    const { world, applyWorldOp } = buildQuickstartWorld()

    await expect(
      createSpaceSettingsObject(world as never, undefined, 'blog', [
        'spacewave-notes',
        'not/a-plugin',
      ]),
    ).rejects.toThrow('quickstart returned invalid plugin id')

    expect(applyWorldOp).not.toHaveBeenCalled()
  })

  it('creates a V86 wizard with the default catalog image selected', async () => {
    const putBlock = vi.fn((_arg: { data: Uint8Array }) =>
      Promise.resolve({ ref: {} }),
    )
    const getRef = vi.fn().mockResolvedValue({ ref: {} })
    const releaseCursor = vi.fn()
    const applyWorldOp = vi.fn<ApplyWorldOp>().mockResolvedValue({
      seqno: 1n,
      sysErr: false,
    })
    const createObject = vi.fn().mockResolvedValue({})
    const getObject = vi
      .fn<(objectKey: string) => Promise<unknown>>()
      .mockResolvedValue(null)
    const lookupGraphQuads = vi.fn().mockResolvedValue({ quads: [] })
    const setGraphQuad = vi.fn().mockResolvedValue(undefined)
    const deleteGraphQuad = vi.fn().mockResolvedValue(undefined)
    const spaceWorld = {
      getEngine: vi.fn(() => ({
        executeWorldBatch: batchThrough(applyWorldOp),
        getEngineInfo,
      })),
      applyWorldOp,
      getObject,
      lookupGraphQuads,
      deleteGraphQuad,
      setGraphQuad,
      stageWorldState: vi.fn(() =>
        Promise.resolve({
          buildStorageCursor: vi.fn(() =>
            Promise.resolve({
              putBlock,
              getRef,
              release: releaseCursor,
              [Symbol.dispose]: releaseCursor,
            }),
          ),
          [Symbol.dispose]: vi.fn(),
        }),
      ),
      createObject,
    }

    await populateSpace(
      'v86',
      {
        spaceWorld,
      } as never,
      undefined,
    )

    expect(applyWorldOp).toHaveBeenCalledTimes(3)
    const wizardCall = applyWorldOp.mock.calls[0]
    if (!wizardCall) {
      throw new Error('expected wizard op call')
    }
    expect(wizardCall[0]).toBe(CreateWizardObjectOpTypeID)
    const wizardOp = CreateWizardObjectOp.fromBinary(wizardCall[1])
    expect(wizardOp.objectKey).toMatch(/^wizard\/vm-[a-z0-9]+-\d+$/)
    expect(wizardOp.wizardTypeId).toBe(V86_WIZARD_TYPE_ID)
    expect(wizardOp.targetTypeId).toBe(VmV86TypeID)
    expect(wizardOp.targetKeyPrefix).toBe(V86_WIZARD_TARGET_KEY_PREFIX)
    expect(wizardOp.name).toBe('VM')
    expect(wizardOp.initialStep).toBe(1)
    const config = V86WizardConfig.fromBinary(wizardOp.initialConfigData)
    const expectedConfig = buildV86QuickstartWizardConfig()
    expect(config.memoryMb).toBe(expectedConfig.memoryMb)
    expect(config.vgaMemoryMb).toBe(expectedConfig.vgaMemoryMb)
    expect(config.networking ?? false).toBe(expectedConfig.networking ?? false)
    expect(config.source).toBe(expectedConfig.source)
    expect(config.imageObjectKey).toBe('vm-image/default')
    expect(config.cdnSourceObjectKey).toBe(expectedConfig.cdnSourceObjectKey)

    expect(getAddedPluginIds(applyWorldOp)).toEqual([['spacewave-v86']])
    expect(getSettingsIndexPath(applyWorldOp)).toBe(wizardOp.objectKey)
  })

  it('seeds the Device quickstart with Computers and the Add Device wizard', async () => {
    const { world, applyWorldOp, executeWorldBatch } = buildQuickstartWorld()

    await populateSpace(
      'device',
      {
        spaceWorld: world,
      } as never,
      undefined,
    )

    // The ops and the settings land as one batch, so no client transaction is
    // opened.
    expect(executeWorldBatch).toHaveBeenCalledTimes(1)
    expect(executeWorldBatch.mock.calls[0]?.[0]).toHaveLength(3)
    expect(applyWorldOp).toHaveBeenCalledTimes(3)
    const dashboardCall = applyWorldOp.mock.calls[0]
    if (!dashboardCall) {
      throw new Error('expected dashboard op call')
    }
    expect(dashboardCall[0]).toBe(CreateComputersDashboardOpTypeID)
    const dashboardOp = CreateComputersDashboardOp.fromBinary(dashboardCall[1])
    expect(dashboardOp.objectKey).toBe('computers')
    expect(dashboardOp.name).toBe('Computers')

    const wizardCall = applyWorldOp.mock.calls[1]
    if (!wizardCall) {
      throw new Error('expected wizard op call')
    }
    expect(wizardCall[0]).toBe(CreateWizardObjectOpTypeID)
    const wizardOp = CreateWizardObjectOp.fromBinary(wizardCall[1])
    expect(wizardOp.objectKey).toMatch(/^wizard\/add-device-[a-z0-9]+-\d+$/)
    expect(wizardOp.wizardTypeId).toBe(AddDeviceWizardTypeID)
    expect(wizardOp.targetTypeId).toBe(DeviceTypeID)
    expect(wizardOp.targetKeyPrefix).toBe(AddDeviceWizardTargetKeyPrefix)
    expect(wizardOp.name).toBe(AddDeviceDefaultName)

    expect(applyWorldOp.mock.calls[2]?.[0]).toBe(SetSpaceIndexPathOpTypeID)
    expect(getSettingsIndexPath(applyWorldOp)).toBe('computers')
  })

  it('seeds the git quickstart as a persistent create/clone wizard', async () => {
    const putBlock = vi.fn((_arg: { data: Uint8Array }) =>
      Promise.resolve({ ref: {} }),
    )
    const getRef = vi.fn().mockResolvedValue({ ref: {} })
    const releaseCursor = vi.fn()
    const applyWorldOp = vi.fn<ApplyWorldOp>().mockResolvedValue({
      seqno: 1n,
      sysErr: false,
    })
    const spaceWorld = {
      getEngine: vi.fn(() => ({
        executeWorldBatch: batchThrough(applyWorldOp),
        getEngineInfo,
      })),
      applyWorldOp,
      getObject: vi.fn().mockResolvedValue(null),
      lookupGraphQuads: vi.fn().mockResolvedValue({ quads: [] }),
      deleteGraphQuad: vi.fn().mockResolvedValue(undefined),
      setGraphQuad: vi.fn().mockResolvedValue(undefined),
      stageWorldState: vi.fn(() =>
        Promise.resolve({
          buildStorageCursor: vi.fn(() =>
            Promise.resolve({
              putBlock,
              getRef,
              release: releaseCursor,
              [Symbol.dispose]: releaseCursor,
            }),
          ),
          [Symbol.dispose]: vi.fn(),
        }),
      ),
      createObject: vi.fn().mockResolvedValue({}),
    }

    await populateSpace(
      'git',
      {
        spaceWorld,
      } as never,
      undefined,
    )

    expect(applyWorldOp).toHaveBeenCalledTimes(2)
    const call = applyWorldOp.mock.calls[0]
    if (!call) {
      throw new Error('expected applyWorldOp call')
    }
    const opTypeId = call[0]
    const opData = call[1]
    expect(opTypeId).toBe(CreateWizardObjectOpTypeID)
    const op = CreateWizardObjectOp.fromBinary(opData)
    expect(op.objectKey).toMatch(/^wizard\/repository-[a-z0-9]+-\d+$/)
    expect(op.wizardTypeId).toBe('wizard/git/repo')
    expect(op.targetTypeId).toBe('git/repo')
    expect(op.targetKeyPrefix).toBe('git/repo/')
    expect(op.name).toBe('Repository')

    expect(applyWorldOp.mock.calls[1]?.[0]).toBe(SetSpaceIndexPathOpTypeID)
    expect(getSettingsIndexPath(applyWorldOp)).toBe(op.objectKey)
  })
})

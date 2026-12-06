import { frontendBindingPath } from '@go/github.com/s4wave/spacewave/bldr/frontend/binding.js'
import type { Binding } from '@go/github.com/s4wave/spacewave/bldr/frontend/frontend.pb.js'
import {
  createMux,
  createHandler,
  Server,
  Client as SRPCClient,
  handleRpcStream,
  type MessageStream,
  type RpcStreamPacket,
  type ServerContext,
} from 'starpc'
import type { BackendAPI, BackendEntrypointLifecycle } from '@aptre/bldr-sdk'
import {
  Client as ResourcesClient,
  ResourceServiceClient,
  type ClientResourceRef,
} from '@aptre/bldr-sdk/resource/index.js'
import {
  ResourceServer,
  getResourceCall,
  newResourceMux,
} from '@aptre/bldr-sdk/resource/server/index.js'
import {
  ObjectTypeHandlerServiceDefinition,
  ObjectTypeRegistryResourceServiceClient,
  type ObjectTypeHandlerServiceHandler,
} from '@s4wave/sdk/objecttype/registry/registry_srpc.pb.js'
import type {
  InvokeObjectTypeRequest,
  InvokeObjectTypeResponse,
} from '@s4wave/sdk/objecttype/registry/registry.pb.js'
import {
  WorldOpHandlerServiceDefinition,
  WorldOpRegistryResourceServiceClient,
  type WorldOpHandlerServiceHandler,
} from '@s4wave/sdk/worldop/registry/registry_srpc.pb.js'
import {
  QuickstartHandlerServiceDefinition,
  QuickstartRegistryResourceServiceClient,
  type QuickstartHandlerServiceHandler,
} from '@s4wave/sdk/quickstart/registry/registry_srpc.pb.js'
import { ObjectWizardRegistryResourceServiceClient } from '@s4wave/sdk/world/wizard/wizard_srpc.pb.js'
import type {
  ApplyWorldOpRequest,
  ApplyWorldOpResponse,
  ApplyWorldObjectOpRequest,
  ApplyWorldObjectOpResponse,
  ValidateOpRequest,
  ValidateOpResponse,
} from '@s4wave/sdk/worldop/registry/registry.pb.js'
import type {
  SeedQuickstartRequest,
  SeedQuickstartResponse,
} from '@s4wave/sdk/quickstart/registry/registry.pb.js'
import { ViewerRegistryResourceServiceClient } from '@s4wave/sdk/viewer/registry/registry_srpc.pb.js'
import { ViewerSurface } from '@s4wave/sdk/viewer/registry/registry.pb.js'
import {
  activateRegistrations,
  createActivationHandler,
  prepareRegistrations,
} from '@s4wave/sdk/plugin/registration/generation.js'
import { createAppPluginOperations } from '@s4wave/sdk/sync/plugin-operations.js'
import type { AppRevision } from '@s4wave/sdk/sync/instance.js'
import { Engine } from '@s4wave/sdk/world/engine.js'
import { WorldStateResource } from '@s4wave/sdk/world/world-state.js'
import {
  throwBatchError,
  WorldOperationRejection,
} from '@s4wave/sdk/world/errors.js'
import { UNIXFS_OBJECT_KEY } from '@s4wave/core/space/world/ops/init-unixfs.js'
import { FSCursorServiceClient } from '@go/github.com/s4wave/spacewave/db/unixfs/rpc/rpc_srpc.pb.js'
import { buildFSHandle } from '@go/github.com/s4wave/spacewave/db/unixfs/rpc/client/fs-handle.js'
import {
  ActivationDefinition,
  PluginDefinition,
  type PluginHandler,
} from '@go/github.com/s4wave/spacewave/bldr/plugin/plugin_srpc.pb.js'
import { NotebookResourceServiceDefinition } from './sdk/notebook_srpc.pb.js'
import { BlogResourceServiceDefinition } from './sdk/blog_srpc.pb.js'
import { DocsResourceServiceDefinition } from './sdk/docs_srpc.pb.js'
import { NotebookResource } from './notebook-resource.js'
import { BlogResource } from './blog-resource.js'
import { DocsResource } from './docs-resource.js'
import { seedBlog } from './blog-seed.js'
import { seedDocs, seedNotebook } from './content-seed.js'
import { InitNotebookOp, NotebookEditOp } from './proto/notebook.pb.js'
import {
  InitNotebookOpTypeID,
  NotebookEditOpTypeID,
  NotebookTypeID,
} from './proto/notebook_typeid.pb.js'
import { applyNotebookEdit } from './notebook-edit.js'
import { CreateBlogOp } from './proto/blog.pb.js'
import { BlogTypeID, CreateBlogOpTypeID } from './proto/blog_typeid.pb.js'
import { CreateDocumentationOp } from './proto/docs.pb.js'
import {
  CreateDocumentationOpTypeID,
  DocumentationTypeID,
} from './proto/docs_typeid.pb.js'
import { notebookViews } from './saved-views.js'

type SavedViewOperations = ReturnType<
  typeof createAppPluginOperations<typeof notebookViews.schema>
>

type ViteManifestEntry = {
  frontendBinding?: Binding
  file?: string
}

class NotesPlugin implements PluginHandler {
  constructor(private readonly resourceServer: Server) {}

  PluginRpc(
    request: MessageStream<RpcStreamPacket>,
    _abortSignal?: AbortSignal,
  ): MessageStream<RpcStreamPacket> {
    return handleRpcStream(request[Symbol.asyncIterator](), () =>
      Promise.resolve(this.resourceServer.rpcStreamHandler),
    )
  }
}

// NOTEBOOK_OBJECT_KEY is the object key of the notebook quickstart.
const NOTEBOOK_OBJECT_KEY = 'notebook'

// DOCS_QUICKSTART_OBJECT_KEY is the object key of the docs quickstart.
const DOCS_QUICKSTART_OBJECT_KEY = 'documentation'

// BLOG_OBJECT_KEY is the object key of the blog quickstart.
const BLOG_OBJECT_KEY = 'blog/site'

function retainUntilAbort(
  signal: AbortSignal,
  refs: ClientResourceRef[],
  retained: unknown[],
): () => void {
  let released = false
  const release = () => {
    if (released) return
    released = true
    signal.removeEventListener('abort', release)
    for (let i = refs.length - 1; i >= 0; --i) {
      refs[i][Symbol.dispose]()
    }
    retained.length = 0
  }
  if (signal.aborted) {
    release()
    return release
  }
  signal.addEventListener('abort', release, { once: true })
  return release
}

function waitForAbort(signal: AbortSignal): Promise<void> {
  if (signal.aborted) return Promise.resolve()
  return new Promise((resolve) => {
    const onAbort = () => {
      signal.removeEventListener('abort', onAbort)
      resolve()
    }
    signal.addEventListener('abort', onAbort, { once: true })
  })
}

// resolveAssetPath reads the source binding or snapshot from the asset manifest.
async function resolveAssetPath(
  api: BackendAPI,
  signal: AbortSignal,
  srcPath: string,
  manifestRoot: string,
): Promise<string> {
  const key = srcPath.replace(/^\.\//, '')
  const fsSvc = new FSCursorServiceClient(api.client, {
    service: 'plugin-assets/unixfs.rpc.FSCursorService',
  })
  using root = await buildFSHandle(fsSvc, signal)
  const { handle: manifest } = await root.lookupPath(
    signal,
    'v/b/fe/.vite/manifest.json',
  )
  using _ = manifest
  const size = await manifest.getSize(signal)
  const { data } = await manifest.readAt(signal, 0n, size)
  const parsed = JSON.parse(
    new globalThis.TextDecoder().decode(data),
  ) as Record<string, ViteManifestEntry>
  const entry = parsed[key]
  if (entry?.frontendBinding) return frontendBindingPath(entry.frontendBinding)
  if (entry?.file) {
    const pluginId = api.startInfo.pluginId
    return api.utils.pluginAssetHttpPath(
      `${pluginId}/manifest/${manifestRoot}`,
      'v/b/fe/' + entry.file,
    )
  }
  return srcPath
}

// NotesObjectTypeHandler implements ObjectTypeHandlerService for all
// notes plugin object types (notebook, blog, docs). The handler dispatches
// on typeId to create the appropriate resource handler.
class NotesObjectTypeHandler implements ObjectTypeHandlerServiceHandler {
  constructor(private readonly revision: Promise<AppRevision>) {}

  InvokeObjectType(
    request: InvokeObjectTypeRequest,
    _abortSignal: AbortSignal,
    context: ServerContext,
  ): Promise<InvokeObjectTypeResponse> {
    const call = getResourceCall(context)
    const typeId = request.typeId ?? ''
    const engineId = request.attachedEngineResourceId ?? 0
    const objectKey = request.objectKey ?? ''
    const { resourceId } = call.constructChildResource(() => {
      // If engineId is provided, get an attached ref to the world engine.
      // The engine ref wraps the yamux-backed srpc.Client for RPCs
      // back to the Go bridge's EngineResource mux.
      const engineRef = engineId > 0 ? call.getAttachedRef(engineId) : undefined

      switch (typeId) {
        case BlogTypeID: {
          const resource = new BlogResource(objectKey, engineRef)
          return {
            mux: newResourceMux(
              createHandler(BlogResourceServiceDefinition, resource),
            ),
            result: undefined,
            releaseFn: () => {
              resource.dispose()
            },
          }
        }
        case DocumentationTypeID: {
          const resource = new DocsResource(objectKey, engineRef)
          return {
            mux: newResourceMux(
              createHandler(DocsResourceServiceDefinition, resource),
            ),
            result: undefined,
            releaseFn: () => {
              resource.dispose()
            },
          }
        }
        case NotebookTypeID: {
          const resource = new NotebookResource(
            objectKey,
            engineRef,
            this.revision,
          )
          return {
            mux: newResourceMux(
              createHandler(NotebookResourceServiceDefinition, resource),
            ),
            result: undefined,
            releaseFn: () => {
              resource.dispose()
            },
          }
        }
        default:
          engineRef?.release()
          throw new Error('unhandled notes object type: ' + typeId)
      }
    })
    return Promise.resolve({ resourceId })
  }
}

// NotesWorldOpHandler implements WorldOpHandlerService for the notes plugin.
// The handler handles world-level and object-level operations for notes
// types.
class NotesWorldOpHandler implements WorldOpHandlerServiceHandler {
  constructor(private readonly savedViews: SavedViewOperations) {}

  async ApplyWorldOp(
    request: ApplyWorldOpRequest,
    abortSignal: AbortSignal,
    context: ServerContext,
  ): Promise<ApplyWorldOpResponse> {
    const opTypeId = request.operationTypeId ?? ''
    if (this.savedViews.handles(opTypeId)) {
      return this.savedViews.handler.ApplyWorldOp(request, abortSignal, context)
    }

    // A refused op is a rejection carrying its code, which the World reports
    // to the caller after discarding everything the op wrote.
    try {
      return await this.applyNotesWorldOp(
        opTypeId,
        request,
        abortSignal,
        context,
      )
    } catch (err) {
      if (!(err instanceof WorldOperationRejection)) throw err
      return { rejectionCode: err.code, rejectionMessage: err.message }
    }
  }

  // applyNotesWorldOp applies one of the notes plugin's own World ops.
  private applyNotesWorldOp(
    opTypeId: string,
    request: ApplyWorldOpRequest,
    abortSignal: AbortSignal,
    context: ServerContext,
  ): Promise<ApplyWorldOpResponse> {
    switch (opTypeId) {
      case InitNotebookOpTypeID:
        return this.applyInitNotebook(request, abortSignal, context)
      case NotebookEditOpTypeID:
        return this.applyNotebookEdit(request, abortSignal, context)
      case CreateBlogOpTypeID:
        return this.applyCreateBlog(request, abortSignal, context)
      case CreateDocumentationOpTypeID:
        return this.applyCreateDocs(request, abortSignal, context)
      default:
        return Promise.reject(new Error('unhandled world op: ' + opTypeId))
    }
  }

  ApplyWorldObjectOp(
    _request: ApplyWorldObjectOpRequest,
    _abortSignal: AbortSignal,
    _context: ServerContext,
  ): Promise<ApplyWorldObjectOpResponse> {
    return Promise.reject(new Error('unhandled object op'))
  }

  ValidateOp(
    _request: ValidateOpRequest,
    _abortSignal: AbortSignal,
    _context: ServerContext,
  ): Promise<ValidateOpResponse> {
    return Promise.resolve({})
  }

  // applyInitNotebook handles the init-notebook operation: a UnixFS object
  // with sample notes and a Notebook object reading it.
  private async applyInitNotebook(
    request: ApplyWorldOpRequest,
    signal: AbortSignal,
    context: ServerContext,
  ): Promise<ApplyWorldOpResponse> {
    const engineId = request.attachedWorldStateResourceId ?? 0
    if (!engineId) {
      throw new Error('attachedWorldStateResourceId is required')
    }

    // Deserialize the operation data.
    const op = InitNotebookOp.fromBinary(request.opData ?? new Uint8Array())
    const notebookKey = op.notebookObjectKey ?? ''
    const unixfsKey = op.unixfsObjectKey ?? ''
    if (!notebookKey || !unixfsKey) {
      throw new Error('notebookObjectKey and unixfsObjectKey are required')
    }

    const wsRef = getResourceCall(context).getAttachedRef(engineId)
    const ws = new WorldStateResource(wsRef)
    try {
      await seedNotebook(
        ws,
        notebookKey,
        unixfsKey,
        op.name || 'Notes',
        op.timestamp ?? new Date(),
        signal,
      )
      return {}
    } finally {
      ws.release()
      wsRef.release()
    }
  }

  // applyNotebookEdit handles the notebook-edit operation.
  private async applyNotebookEdit(
    request: ApplyWorldOpRequest,
    signal: AbortSignal,
    context: ServerContext,
  ): Promise<ApplyWorldOpResponse> {
    const engineId = request.attachedWorldStateResourceId ?? 0
    if (!engineId) {
      throw new Error('attachedWorldStateResourceId is required')
    }
    const op = NotebookEditOp.fromBinary(request.opData ?? new Uint8Array())
    const wsRef = getResourceCall(context).getAttachedRef(engineId)
    const ws = new WorldStateResource(wsRef)
    try {
      await applyNotebookEdit(ws, op, signal)
      return {}
    } finally {
      ws.release()
      wsRef.release()
    }
  }

  // applyCreateBlog handles the create-blog operation.
  // The handler creates a Blog world object with inline source and a UnixFS
  // object with an initial post file.
  private async applyCreateBlog(
    request: ApplyWorldOpRequest,
    signal: AbortSignal,
    context: ServerContext,
  ): Promise<ApplyWorldOpResponse> {
    const engineId = request.attachedWorldStateResourceId ?? 0
    if (!engineId) {
      throw new Error('attachedWorldStateResourceId is required')
    }

    // Deserialize the operation data.
    const op = CreateBlogOp.fromBinary(request.opData ?? new Uint8Array())
    const blogKey = op.objectKey ?? ''
    if (!blogKey) {
      throw new Error('objectKey is required')
    }

    const wsRef = getResourceCall(context).getAttachedRef(engineId)
    const ws = new WorldStateResource(wsRef)
    try {
      const blogName = op.name || 'Blog'
      await seedBlog(
        ws,
        blogKey,
        blogName,
        op.description ?? '',
        op.authorRegistryPath ?? '',
        op.timestamp ?? new Date(),
        signal,
      )

      return {}
    } finally {
      ws.release()
      wsRef.release()
    }
  }

  // applyCreateDocs handles the create-docs operation: a UnixFS object with
  // an index page and a Documentation object reading it.
  private async applyCreateDocs(
    request: ApplyWorldOpRequest,
    signal: AbortSignal,
    context: ServerContext,
  ): Promise<ApplyWorldOpResponse> {
    const engineId = request.attachedWorldStateResourceId ?? 0
    if (!engineId) {
      throw new Error('attachedWorldStateResourceId is required')
    }

    // Deserialize the operation data.
    const op = CreateDocumentationOp.fromBinary(
      request.opData ?? new Uint8Array(),
    )
    const docsKey = op.objectKey ?? ''
    if (!docsKey) {
      throw new Error('objectKey is required')
    }

    const wsRef = getResourceCall(context).getAttachedRef(engineId)
    const ws = new WorldStateResource(wsRef)
    try {
      await seedDocs(
        ws,
        docsKey,
        op.name || 'Documentation',
        op.description ?? '',
        op.timestamp ?? new Date(),
        signal,
      )
      return {}
    } finally {
      ws.release()
      wsRef.release()
    }
  }
}

class NotesQuickstartHandler implements QuickstartHandlerServiceHandler {
  private readonly pluginId: string

  constructor(pluginId: string) {
    this.pluginId = pluginId
  }

  // SeedQuickstart creates the quickstart's content with the plugin's own
  // create op, sent as a one-op World batch. The host applies it under its
  // writer and plugin op deadline, so no transaction is held across calls.
  // The op keeps a whole earlier seed, found by its primary object having its
  // type, so seeding a Space again, as Retry does after a later quickstart
  // step failed, completes without a second copy or an overwrite. Any other
  // object at a seed key rejects the op. See applySeed.
  // The batch carries no Space settings ops. The caller writes the index
  // after SeedQuickstart returns.
  async SeedQuickstart(
    request: SeedQuickstartRequest,
    _abortSignal: AbortSignal,
    context: ServerContext,
  ): Promise<SeedQuickstartResponse> {
    const engineId = request.attachedEngineResourceId ?? 0
    if (!engineId) {
      throw new Error('attachedEngineResourceId is required')
    }
    const seed = buildQuickstartSeed(request.quickstartId ?? '', new Date())
    const engineRef = getResourceCall(context).getAttachedRef(engineId)
    const engine = new Engine(engineRef)
    try {
      throwBatchError(
        await engine.executeWorldBatch(
          [{ mutation: { case: 'op', value: seed.op } }],
          context.signal,
        ),
      )
      return { indexPath: seed.indexPath, pluginIds: [this.pluginId] }
    } finally {
      engine.release()
    }
  }
}

// QuickstartSeed is the create op that seeds one Notes quickstart and the
// object the Space indexes to afterwards.
interface QuickstartSeed {
  op: { opTypeId: string; opData: Uint8Array }
  indexPath: string
}

// buildQuickstartSeed returns the seed for quickstartId.
function buildQuickstartSeed(
  quickstartId: string,
  timestamp: Date,
): QuickstartSeed {
  switch (quickstartId) {
    case 'notebook':
      return {
        op: {
          opTypeId: InitNotebookOpTypeID,
          opData: InitNotebookOp.toBinary({
            notebookObjectKey: NOTEBOOK_OBJECT_KEY,
            unixfsObjectKey: UNIXFS_OBJECT_KEY,
            name: 'Notes',
            timestamp,
          }),
        },
        indexPath: NOTEBOOK_OBJECT_KEY,
      }
    case 'docs':
      return {
        op: {
          opTypeId: CreateDocumentationOpTypeID,
          opData: CreateDocumentationOp.toBinary({
            objectKey: DOCS_QUICKSTART_OBJECT_KEY,
            name: 'Documentation',
            timestamp,
          }),
        },
        indexPath: DOCS_QUICKSTART_OBJECT_KEY,
      }
    case 'blog':
      return {
        op: {
          opTypeId: CreateBlogOpTypeID,
          opData: CreateBlogOp.toBinary({
            objectKey: BLOG_OBJECT_KEY,
            name: 'Blog',
            timestamp,
          }),
        },
        indexPath: BLOG_OBJECT_KEY,
      }
    default:
      throw new Error('unhandled notes quickstart: ' + quickstartId)
  }
}

// startNotesBackend starts the notes backend generation.
export function startNotesBackend(
  api: BackendAPI,
  signal: AbortSignal,
): BackendEntrypointLifecycle {
  const pluginId = api.startInfo.pluginId
  if (!pluginId) {
    return {
      startup: Promise.reject(
        new Error('missing plugin id in backend start info'),
      ),
      done: waitForAbort(signal),
    }
  }

  // Build root mux with ObjectTypeHandler and WorldOpHandler services.
  const savedViews = createAppPluginOperations(api, notebookViews, signal)
  const otHandler = new NotesObjectTypeHandler(savedViews.revision)
  const opHandler = new NotesWorldOpHandler(savedViews)
  const quickstartHandler = new NotesQuickstartHandler(pluginId)
  const rootMux = newResourceMux(
    createHandler(ObjectTypeHandlerServiceDefinition, otHandler),
    createHandler(WorldOpHandlerServiceDefinition, opHandler),
    createHandler(QuickstartHandlerServiceDefinition, quickstartHandler),
  )

  // Create ResourceServer with the root mux.
  const resourceServer = new ResourceServer(rootMux)
  const outerMux = createMux()
  resourceServer.register(outerMux)

  const resourceRpcServer = new Server(outerMux.lookupMethod)
  const plugin = new NotesPlugin(resourceRpcServer)
  const pluginMux = createMux()
  resourceServer.register(pluginMux)
  pluginMux.register(createHandler(PluginDefinition, plugin))
  // Only a completely registered candidate may publish its generation.
  pluginMux.register(
    createHandler(
      ActivationDefinition,
      createActivationHandler(async () => {
        await startup
        return scope
      }, signal),
    ),
  )
  const pluginServer = new Server(pluginMux.lookupMethod)
  api.handleStreamCtr.set((channel) => {
    pluginServer.handlePacketStream(channel)
    return Promise.resolve()
  })

  const retained: unknown[] = [
    otHandler,
    opHandler,
    quickstartHandler,
    rootMux,
    resourceServer,
    outerMux,
    resourceRpcServer,
    plugin,
    pluginMux,
    pluginServer,
  ]
  const refs: ClientResourceRef[] = []
  const releaseRetained = retainUntilAbort(signal, refs, retained)
  let scope: ClientResourceRef | undefined

  // startup is the registration pass: the host reports the worker running
  // only after every capability is registered.
  const startup = (async () => {
    // Historical workers replay their exact operations without current registrations.
    const host = await savedViews.info
    if (host.historical) return
    const coreClient = new SRPCClient(
      api.buildPluginOpenStream('spacewave-core'),
    )
    const resourcesClient = new ResourcesClient(
      new ResourceServiceClient(coreClient),
      signal,
    )
    retained.push(coreClient, resourcesClient)
    const rootRef = await resourcesClient.accessRootResource()
    refs.push(rootRef)

    // Register into this worker's private generation so instances and
    // replacements of the plugin never collide on capability names.
    const { manifestRoot } = await savedViews.revision
    scope = await prepareRegistrations(
      rootRef,
      { pluginId, manifestRoot, instanceKey: host.instanceKey },
      signal,
    )
    refs.push(scope)
    const root = scope
    const retainRegistration = (
      resourceId: number | undefined,
      label: string,
    ) => {
      if (!resourceId) {
        throw new Error(label + ' registration did not return a resource id')
      }
      return root.createRef(resourceId)
    }

    // Register ObjectTypes.
    const otSvc = new ObjectTypeRegistryResourceServiceClient(root.client)
    const notebookType = await otSvc.RegisterObjectType(
      { typeId: NotebookTypeID, pluginId },
      signal,
    )
    refs.push(
      retainRegistration(notebookType.resourceId, 'notebook object type'),
    )
    const blogType = await otSvc.RegisterObjectType(
      { typeId: BlogTypeID, pluginId },
      signal,
    )
    refs.push(retainRegistration(blogType.resourceId, 'blog object type'))
    const docsType = await otSvc.RegisterObjectType(
      { typeId: DocumentationTypeID, pluginId },
      signal,
    )
    refs.push(retainRegistration(docsType.resourceId, 'docs object type'))

    // Register typed saved-view operations alongside the existing Notes operations.
    await savedViews.register(root, (ref) => refs.push(ref))

    // Register WorldOps.
    const woSvc = new WorldOpRegistryResourceServiceClient(root.client)
    const initNotebookOp = await woSvc.RegisterWorldOp(
      { operationTypeId: InitNotebookOpTypeID, pluginId },
      signal,
    )
    refs.push(
      retainRegistration(initNotebookOp.resourceId, 'init notebook world op'),
    )
    const notebookEditOp = await woSvc.RegisterWorldOp(
      { operationTypeId: NotebookEditOpTypeID, pluginId },
      signal,
    )
    refs.push(
      retainRegistration(notebookEditOp.resourceId, 'notebook edit world op'),
    )
    const createBlogOp = await woSvc.RegisterWorldOp(
      { operationTypeId: CreateBlogOpTypeID, pluginId },
      signal,
    )
    refs.push(
      retainRegistration(createBlogOp.resourceId, 'create blog world op'),
    )
    const createDocsOp = await woSvc.RegisterWorldOp(
      { operationTypeId: CreateDocumentationOpTypeID, pluginId },
      signal,
    )
    refs.push(
      retainRegistration(createDocsOp.resourceId, 'create docs world op'),
    )

    // Register persistent ObjectWizards for in-space Notes creation.
    const wizardSvc = new ObjectWizardRegistryResourceServiceClient(root.client)
    const notebookWizard = await wizardSvc.RegisterWizard(
      {
        wizard: {
          typeId: NotebookTypeID,
          pluginId,
          displayName: 'Notebook',
          description: 'Notebook of markdown pages and notes',
          category: 'Content',
          iconName: 'LuNotebookPen',
          createOpId: InitNotebookOpTypeID,
          defaultNamePattern: 'Notebook',
          keyPrefix: 'notebook/',
          persistent: true,
          wizardTypeId: 'wizard/notes/notebook',
        },
      },
      signal,
    )
    refs.push(retainRegistration(notebookWizard.resourceId, 'notebook wizard'))
    const docsWizard = await wizardSvc.RegisterWizard(
      {
        wizard: {
          typeId: DocumentationTypeID,
          pluginId,
          displayName: 'Documentation',
          description: 'Structured documentation site with sections',
          category: 'Content',
          iconName: 'LuBookOpen',
          createOpId: CreateDocumentationOpTypeID,
          defaultNamePattern: 'Documentation',
          keyPrefix: 'docs/',
          persistent: true,
          wizardTypeId: 'wizard/notes/docs',
        },
      },
      signal,
    )
    refs.push(retainRegistration(docsWizard.resourceId, 'docs wizard'))
    const blogWizard = await wizardSvc.RegisterWizard(
      {
        wizard: {
          typeId: BlogTypeID,
          pluginId,
          displayName: 'Blog',
          description: 'Blog of dated posts with an index page',
          category: 'Content',
          iconName: 'LuPenLine',
          createOpId: CreateBlogOpTypeID,
          defaultNamePattern: 'Blog',
          keyPrefix: 'blog/',
          persistent: true,
          wizardTypeId: 'wizard/notes/blog',
        },
      },
      signal,
    )
    refs.push(retainRegistration(blogWizard.resourceId, 'blog wizard'))

    // Pin viewer assets to the same executable as the registered operations.
    const [
      notebookViewerScript,
      blogViewerScript,
      docsViewerScript,
      notesWizardViewerScript,
    ] = await Promise.all([
      resolveAssetPath(
        api,
        signal,
        './plugin/notes/NotebookViewer.tsx',
        manifestRoot,
      ),
      resolveAssetPath(
        api,
        signal,
        './plugin/notes/BlogViewer.tsx',
        manifestRoot,
      ),
      resolveAssetPath(
        api,
        signal,
        './plugin/notes/DocsViewer.tsx',
        manifestRoot,
      ),
      resolveAssetPath(
        api,
        signal,
        './plugin/notes/NotesWizardViewer.tsx',
        manifestRoot,
      ),
    ])

    // Register Viewers.
    const vrSvc = new ViewerRegistryResourceServiceClient(root.client)
    const notebookViewer = await vrSvc.RegisterViewer(
      {
        registration: {
          typeId: NotebookTypeID,
          viewerName: 'Notebook',
          componentId: 'notes.notebook.viewer',
          scriptPath: notebookViewerScript,
          surface: ViewerSurface.WEB,
        },
      },
      signal,
    )
    refs.push(retainRegistration(notebookViewer.resourceId, 'notebook viewer'))
    const blogViewer = await vrSvc.RegisterViewer(
      {
        registration: {
          typeId: BlogTypeID,
          viewerName: 'Blog',
          componentId: 'notes.blog.viewer',
          scriptPath: blogViewerScript,
          surface: ViewerSurface.WEB,
        },
      },
      signal,
    )
    refs.push(retainRegistration(blogViewer.resourceId, 'blog viewer'))
    const docsViewer = await vrSvc.RegisterViewer(
      {
        registration: {
          typeId: DocumentationTypeID,
          viewerName: 'Documentation',
          componentId: 'notes.docs.viewer',
          scriptPath: docsViewerScript,
          surface: ViewerSurface.WEB,
        },
      },
      signal,
    )
    refs.push(retainRegistration(docsViewer.resourceId, 'docs viewer'))
    const notebookWizardViewer = await vrSvc.RegisterViewer(
      {
        registration: {
          typeId: 'wizard/notes/notebook',
          viewerName: 'Notebook Wizard',
          componentId: 'notes.notebook-wizard.viewer',
          scriptPath: notesWizardViewerScript,
          surface: ViewerSurface.WEB,
        },
      },
      signal,
    )
    refs.push(
      retainRegistration(
        notebookWizardViewer.resourceId,
        'notebook wizard viewer',
      ),
    )
    const docsWizardViewer = await vrSvc.RegisterViewer(
      {
        registration: {
          typeId: 'wizard/notes/docs',
          viewerName: 'Documentation Wizard',
          componentId: 'notes.docs-wizard.viewer',
          scriptPath: notesWizardViewerScript,
          surface: ViewerSurface.WEB,
        },
      },
      signal,
    )
    refs.push(
      retainRegistration(docsWizardViewer.resourceId, 'docs wizard viewer'),
    )
    const blogWizardViewer = await vrSvc.RegisterViewer(
      {
        registration: {
          typeId: 'wizard/notes/blog',
          viewerName: 'Blog Wizard',
          componentId: 'notes.blog-wizard.viewer',
          scriptPath: notesWizardViewerScript,
          surface: ViewerSurface.WEB,
        },
      },
      signal,
    )
    refs.push(
      retainRegistration(blogWizardViewer.resourceId, 'blog wizard viewer'),
    )

    // Register hidden Quickstarts. Launchers observe them only once the
    // generation activates with every capability they depend on.
    const qsSvc = new QuickstartRegistryResourceServiceClient(root.client)
    const notebookQuickstart = await qsSvc.RegisterQuickstart(
      {
        registration: {
          quickstartId: 'notebook',
          pluginId,
          name: 'Create a Notebook',
          description: 'Markdown notes with folders, tags, and sync',
          category: 'storage',
          iconName: 'notebook',
          hidden: true,
          experimental: true,
          spaceName: 'My Notebook',
          requiredPluginIds: [pluginId],
        },
      },
      signal,
    )
    refs.push(
      retainRegistration(notebookQuickstart.resourceId, 'notebook quickstart'),
    )
    const docsQuickstart = await qsSvc.RegisterQuickstart(
      {
        registration: {
          quickstartId: 'docs',
          pluginId,
          name: 'Create Documentation',
          description: 'Markdown documentation site',
          category: 'content',
          iconName: 'notebook',
          hidden: true,
          experimental: true,
          spaceName: 'My Docs',
          requiredPluginIds: [pluginId],
        },
      },
      signal,
    )
    refs.push(retainRegistration(docsQuickstart.resourceId, 'docs quickstart'))
    const blogQuickstart = await qsSvc.RegisterQuickstart(
      {
        registration: {
          quickstartId: 'blog',
          pluginId,
          name: 'Create a Blog',
          description: 'Date-based markdown blog',
          category: 'content',
          iconName: 'pen',
          hidden: true,
          experimental: true,
          spaceName: 'My Blog',
          requiredPluginIds: [pluginId],
        },
      },
      signal,
    )
    refs.push(retainRegistration(blogQuickstart.resourceId, 'blog quickstart'))

    // Initial loads publish at once. Replacements wait for the scheduler, which
    // still retains the previous worker until this generation activates.
    if (!host.prepared) await activateRegistrations(root, signal)
  })()
  const done = startup.then(() => waitForAbort(signal)).finally(releaseRetained)
  return { startup, done }
}

// main is the notes backend entry point.
export default function main(
  api: BackendAPI,
  signal: AbortSignal,
): BackendEntrypointLifecycle {
  return startNotesBackend(api, signal)
}

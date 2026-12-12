import { useBldrContext } from '@aptre/bldr-react'
import { ResourcesProvider } from '@aptre/bldr-sdk/hooks/ResourcesContext.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import {
  ResourceServiceClient,
  ResourceServiceServiceName,
} from '@aptre/bldr-sdk/resource/resource_srpc.pb.js'
import { Client as ResourceClient } from '@aptre/bldr-sdk/resource/index.js'
import { Client as SRPCClient } from 'starpc'
import {
  useEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type ReactNode,
} from 'react'

import type { Root } from '@s4wave/sdk/root'
import type { StaticConfigTypeRegistration } from '@s4wave/web/configtype/configtype.js'
import { ConfigTypeRegistryProvider } from '@s4wave/web/configtype/ConfigTypeRegistryContext.js'
import { CommandProvider } from '@s4wave/web/command/index.js'
import { RootContext } from '@s4wave/web/contexts/resource-contexts.js'
import {
  ResourceDevToolsProvider,
  StateDevToolsProvider,
} from '@s4wave/web/devtools/index.js'
import { FloatingWindowManagerProvider } from '@s4wave/web/ui/FloatingWindow.js'
import { useRootResourceWithClient } from '@s4wave/web/hooks/useRootResource.js'
import { ViewerRegistryProvider } from '@s4wave/web/hooks/useViewerRegistry.js'
import type { ObjectViewerComponent } from '@s4wave/web/object/object.js'
import {
  StateNamespaceProvider,
  type Atom,
  type StateAtomAccessor,
  type StateType,
} from '@s4wave/web/state/index.js'
import { atom } from '@s4wave/web/state/state.js'
import { ErrorState } from '@s4wave/web/ui/ErrorState.js'
import { LoadingScreen } from '@s4wave/web/ui/loading/LoadingScreen.js'

const defaultResourceService =
  'plugin/spacewave-core/' + ResourceServiceServiceName

export interface SpacewaveRuntimeContext {
  resourceClient: ResourceClient
  rootResource: Resource<Root>
}

export interface SpacewaveRuntimeProvidersProps {
  staticViewers: ObjectViewerComponent[]
  staticConfigTypes: StaticConfigTypeRegistration[]
  /**
   * resourceClient is the ResourceClient for an explicit runtime connection.
   * When present (including null while pending), resourceClient bypasses the
   * Bldr WebView transport entirely. The caller owns the client lifetime.
   * Omitting resourceClient keeps the default Bldr context transport.
   */
  resourceClient?: ResourceClient | null
  /**
   * rootAtom scopes legacy local UI state. Explicit connections default to
   * a fresh atom so nested state never reaches the outer app's global atom.
   * The default connection omits it and inherits from the outer tree.
   */
  rootAtom?: Atom<StateType>
  /** resourceService is the service name for the default Bldr transport. */
  resourceService?: string
  children: ReactNode | ((ctx: SpacewaveRuntimeContext) => ReactNode)
}

export function SpacewaveRuntimeProviders(
  props: SpacewaveRuntimeProvidersProps,
) {
  // Presence of resourceClient selects the explicit runtime connection. See
  // SpacewaveRuntimeProvidersProps.resourceClient.
  if ('resourceClient' in props) {
    return <ExplicitSpacewaveRuntime {...props} />
  }
  return <BldrSpacewaveRuntime {...props} />
}

/**
 * ExplicitSpacewaveRuntime renders the provider tree for a caller-owned
 * ResourceClient, defaulting the root UI atom to a fresh in-memory atom.
 */
function ExplicitSpacewaveRuntime({
  staticViewers,
  staticConfigTypes,
  resourceClient,
  rootAtom,
  children,
}: SpacewaveRuntimeProvidersProps) {
  const scopedRootAtom = useMemo(
    () => rootAtom ?? atom<StateType>({}),
    [rootAtom],
  )
  return (
    <RuntimeProviderTree
      resourceClient={resourceClient ?? null}
      staticViewers={staticViewers}
      staticConfigTypes={staticConfigTypes}
      rootAtom={scopedRootAtom}
    >
      {children}
    </RuntimeProviderTree>
  )
}

/**
 * BldrSpacewaveRuntime renders the provider tree over the Bldr WebView
 * transport, creating and disposing the ResourceClient itself.
 */
function BldrSpacewaveRuntime({
  staticViewers,
  staticConfigTypes,
  resourceService = defaultResourceService,
  rootAtom,
  children,
}: SpacewaveRuntimeProvidersProps) {
  const resourceClient = useSpacewaveResourceClient(resourceService)
  const pluginReadyEpoch = usePluginReadyEpoch(
    pluginIdFromResourceService(resourceService),
  )
  return (
    <RuntimeProviderTree
      resourceClient={resourceClient}
      pluginReadyEpoch={pluginReadyEpoch}
      staticViewers={staticViewers}
      staticConfigTypes={staticConfigTypes}
      rootAtom={rootAtom}
    >
      {children}
    </RuntimeProviderTree>
  )
}

/**
 * RuntimeProviderTree is the shared provider composition for both runtime
 * connection modes.
 */
function RuntimeProviderTree({
  resourceClient,
  pluginReadyEpoch = null,
  staticViewers,
  staticConfigTypes,
  rootAtom,
  children,
}: {
  resourceClient: ResourceClient | null
  pluginReadyEpoch?: number | null
  staticViewers: ObjectViewerComponent[]
  staticConfigTypes: StaticConfigTypeRegistration[]
  rootAtom?: Atom<StateType>
  children: ReactNode | ((ctx: SpacewaveRuntimeContext) => ReactNode)
}) {
  return (
    <ViewerRegistryProvider staticViewers={staticViewers}>
      <ConfigTypeRegistryProvider staticConfigTypes={staticConfigTypes}>
        <FloatingWindowManagerProvider>
          <StateDevToolsProvider>
            <ResourceDevToolsProvider>
              <ResourcesProvider client={resourceClient}>
                <SpacewaveRuntimeRoot
                  resourceClient={resourceClient}
                  pluginReadyEpoch={pluginReadyEpoch}
                  rootAtom={rootAtom}
                >
                  {children}
                </SpacewaveRuntimeRoot>
              </ResourcesProvider>
            </ResourceDevToolsProvider>
          </StateDevToolsProvider>
        </FloatingWindowManagerProvider>
      </ConfigTypeRegistryProvider>
    </ViewerRegistryProvider>
  )
}

function useSpacewaveResourceClient(
  resourceServiceName: string,
): ResourceClient | null {
  const bldrContext = useBldrContext()
  const webViewUuid = bldrContext?.webView?.getUuid() || null
  const webDocument = bldrContext?.webDocument
  const [store] = useState(() => {
    let current: ResourceClient | null = null
    const listeners = new Set<() => void>()
    return {
      subscribe(listener: () => void) {
        listeners.add(listener)
        return () => listeners.delete(listener)
      },
      getSnapshot: () => current,
      set(next: ResourceClient | null) {
        current = next
        for (const listener of listeners) listener()
      },
    }
  })

  useEffect(() => {
    if (!webViewUuid || !webDocument) return

    const abortController = new AbortController()
    const rpcClient = new SRPCClient(
      webDocument.buildWebViewHostOpenStream(webViewUuid),
    )
    const service = new ResourceServiceClient(rpcClient, {
      service: resourceServiceName,
    })
    const client = new ResourceClient(service, abortController.signal)
    store.set(client)

    return () => {
      client.dispose()
      store.set(null)
      abortController.abort()
    }
  }, [webViewUuid, webDocument, resourceServiceName, store])

  return useSyncExternalStore(store.subscribe, store.getSnapshot)
}

/**
 * pluginIdFromResourceService returns the ID of the plugin serving a
 * plugin/<id>/<service> resource service name, or null for another name.
 */
function pluginIdFromResourceService(name: string): string | null {
  const match = /^plugin\/([^/]+)\//.exec(name)
  return match ? match[1] : null
}

/**
 * WorkerStatusSnapshot is the part of a WebDocument status snapshot that
 * reports its web workers.
 */
interface WorkerStatusSnapshot {
  webWorkers?: Array<{
    id?: string
    ready?: boolean
    deleted?: boolean
    generation?: string
  }>
}

/**
 * isPluginWorkerId reports whether a WebDocument worker ID belongs to the
 * plugin. The plugin host names workers plugin/<id> or
 * plugin/<id>/<execution-key>.
 */
function isPluginWorkerId(workerId: string, pluginId: string): boolean {
  const prefix = 'plugin/' + pluginId
  return workerId === prefix || workerId.startsWith(prefix + '/')
}

// BldrWebDocument is the WebDocument the Bldr context supplies.
type BldrWebDocument = NonNullable<
  NonNullable<ReturnType<typeof useBldrContext>>['webDocument']
>

/**
 * PluginReadyStore derives the plugin ready epoch from WebDocument status
 * snapshots. The epoch increases each time a worker of the plugin becomes
 * ready or becomes ready at a new generation; the snapshot is null while no
 * worker of the plugin is ready.
 */
class PluginReadyStore {
  // readyWorkers maps each ready worker ID of the plugin to its generation.
  private readonly readyWorkers = new Map<string, string>()
  private readonly listeners = new Set<() => void>()
  private epoch = 0
  private current: number | null = null

  constructor(
    private readonly webDocument: BldrWebDocument | undefined,
    private readonly pluginId: string | null,
  ) {}

  // subscribe follows the WebDocument status until the returned cleanup runs.
  readonly subscribe = (listener: () => void): (() => void) => {
    // Register the listener; without a document or plugin nothing changes.
    this.listeners.add(listener)
    const webDocument = this.webDocument
    if (!webDocument || !this.pluginId) {
      return () => this.listeners.delete(listener)
    }

    // Follow status changes, and apply the current snapshot unless a change
    // arrived first.
    let active = true
    let changed = false
    const onStatus = (status: WorkerStatusSnapshot) => {
      changed = true
      this.apply(status)
    }
    webDocument.on('webdocumentstatuschange', onStatus)
    void webDocument.webStatusStream.snapshot.then(
      (status) => {
        if (active && !changed && status) this.apply(status)
      },
      () => {},
    )
    return () => {
      active = false
      webDocument.removeListener('webdocumentstatuschange', onStatus)
      this.listeners.delete(listener)
    }
  }

  // getSnapshot returns the ready epoch, or null while no worker is ready.
  readonly getSnapshot = (): number | null => this.current

  // apply folds one full WebDocument status snapshot into the epoch.
  private apply(status: WorkerStatusSnapshot) {
    // Collect the ready workers of the plugin.
    const pluginId = this.pluginId
    if (!pluginId) return
    const ready = new Map<string, string>()
    for (const worker of status.webWorkers ?? []) {
      const id = worker.id ?? ''
      if (!worker.ready || worker.deleted || !isPluginWorkerId(id, pluginId)) {
        continue
      }
      ready.set(id, worker.generation ?? '')
    }

    // Advance the epoch when a worker became ready since the last snapshot.
    let advanced = false
    for (const [id, generation] of ready) {
      if (this.readyWorkers.get(id) !== generation) advanced = true
    }
    this.readyWorkers.clear()
    for (const [id, generation] of ready) this.readyWorkers.set(id, generation)
    if (advanced) this.epoch++

    // Notify the listeners when the published value changed.
    const next = this.readyWorkers.size > 0 ? this.epoch : null
    if (next === this.current) return
    this.current = next
    for (const listener of this.listeners) listener()
  }
}

/**
 * usePluginReadyEpoch watches the WebDocument worker status for the plugin.
 * It returns null while no worker of the plugin is ready, and otherwise a
 * counter that increases each time one of its workers becomes ready, so a
 * consumer can act once per ready transition. Status snapshots that repeat
 * an already ready worker keep the same value.
 */
function usePluginReadyEpoch(pluginId: string | null): number | null {
  const bldrContext = useBldrContext()
  const webDocument = bldrContext?.webDocument
  const store = useMemo(
    () => new PluginReadyStore(webDocument, pluginId),
    [webDocument, pluginId],
  )
  return useSyncExternalStore(store.subscribe, store.getSnapshot)
}

function SpacewaveRuntimeRoot({
  resourceClient,
  pluginReadyEpoch,
  rootAtom,
  children,
}: {
  resourceClient: ResourceClient | null
  pluginReadyEpoch: number | null
  rootAtom?: Atom<StateType>
  children: ReactNode | ((ctx: SpacewaveRuntimeContext) => ReactNode)
}) {
  const rootResource = useRootResourceWithClient(resourceClient)

  // Retry a failed root connection once for each time the serving plugin
  // becomes ready. A slow plugin start can outlast the client's init timeout;
  // its ready transition is the event that makes a new attempt worthwhile.
  // Redundant status events keep the epoch, and a loading or connected root
  // has no error, so neither starts another attempt.
  const retriedEpochRef = useRef<number | null>(null)
  const rootFailed = rootResource.error != null
  const retryRoot = rootResource.retry
  useEffect(() => {
    if (!rootFailed || pluginReadyEpoch == null) return
    if (retriedEpochRef.current === pluginReadyEpoch) return
    retriedEpochRef.current = pluginReadyEpoch
    retryRoot()
  }, [rootFailed, pluginReadyEpoch, retryRoot])

  const rootStateAccessor: StateAtomAccessor = useMemo(() => {
    const root = rootResource.value
    if (!root) {
      return {
        value: null,
        loading: true,
        error: null,
        retry: () => rootResource.retry(),
      }
    }
    return {
      value: (storeId: string, signal?: AbortSignal) =>
        root.accessStateAtom({ storeId }, signal),
      loading: false,
      error: null,
      retry: () => {},
    }
  }, [rootResource])

  if (rootResource.error) {
    return (
      <ErrorState
        variant="fullscreen"
        title="Failed to load"
        message={rootResource.error.message}
        onRetry={rootResource.retry}
      />
    )
  }

  if (!resourceClient || rootResource.loading || !rootResource.value) {
    return (
      <LoadingScreen
        view={{
          state: 'loading',
          title: 'Starting Spacewave',
          detail: 'Preparing the Spacewave runtime.',
        }}
      />
    )
  }

  const renderedChildren =
    typeof children === 'function'
      ? children({ resourceClient, rootResource })
      : children

  return (
    <RootContext.Provider resource={rootResource}>
      <StateNamespaceProvider
        rootAtom={rootAtom}
        stateAtomAccessor={rootStateAccessor}
      >
        <CommandProvider rootResource={rootResource}>
          {renderedChildren}
        </CommandProvider>
      </StateNamespaceProvider>
    </RootContext.Provider>
  )
}

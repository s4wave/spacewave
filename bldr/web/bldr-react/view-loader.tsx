import React, {
  Component,
  Suspense,
  use,
  useMemo,
  useSyncExternalStore,
  type ComponentType,
} from 'react'
import { isViewHandle, type ViewHandle } from '@aptre/bldr'
import { loadWebViewScriptModule } from './web-view-module-loader.js'

/** ResolvedViewModule holds the unwrapped module namespace and optional live handle. */
export interface ResolvedViewModule<T = Record<string, unknown>> {
  namespace: T
  handle?: ViewHandle<T>
}

/**
 * resolveViewModule unwraps a generated view wrapper's default ViewHandle when
 * present, or returns a snapshot module unchanged.
 */
export function resolveViewModule<T = Record<string, unknown>>(
  mod: unknown,
): ResolvedViewModule<T> {
  if (
    mod !== null &&
    typeof mod === 'object' &&
    'default' in mod &&
    isViewHandle<T>((mod as { default?: unknown }).default)
  ) {
    const handle = (mod as { default: ViewHandle<T> }).default
    return { namespace: handle.getNamespace(), handle }
  }
  return { namespace: mod as T }
}

/**
 * useViewHandleSnapshot subscribes to a live ViewHandle and returns its latest
 * namespace and generation, or the static snapshot module when absent.
 */
export function useViewHandleSnapshot<T = Record<string, unknown>>(
  handle: ViewHandle<T> | undefined,
  initial: T,
): { namespace: T; generation: number } {
  // Subscribe to handle generation changes via React's external store hook.
  const generation = useSyncExternalStore(
    (onStoreChange) => (handle ? handle.subscribe(onStoreChange) : () => {}),
    () => (handle ? handle.generation : 0),
    () => 0,
  )
  const namespace = handle ? handle.getNamespace() : initial
  return { namespace, generation }
}

/** ViewModuleMount renders a resolved module's default component and remounts on F2. */
function ViewModuleMount<P extends object>({
  promise,
  componentProps,
  onReady,
}: {
  promise: Promise<ResolvedViewModule<{ default: ComponentType<P> }>>
  componentProps: P
  onReady?: () => void
}) {
  // Suspend until the initial module resolves, then follow its live handle.
  const resolved = use(promise)
  const { namespace, generation } = useViewHandleSnapshot(
    resolved.handle,
    resolved.namespace,
  )
  const LoadedComponent = namespace.default
  if (!LoadedComponent) {
    throw new Error('View module has no default export')
  }

  // Key on generation so a new namespace remounts only this view.
  return (
    <ReadyNotifier key={generation} onReady={onReady}>
      <LoadedComponent {...componentProps} />
    </ReadyNotifier>
  )
}

/** ReadyNotifier invokes onReady once after its view mounts. */
class ReadyNotifier extends Component<{
  onReady?: () => void
  children: React.ReactNode
}> {
  componentDidMount() {
    this.props.onReady?.()
  }

  render() {
    return this.props.children
  }
}

/**
 * createLiveViewComponent returns a React component that loads scriptPath
 * through the unified view loader and remounts only this view on F2 updates.
 */
export function createLiveViewComponent<
  P extends object = Record<string, unknown>,
>(scriptPath: string): ComponentType<P> {
  // Load and unwrap once per scriptPath while keeping live updates reactive.
  let cachedPromise:
    | Promise<ResolvedViewModule<{ default: ComponentType<P> }>>
    | undefined

  // load starts the module load, or returns the one that runs or succeeded. A
  // failed load is forgotten, so the view that an error boundary mounts to
  // retry loads the module again.
  function load() {
    if (cachedPromise) return cachedPromise
    const promise = loadWebViewScriptModule(scriptPath).then((mod) =>
      resolveViewModule<{ default: ComponentType<P> }>(mod),
    )
    cachedPromise = promise
    promise.catch(() => {
      if (cachedPromise === promise) cachedPromise = undefined
    })
    return promise
  }

  function LiveView(props: P) {
    const promise = useMemo(() => load(), [])

    return (
      <Suspense fallback={null}>
        <ViewModuleMount promise={promise} componentProps={props} />
      </Suspense>
    )
  }

  return LiveView
}

export { ViewModuleMount }

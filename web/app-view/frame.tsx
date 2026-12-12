import {
  Component,
  Suspense,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ErrorInfo,
  type ReactElement,
  type ReactNode,
} from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import {
  readAppDeclaration,
  type AppDeclarationData,
} from '../../sdk/app/index.js'
import type { AppSource } from '../../sdk/sync/app.js'
import { SyncError, publicError } from '../../sdk/sync/errors.js'
import type { Schema } from '../../sdk/sync/schema.js'
import type { IWorldState } from '../../sdk/world/world-state.js'
import { getObjectKey } from '../object/object.js'
import type { ObjectInfo } from '../object/object.pb.js'
import { createPluginStyleScope } from '../style/PluginStyleScope.js'
import { useAppAttachment } from '../sync/useAppAttachment.js'
import { Button } from '../ui/button.js'
import { ErrorState } from '../ui/ErrorState.js'
import { LoadingCard } from '../ui/loading/LoadingCard.js'
import { LoadingInline } from '../ui/loading/LoadingInline.js'
import { AppViewContext, type MutationNotice } from './context.js'
import { ReadStore } from './read-store.js'

/** ViewStyleConfig carries an optional build-scoped stylesheet applied by the frame. */
export interface ViewStyleConfig {
  readonly scopeAttr: `data-${string}`
  readonly css: string
}

/** SpaceAppViewProps matches the host ObjectViewerComponentProps boundary. */
export interface SpaceAppViewProps {
  readonly objectInfo: unknown
  readonly worldState: unknown
  /** sourceOverride lets unit tests inject a mock AppSource without a full World engine. */
  readonly sourceOverride?: Resource<AppSource<Schema>>
}

// FrameErrorBoundary catches query and render errors inside a live SpaceAppFrame.
class FrameErrorBoundary extends Component<
  {
    onError: (error: SyncError) => void
    children: ReactNode
  },
  { hasError: boolean }
> {
  override state = { hasError: false }

  static getDerivedStateFromError(): { hasError: boolean } {
    return { hasError: true }
  }

  override componentDidCatch(error: unknown, _info: ErrorInfo): void {
    this.props.onError(publicError(error))
  }

  override render(): ReactNode {
    if (this.state.hasError) return null
    return this.props.children
  }
}

// FrameLoading renders the kit loading placeholder and prunes abandoned streams after commit.
function FrameLoading({ onExit }: { onExit?: () => void }) {
  useEffect(() => {
    return () => {
      onExit?.()
    }
  }, [onExit])

  return (
    <div role="status" className="mx-auto w-full max-w-xl p-4">
      <LoadingCard view={{ state: 'loading', title: 'Loading' }} />
    </div>
  )
}

// FrameCatchingUp renders the quiet catching-up mark while a query follows new arguments.
function FrameCatchingUp({ refreshing }: { refreshing: boolean }) {
  if (!refreshing) return null

  return (
    <div
      role="status"
      aria-live="polite"
      data-slot="catching-up"
      className="mx-auto flex w-full max-w-xl justify-end px-4 pt-2"
    >
      <LoadingInline label="Catching up…" />
    </div>
  )
}

// FrameMutationNotice renders a refused mutation alert with Try again and Dismiss controls.
function FrameMutationNotice({
  notice,
  onDismiss,
}: {
  notice: MutationNotice | null
  onDismiss: () => void
}) {
  if (!notice) return null

  return (
    <div
      role="alert"
      data-slot="mutation-notice"
      className="border-error-border bg-error-bg mx-auto mt-3 flex w-full max-w-xl items-center justify-between gap-3 rounded-md border px-3 py-2 text-sm"
    >
      <span className="text-error-text">{notice.message}</span>
      <div className="flex shrink-0 items-center gap-2">
        <Button
          type="button"
          variant="outline"
          size="xs"
          onClick={notice.retry}
        >
          Try again
        </Button>
        <Button type="button" variant="ghost" size="xs" onClick={onDismiss}>
          Dismiss
        </Button>
      </div>
    </div>
  )
}

// FrameTerminalMessage renders a non-retryable build mismatch sentence.
function FrameTerminalMessage({ message }: { message: string }) {
  return (
    <div
      role="status"
      className="mx-auto flex w-full max-w-xl flex-col items-center justify-center p-8 text-center"
    >
      <p className="text-foreground-alt text-sm">{message}</p>
    </div>
  )
}

// FrameErrorPanel chooses between the two wrong-build sentences and failure with Retry.
function FrameErrorPanel({
  error,
  onRetry,
}: {
  error: SyncError
  onRetry: () => void
}) {
  if (error.code === 'SCHEMA_MISMATCH') {
    return <FrameTerminalMessage message="This object needs a newer build" />
  }
  if (error.code === 'EXECUTABLE_MISSING') {
    return (
      <FrameTerminalMessage message="The build for this object is missing" />
    )
  }
  return (
    <div className="mx-auto w-full max-w-xl p-4">
      <ErrorState
        title="Could not load"
        message={error.message}
        onRetry={onRetry}
      />
    </div>
  )
}

// FrameStyleWrapper wraps the frame in PluginStyleScope when the builder supplies CSS.
function FrameStyleWrapper({
  viewStyle,
  children,
}: {
  viewStyle?: ViewStyleConfig
  children: ReactNode
}) {
  // Build the optional PluginStyleScope and wrap the frame content when present.
  const styleScope = useMemo(
    () =>
      viewStyle
        ? createPluginStyleScope({
            scopeAttr: viewStyle.scopeAttr,
            css: viewStyle.css,
          })
        : null,
    [viewStyle],
  )
  const frameContent = <div data-slot="space-app-frame">{children}</div>
  if (!styleScope) return frameContent
  const ViewerRoot = styleScope.ViewerRoot
  return <ViewerRoot>{frameContent}</ViewerRoot>
}

// useFrameReadStore owns one ReadStore per live attachment and disposes it on replacement or unmount.
function useFrameReadStore(
  source: AppSource<Schema> | null,
  resetKey: number,
): ReadStore | null {
  const readStore = useMemo(
    () => (source ? new ReadStore(source) : null),
    // resetKey forces a fresh ReadStore after Retry without mutating a ref during render.
    // eslint-disable-next-line react-hooks/exhaustive-deps -- resetKey intentionally recreates ReadStore on Retry.
    [source, resetKey],
  )
  useEffect(() => {
    return () => {
      readStore?.dispose()
    }
  }, [readStore])
  return readStore
}

// SpaceAppFrame owns attachment, read-store lifetime, error recovery, and mutation notices.
function SpaceAppFrame({
  declaration,
  render: Render,
  viewStyle,
  objectInfo,
  worldState,
  sourceOverride,
}: SpaceAppViewProps & {
  declaration: AppDeclarationData
  render: () => ReactElement
  viewStyle?: ViewStyleConfig
}) {
  // Attach to the live World object unless a test injected a direct source resource.
  const objectKey = objectInfo ? getObjectKey(objectInfo as ObjectInfo) : ''
  const appDef = useMemo(() => declaration.toAppDefinition(), [declaration])
  const emptyWorld = useMemo<Resource<IWorldState>>(
    () => ({ value: null, loading: false, error: null, retry: () => {} }),
    [],
  )
  const attached = useAppAttachment(
    sourceOverride ? emptyWorld : (worldState as Resource<IWorldState>),
    appDef,
    sourceOverride ? '' : objectKey,
  )
  const resource = sourceOverride ?? attached

  // Track query errors, reset generation, catching-up slots, and the single frame mutation notice.
  const [queryError, setQueryError] = useState<SyncError | null>(null)
  const [resetKey, setResetKey] = useState(0)
  const [notice, setNotice] = useState<MutationNotice | null>(null)
  const [refreshing, setRefreshing] = useState(false)
  const refreshingSlotsRef = useRef(new Set<symbol>())
  const readStore = useFrameReadStore(resource.value, resetKey)

  // Track whether any query slot is currently showing previous rows.
  const setSlotRefreshing = useCallback((slot: symbol, isStale: boolean) => {
    const slots = refreshingSlotsRef.current
    if (isStale) slots.add(slot)
    else slots.delete(slot)
    setRefreshing(slots.size > 0)
  }, [])

  // Clear query error and active notice when retrying after a failure.
  const handleRetry = useCallback(() => {
    // Reset error and catching-up state before asking the attachment to retry.
    setQueryError(null)
    setNotice(null)
    refreshingSlotsRef.current.clear()
    setRefreshing(false)
    setResetKey((n) => n + 1)
    resource.retry()
  }, [resource])

  // Transition cleanly to the failed pane and clear any pending mutation notice.
  const handleBoundaryError = useCallback((error: SyncError) => {
    setNotice(null)
    refreshingSlotsRef.current.clear()
    setRefreshing(false)
    setQueryError(error)
  }, [])

  // Expose mutation notice and uncommitted-stream cleanup callbacks to children.
  const reportMutationNotice = useCallback((next: MutationNotice) => {
    setNotice(next)
  }, [])
  const clearMutationNotice = useCallback((id: symbol) => {
    setNotice((current) => (current?.id === id ? null : current))
  }, [])
  const dismissNotice = useCallback(() => {
    setNotice(null)
  }, [])
  const pruneUncommitted = useCallback(() => {
    readStore?.pruneUncommitted()
  }, [readStore])

  // Resolve the active pane state: failed/newer/missing, loading, or content.
  const activeError = resource.error ? publicError(resource.error) : queryError
  const contextValue = useMemo(
    () =>
      resource.value && readStore
        ? {
            declaration,
            source: resource.value,
            readStore,
            refreshing,
            setSlotRefreshing,
            reportMutationNotice,
            clearMutationNotice,
          }
        : null,
    [
      clearMutationNotice,
      declaration,
      readStore,
      refreshing,
      reportMutationNotice,
      resource.value,
      setSlotRefreshing,
    ],
  )

  // Render error, loading, or live view content inside the frame wrapper.
  if (activeError) {
    return (
      <FrameStyleWrapper viewStyle={viewStyle}>
        <FrameErrorPanel error={activeError} onRetry={handleRetry} />
      </FrameStyleWrapper>
    )
  }
  if (resource.loading || !contextValue || !readStore) {
    return (
      <FrameStyleWrapper viewStyle={viewStyle}>
        <FrameLoading />
      </FrameStyleWrapper>
    )
  }
  return (
    <FrameStyleWrapper viewStyle={viewStyle}>
      <AppViewContext.Provider value={contextValue}>
        <FrameCatchingUp refreshing={refreshing} />
        <FrameMutationNotice notice={notice} onDismiss={dismissNotice} />
        <FrameErrorBoundary key={resetKey} onError={handleBoundaryError}>
          <Suspense fallback={<FrameLoading onExit={pruneUncommitted} />}>
            <Render />
          </Suspense>
        </FrameErrorBoundary>
      </AppViewContext.Provider>
    </FrameStyleWrapper>
  )
}

/**
 * defineView wraps a view component with SpaceAppFrame so attachment, loading,
 * error recovery, live query sharing, and mutation notices belong to the frame.
 */
export function defineView(
  app: { readonly id: string },
  render: () => ReactElement,
  viewStyle?: ViewStyleConfig,
): (props: SpaceAppViewProps) => ReactElement {
  return function SpaceAppView(props: SpaceAppViewProps): ReactElement {
    let declaration: AppDeclarationData
    try {
      declaration = readAppDeclaration(app)
    } catch (error) {
      return (
        <div data-slot="space-app-frame">
          <FrameErrorPanel error={publicError(error)} onRetry={() => {}} />
        </div>
      )
    }
    return (
      <SpaceAppFrame
        {...props}
        declaration={declaration}
        render={render}
        viewStyle={viewStyle}
      />
    )
  }
}

/**
 * withViewStyle wraps a defineView component in a build-chosen PluginStyleScope
 * so compiled Tailwind utility classes apply only inside the app's pane.
 */
export function withViewStyle(
  View: (props: SpaceAppViewProps) => ReactElement,
  viewStyle: ViewStyleConfig,
): (props: SpaceAppViewProps) => ReactElement {
  return function StyledSpaceAppView(props: SpaceAppViewProps): ReactElement {
    return (
      <FrameStyleWrapper viewStyle={viewStyle}>
        <View {...props} />
      </FrameStyleWrapper>
    )
  }
}

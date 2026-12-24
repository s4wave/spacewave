import { Suspense, useCallback, useState } from 'react'
import { WebViewErrorBoundary } from '@aptre/bldr-react'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'

import { cn } from '@s4wave/web/style/utils.js'
import { Button } from '@s4wave/web/ui/button.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'
import { InfoCard } from '@s4wave/web/ui/InfoCard.js'
import type { IObjectState } from '@s4wave/sdk/world/object-state.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { SpaceContents } from '@s4wave/sdk/space/contents.js'
import {
  SpacePluginLifecycleState,
  type SpaceContentsState,
} from '@s4wave/sdk/space/space.pb.js'

import type {
  ObjectViewerComponent,
  ObjectViewerComponentProps,
} from './object.js'
import { getObjectKey } from './object.js'
import type { ObjectInfo } from './object.pb.js'
import { ObjectViewerLoadingState } from './ObjectViewerLoadingState.js'
import { SandboxedViewerFrame } from './SandboxedViewerFrame.js'
import { debugViewerComponentID } from './useObjectViewer.js'
import {
  evaluateViewerSandboxPolicy,
  UNTRUSTED_VIEWER,
} from './viewer-sandbox-policy.js'

interface ObjectViewerContentProps {
  objectInfo: ObjectInfo
  worldState: Resource<IWorldState>
  objectState?: IObjectState
  spaceContents?: Resource<SpaceContents>
  typeID: string
  component?: ObjectViewerComponent
  availableComponents?: ObjectViewerComponent[]
  missingComponentID?: string
  onSelectComponent?: (component: ObjectViewerComponent) => void
  standalone?: boolean
}

// noSpaceContents stands in for the Space contents of a viewer outside a Space.
const noSpaceContents: Resource<SpaceContents> = {
  value: null,
  loading: false,
  error: null,
  retry: () => {},
}

// pluginsSettled reports whether no Space plugin runtime is still starting, so
// a viewer it registers would already be listed.
function pluginsSettled(state: SpaceContentsState | null): boolean {
  if (!state?.ready) {
    return false
  }
  return !(state.plugins ?? []).some(
    (plugin) =>
      plugin.state ===
      SpacePluginLifecycleState.SpacePluginLifecycleState_LOADING,
  )
}

// pluginsAwaitingApproval lists the Space plugins that run nothing here until
// this device's person allows a build.
function pluginsAwaitingApproval(state: SpaceContentsState | null): string[] {
  return (state?.plugins ?? [])
    .filter(
      (plugin) =>
        !plugin.loaded && plugin.swap?.state?.case === 'awaitingApproval',
    )
    .map((plugin) => plugin.pluginId ?? '')
}

// MissingViewerCard explains why no viewer is mounted and offers the raw object
// viewer when it is installed. While a Space plugin is still loading, the card
// shows the loading state, since that plugin may register the viewer. When a
// plugin waits for approval instead, the card names it.
function MissingViewerCard({
  objectInfo,
  spaceContents,
  typeID,
  availableComponents,
  missingComponentID,
  onSelectComponent,
}: Pick<
  ObjectViewerContentProps,
  | 'objectInfo'
  | 'spaceContents'
  | 'typeID'
  | 'availableComponents'
  | 'missingComponentID'
  | 'onSelectComponent'
>) {
  const contentsState = useStreamingResource(
    spaceContents ?? noSpaceContents,
    useCallback(
      (contents: SpaceContents, signal: AbortSignal) =>
        contents.watchState({}, signal),
      [],
    ),
    [],
  )
  if (
    spaceContents &&
    !contentsState.error &&
    !pluginsSettled(contentsState.value)
  ) {
    return (
      <ObjectViewerLoadingState what="the Space plugins that open this object" />
    )
  }

  const awaiting = pluginsAwaitingApproval(contentsState.value)
  const objectKey = getObjectKey(objectInfo)
  const debugComponent = availableComponents?.find(
    (candidate) => candidate.componentID === debugViewerComponentID,
  )

  let body
  if (!objectKey) {
    body = <span>No object selected</span>
  } else if (!typeID) {
    body = <span>Object has no type</span>
  } else {
    body = (
      <div className="flex w-full max-w-lg flex-col gap-4 text-left">
        <div className="text-center">
          <h2 className="text-foreground text-sm font-semibold">
            Can't open this object yet
          </h2>
          <p className="mt-1 text-xs leading-relaxed">
            {awaiting.length > 0
              ? `It may need a plugin you haven't allowed on this device: ${awaiting.join(', ')}. You can allow it in the Space settings, under Plugins.`
              : 'No installed viewer handles this object type. You can inspect its object record when the raw viewer is available.'}
          </p>
        </div>
        <InfoCard title="About this object">
          <FactList>
            <FactRow label="Object key" value={objectKey} />
            <FactRow label="Object type" value={typeID} />
          </FactList>
          {missingComponentID && missingComponentID !== typeID ? (
            <p className="text-foreground-alt/60 mt-3 text-xs leading-relaxed">
              Requested viewer unavailable:{' '}
              <span className="font-mono">{missingComponentID}</span>
            </p>
          ) : null}
        </InfoCard>
        {debugComponent ? (
          <div className="flex justify-center">
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => onSelectComponent?.(debugComponent)}
            >
              Open raw object
            </Button>
          </div>
        ) : (
          <p className="text-center text-xs leading-relaxed">
            No raw object viewer is installed.
          </p>
        )}
      </div>
    )
  }

  return (
    <div className="text-muted-foreground flex h-full items-center justify-center p-3">
      <div className="bg-background-dark border-border flex h-full w-full items-center justify-center rounded-xl border p-6 text-center">
        {body}
      </div>
    </div>
  )
}

// MountedViewer mounts the selected viewer component with the object it shows,
// in a slot that is the size container named pane. A viewer lays out by the
// pane's width and height through the @pane-* variants, since it sits in a grid
// cell the person resizes on both axes. The slot fills its parent, which must
// give it a definite height: a size container ignores its content's size. The
// mount holds the person's approval of the viewer, so its parent keys it by
// viewerIdentity.
function MountedViewer({
  component,
  standalone,
  ...props
}: ObjectViewerComponentProps & {
  component: ObjectViewerComponent
  standalone?: boolean
}) {
  const [approved, setApproved] = useState(false)
  const Component = component.component
  const disablePadding = standalone || component.disablePadding === true
  const origin = component.provenance ?? UNTRUSTED_VIEWER
  const provenance = { ...origin, approved: origin.approved || approved }
  const policy = evaluateViewerSandboxPolicy(provenance)

  return (
    <div
      className={cn(
        'viewer-pane flex h-full w-full flex-col overflow-hidden',
        !disablePadding && 'p-1.25',
      )}
    >
      <WebViewErrorBoundary>
        {policy.mode !== 'trusted-inline' ? (
          <SandboxedViewerFrame
            title={component.name}
            scriptUrl={component.scriptUrl ?? ''}
            provenance={provenance}
            onApprove={() => setApproved(true)}
          />
        ) : (
          <Suspense fallback={<ObjectViewerLoadingState />}>
            <Component {...props} />
          </Suspense>
        )}
      </WebViewErrorBoundary>
    </div>
  )
}

// viewerIdentity names the code a viewer runs: its component ID, the script it
// loads and the plugin it came from. Two viewers may share a component ID.
function viewerIdentity(component: ObjectViewerComponent): string {
  return JSON.stringify([
    component.componentID,
    component.scriptUrl,
    component.provenance?.pluginId,
  ])
}

// ObjectViewerContent mounts the selected viewer, or explains that none is
// available for the object.
export function ObjectViewerContent({
  objectInfo,
  worldState,
  objectState,
  spaceContents,
  typeID,
  component,
  availableComponents,
  missingComponentID,
  onSelectComponent,
  standalone,
}: ObjectViewerContentProps) {
  if (!component) {
    return (
      <MissingViewerCard
        objectInfo={objectInfo}
        spaceContents={spaceContents}
        typeID={typeID}
        availableComponents={availableComponents}
        missingComponentID={missingComponentID}
        onSelectComponent={onSelectComponent}
      />
    )
  }

  // Each viewer gets its own mount, so approving one never approves the next.
  return (
    <MountedViewer
      key={viewerIdentity(component)}
      component={component}
      standalone={standalone}
      objectInfo={objectInfo}
      worldState={worldState}
      objectState={objectState}
      spaceContents={spaceContents}
    />
  )
}

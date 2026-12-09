import React, { createContext, use, useMemo } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { Root } from '@s4wave/sdk/root'
import type { ObjectViewerComponent } from '@s4wave/web/object/object.js'
import { rankViewersByPrecedence } from '@s4wave/web/object/viewer-sandbox-policy.js'
import { ViewerRegistryResourceServiceClient } from '@s4wave/sdk/viewer/registry/registry_srpc.pb.js'
import {
  ViewerSurface,
  WatchViewersRequest,
  WatchViewersResponse,
  ViewerRegistration,
} from '@s4wave/sdk/viewer/registry/registry.pb.js'

import { useDynamicRegistrations } from './useDynamicRegistrations.js'

const emptyViewers: ObjectViewerComponent[] = []

const ViewerRegistryContext =
  createContext<ObjectViewerComponent[]>(emptyViewers)

// ViewerRegistryProviderProps are the props for ViewerRegistryProvider.
interface ViewerRegistryProviderProps {
  staticViewers: ObjectViewerComponent[]
  children: React.ReactNode
}

// ViewerRegistryProvider supplies a static viewer list via context.
// Wrap the app with this provider so useAllViewers() can access the
// static viewers without a direct import of the viewer array module.
export function ViewerRegistryProvider({
  staticViewers,
  children,
}: ViewerRegistryProviderProps) {
  return (
    <ViewerRegistryContext.Provider value={staticViewers}>
      {children}
    </ViewerRegistryContext.Provider>
  )
}

// useStaticViewers returns the static viewers from ViewerRegistryProvider context.
export function useStaticViewers(): ObjectViewerComponent[] {
  return use(ViewerRegistryContext)
}

// useAllViewers returns all viewers: static from context + dynamic from RPC.
export function useAllViewers(
  rootResource: Resource<Root>,
  instanceKey = '',
): ObjectViewerComponent[] {
  const staticViewers = useStaticViewers()
  const dynamicViewers = useDynamicViewers(rootResource, instanceKey)
  return useMemo(
    () => [...staticViewers, ...dynamicViewers],
    [staticViewers, dynamicViewers],
  )
}

const viewerCreateStream = (
  root: Root,
  req: WatchViewersRequest,
  signal: AbortSignal,
) =>
  new ViewerRegistryResourceServiceClient(root.client).WatchViewers(req, signal)

const viewerGetRegs = (resp: WatchViewersResponse | null) =>
  resp?.registrations ?? []

// useDynamicViewers subscribes to the ViewerRegistry RPC and returns
// dynamically registered ObjectViewerComponent entries.
function useDynamicViewers(
  rootResource: Resource<Root>,
  instanceKey = '',
): ObjectViewerComponent[] {
  return useDynamicRegistrations(
    rootResource.value,
    viewerCreateStream,
    { surface: ViewerSurface.WEB, instanceKey },
    WatchViewersRequest.equals,
    WatchViewersResponse.equals,
    viewerGetRegs,
    viewerRegistrationToComponent,
    ViewerRegistration.equals,
  )
}

// getViewersForType filters a viewer list by type ID, returning type-specific
// viewers followed by prefix-matched viewers, then wildcard viewers. An empty
// typeID is a valid input (objects exist in the world graph without a type
// quad). Only wildcard viewers match it.
export function getViewersForType(
  typeID: string,
  viewers: ObjectViewerComponent[],
): ObjectViewerComponent[] {
  const exact: ObjectViewerComponent[] = []
  const prefix: ObjectViewerComponent[] = []
  const wildcard: ObjectViewerComponent[] = []
  for (const v of viewers) {
    if (typeID && v.typeID === typeID) {
      exact.push(v)
    } else if (v.typeID === '*') {
      wildcard.push(v)
    } else if (
      typeID &&
      v.typeID.endsWith('/*') &&
      typeID.startsWith(v.typeID.slice(0, -1))
    ) {
      prefix.push(v)
    }
  }
  return [
    ...rankViewersByPrecedence(exact),
    ...rankViewersByPrecedence(prefix),
    ...rankViewersByPrecedence(wildcard),
  ]
}

// viewerRegistrationToComponent converts a ViewerRegistration to an
// ObjectViewerComponent. The function uses React.lazy to dynamically load the
// viewer module from the script path.
export function viewerRegistrationToComponent(
  reg: ViewerRegistration,
): ObjectViewerComponent | null {
  const componentId = reg.componentId
  const typeId = reg.typeId
  const scriptPath = reg.scriptPath
  if (!componentId || !typeId || !scriptPath) return null

  return {
    componentID: componentId,
    typeID: typeId,
    name: reg.viewerName || typeId,
    category: reg.category || undefined,
    defaultForType: reg.defaultForType || undefined,
    scriptUrl: scriptPath,
    // eslint-disable-next-line react-doctor/no-dynamic-import-path -- Bldr plugin manifests provide viewer module URLs at runtime.
    component: React.lazy(() => import(/* @vite-ignore */ scriptPath)),
  }
}

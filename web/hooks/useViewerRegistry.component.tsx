import type React from 'react'

import type { ObjectViewerComponent } from '@s4wave/web/object/object.js'

import { ViewerRegistryContext } from './viewer-registry.js'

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

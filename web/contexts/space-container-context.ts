import { createContext, use } from 'react'
import type { WatchOrganizationStateResponse } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import type {
  QuorumHealthState,
  SpaceSharingState,
  SpaceState,
} from '@s4wave/sdk/space/space.pb.js'
import type { EngineWorldState } from '@s4wave/sdk/world/engine-state.js'
import type {
  ObjectTypeMetadataById,
  SpaceObjectTargets,
} from '@s4wave/web/space/object-tree.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'

import { SpaceContainerProvider } from './SpaceContainerContext.js'

// NavigateToObjectsFunc navigates to one or more objects in the space.
//
// Navigation is interpreted differently depending on the space state:
//  - Single object: navigate to it
//  - Single object while in a Layout: open in a new tab
//  - Multiple objects: start a temporary local ObjectLayout
//  - Multiple objects while in a Layout: create a new split with a TabSet.
export type NavigateToObjectsFunc = (objectKeys: string[]) => void

export interface SwitchObjectAtCurrentPositionTarget {
  objectKey: string
}

export type SwitchObjectAtCurrentPositionFunc = (
  target: SwitchObjectAtCurrentPositionTarget,
) => void | Promise<void>

// OpenObjectInNewTabFunc opens an object in a new tab of the enclosing
// shell layout, or navigates to it where no shell layout encloses the Space.
export type OpenObjectInNewTabFunc = (objectKey: string) => void

// BuildExportUrlFunc builds the URL for exporting the current space.
export type BuildExportUrlFunc = () => string

export interface SpaceContainerContextValue {
  // spaceId is the space shared object id.
  spaceId: string
  // spaceName is the live human-readable Space name.
  spaceName?: string
  // spaceState is the space state.
  spaceState: SpaceState
  // spaceSharingState is the combined sharing snapshot for the space.
  spaceSharingState?: SpaceSharingState | null
  // quorumHealthState is the live quorum reachability and recovery status.
  quorumHealthState?: QuorumHealthState | null
  // onOpenRecovery opens Space Settings directly to the Recovery section.
  onOpenRecovery?: () => void
  // orgState is the combined organization snapshot for the owning org, if any.
  orgState?: WatchOrganizationStateResponse | null
  // canDeleteObjects is true when the current participant can apply object mutations.
  canDeleteObjects?: boolean
  // spaceWorldResource is the world resource.
  spaceWorldResource: Resource<EngineWorldState>
  // spaceWorld is the world instance.
  spaceWorld: EngineWorldState
  // spaceObjectTargets are the first visible objects for action menus.
  spaceObjectTargets?: SpaceObjectTargets
  // objectTypeMetadataById maps registered object type IDs to their display metadata.
  objectTypeMetadataById?: ObjectTypeMetadataById
  // navigateToRoot navigates to the root of the space.
  navigateToRoot: () => void
  // navigateToObjects is the NavigateToObjectsFunc for the space.
  navigateToObjects: NavigateToObjectsFunc
  // switchObjectAtCurrentPosition replaces the object at the current route position.
  switchObjectAtCurrentPosition?: SwitchObjectAtCurrentPositionFunc
  // openObjectInNewTab opens an object in a new shell tab.
  openObjectInNewTab: OpenObjectInNewTabFunc
  // buildExportUrl builds the export URL for the current space.
  buildExportUrl?: BuildExportUrlFunc
  // objectKey is the current object key being displayed (navigated to).
  objectKey?: string
  // objectPath is the sub-path from the URL after the /-/ delimiter.
  objectPath?: string
  // navigateToSubPath navigates to a sub-path within the current space object.
  navigateToSubPath: (subpath: string) => void
}

// SpaceContainerReactContext holds the active space container context value.
export const SpaceContainerReactContext =
  createContext<SpaceContainerContextValue | null>(null)

function useSpaceContainerContext(): SpaceContainerContextValue {
  const context = use(SpaceContainerReactContext)
  if (!context) {
    throw new Error(
      'SpaceContainer context not found. Wrap component in SpaceContainerContext.Provider.',
    )
  }
  return context
}

// useSpaceContainerContextSafe returns the context value or null if not available.
function useSpaceContainerContextSafe(): SpaceContainerContextValue | null {
  return use(SpaceContainerReactContext)
}

// SpaceContainerContext provides space navigation and state to child components.
export const SpaceContainerContext = {
  Provider: SpaceContainerProvider,
  useContext: useSpaceContainerContext,
  useContextSafe: useSpaceContainerContextSafe,
}

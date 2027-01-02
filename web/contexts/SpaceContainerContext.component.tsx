import { useMemo, type ReactNode } from 'react'

import {
  SpaceContainerReactContext,
  type SpaceContainerContextValue,
} from './space-container-context.js'

export type {
  BuildExportUrlFunc,
  NavigateToObjectsFunc,
  OpenObjectInNewTabFunc,
  SpaceContainerContextValue,
  SwitchObjectAtCurrentPositionFunc,
  SwitchObjectAtCurrentPositionTarget,
} from './space-container-context.js'

// SpaceContainerProvider supplies space navigation and state to child components.
export function SpaceContainerProvider({
  children,
  openObjectInNewTab,
  buildExportUrl,
  navigateToObjects,
  switchObjectAtCurrentPosition,
  navigateToRoot,
  spaceId,
  spaceName,
  spaceState,
  spaceSharingState,
  quorumHealthState,
  onOpenRecovery,
  orgState,
  canDeleteObjects,
  spaceWorldResource,
  spaceWorld,
  spaceObjectTargets,
  objectTypeMetadataById,
  objectKey,
  objectPath,
  navigateToSubPath,
}: SpaceContainerContextValue & { children?: ReactNode }) {
  const contextValue: SpaceContainerContextValue = useMemo(
    () => ({
      openObjectInNewTab,
      buildExportUrl,
      navigateToObjects,
      switchObjectAtCurrentPosition,
      navigateToRoot,
      spaceId,
      spaceName,
      spaceState,
      spaceSharingState,
      quorumHealthState,
      onOpenRecovery,
      orgState,
      canDeleteObjects,
      spaceWorldResource,
      spaceWorld,
      spaceObjectTargets,
      objectTypeMetadataById,
      objectKey,
      objectPath,
      navigateToSubPath,
    }),
    [
      openObjectInNewTab,
      buildExportUrl,
      navigateToObjects,
      switchObjectAtCurrentPosition,
      navigateToRoot,
      spaceId,
      spaceName,
      spaceState,
      spaceSharingState,
      quorumHealthState,
      onOpenRecovery,
      orgState,
      canDeleteObjects,
      spaceWorldResource,
      spaceWorld,
      spaceObjectTargets,
      objectTypeMetadataById,
      objectKey,
      objectPath,
      navigateToSubPath,
    ],
  )

  return (
    <SpaceContainerReactContext.Provider value={contextValue}>
      {children}
    </SpaceContainerReactContext.Provider>
  )
}

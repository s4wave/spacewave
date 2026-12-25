import { useCallback, useMemo } from 'react'

import {
  SharedObjectContext,
  useSessionIndex,
  useSessionNavigate,
} from '@s4wave/web/contexts/resource-contexts.js'
import { useCommand } from '@s4wave/web/command/useCommand.js'
import { CommandSurface } from '@s4wave/sdk/command/command.pb.js'
import { useOpenCommand } from '@s4wave/web/command/command-context.js'
import { useIsTabActive } from '@s4wave/web/contexts/tab-active-context.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useOpenSharedObjectLens } from '@s4wave/app/sobject/details-lens.js'
import { CreateWizardObjectOp } from '@s4wave/sdk/world/wizard/wizard.pb.js'
import { toast } from '@s4wave/web/ui/toast.js'
import type { SubItemsCallback } from '@s4wave/web/command/CommandContext.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import type { ObjectWizard } from '@s4wave/sdk/world/wizard/wizard.pb.js'
import { useExperimentalFeaturesEnabled } from '../experimental-features.js'
import { normalizeObjectWizards } from './object-wizards.js'
import { useListObjectWizards, useObjectWizards } from './useObjectWizards.js'
import { useSpaceCreatesContext, type CreatePlan } from './useSpaceCreates.js'
import {
  buildCreateOpData,
  buildObjectKey,
  buildWizardObjectKey,
} from './create-op-builders.js'
import { CreateWizardObjectOpTypeID } from '@s4wave/sdk/world/wizard/wizard_typeid.pb.js'

interface SpaceCommandsProps {
  canRename: boolean
  canShare: boolean
  onExportSpace: () => void
  onRenameSpace: () => void
  onShareSpace: () => void
}

// createName returns the name a wizard's create gives its object.
function createName(wizard: ObjectWizard): string {
  if (wizard.persistent && wizard.wizardTypeId) {
    return wizard.defaultNamePattern || wizard.displayName || 'Wizard'
  }
  return wizard.defaultNamePattern || wizard.displayName || 'Untitled'
}

// planCreate picks a free key and builds the op that creates the wizard's
// object there, or returns null when the wizard has no create op.
async function planCreate(
  world: IWorldState,
  wizard: ObjectWizard,
  name: string,
): Promise<CreatePlan | null> {
  if (wizard.persistent && wizard.wizardTypeId) {
    const objectKey = await buildWizardObjectKey(world, name)
    const opData = CreateWizardObjectOp.toBinary({
      objectKey,
      wizardTypeId: wizard.wizardTypeId,
      targetTypeId: wizard.typeId ?? '',
      targetKeyPrefix: wizard.keyPrefix ?? '',
      name,
      timestamp: new Date(),
    })
    return {
      name,
      objectKey,
      objectType: wizard.wizardTypeId,
      opId: CreateWizardObjectOpTypeID,
      opData,
      persistent: true,
    }
  }

  if (!wizard.createOpId || !wizard.keyPrefix || !wizard.typeId) return null
  const objectKey = await buildObjectKey(world, wizard.keyPrefix, name)
  return {
    name,
    objectKey,
    objectType: wizard.typeId,
    opId: wizard.createOpId,
    opData: buildCreateOpData(wizard.createOpId, objectKey, name),
    persistent: false,
  }
}

// SpaceCommands registers space-scoped commands and returns null (no UI).
export function SpaceCommands({
  canRename,
  canShare,
  onExportSpace,
  onRenameSpace,
  onShareSpace,
}: SpaceCommandsProps) {
  const sharedObjectResource = SharedObjectContext.useContext()
  const sharedObject = useResourceValue(sharedObjectResource)
  const sharedObjectId = sharedObject?.meta.sharedObjectId ?? ''
  const sessionIndex = useSessionIndex()
  const navigateSession = useSessionNavigate()
  const isTabActive = useIsTabActive()
  const openCommand = useOpenCommand()
  const creates = useSpaceCreatesContext()
  const experimentalFeaturesEnabled = useExperimentalFeaturesEnabled()
  const wizardState = useObjectWizards()
  const listWizards = useListObjectWizards()
  const wizards = useMemo(
    () =>
      normalizeObjectWizards(
        wizardState.value?.wizards ?? [],
        experimentalFeaturesEnabled,
      ),
    [experimentalFeaturesEnabled, wizardState.value?.wizards],
  )
  // A wizard registered or released while Create Object is open changes the
  // revision, so the palette reads the list again.
  const wizardsRevision = useMemo(
    () => wizards.map((w) => w.typeId ?? '').join('\n'),
    [wizards],
  )
  // The watch may lag a route transition, so the palette reads a fresh list.
  const loadWizards = useCallback(
    async (signal?: AbortSignal) =>
      normalizeObjectWizards(
        await listWizards(signal),
        experimentalFeaturesEnabled,
      ),
    [experimentalFeaturesEnabled, listWizards],
  )

  const handleCloseSpace = useCallback(() => {
    navigateSession({ path: '' })
  }, [navigateSession])

  const openLens = useOpenSharedObjectLens()

  const handleShareSpace = useCallback(() => {
    if (!canShare || !sharedObjectId) return
    onShareSpace()
  }, [canShare, onShareSpace, sharedObjectId])

  useCommand({
    commandId: 'spacewave.file.close-space',
    label: 'Close Space',
    description: 'Return to the session dashboard',
    menuPath: 'File/Close Space',
    menuGroup: 50,
    menuOrder: 1,
    active: isTabActive,
    enabled: sessionIndex != null,
    handler: handleCloseSpace,
  })

  useCommand({
    commandId: 'spacewave.file.rename-space',
    label: 'Rename Space',
    description: 'Change the display name of this space',
    menuPath: 'File/Rename Space',
    menuGroup: 40,
    menuOrder: 1,
    active: isTabActive,
    enabled: canRename && !!sharedObjectId,
    handler: onRenameSpace,
  })

  useCommand({
    commandId: 'spacewave.share-space',
    label: 'Share Space',
    description: 'Invite people to this space',
    menuPath: 'File/Share Space',
    menuGroup: 40,
    menuOrder: 2,
    active: isTabActive,
    enabled: canShare && !!sharedObjectId,
    handler: handleShareSpace,
  })

  useCommand({
    commandId: 'spacewave.file.export',
    label: 'Export Space',
    description: 'Download all space contents as a zip archive',
    menuPath: 'File/Export Space',
    menuGroup: 40,
    menuOrder: 3,
    active: isTabActive,
    enabled: !!sharedObjectId && sessionIndex != null,
    handler: onExportSpace,
  })

  useCommand({
    commandId: 'spacewave.space.members',
    label: 'Space Members',
    description: 'See who can open this space',
    menuPath: 'View/Space Members',
    menuGroup: 40,
    menuOrder: 1,
    active: isTabActive,
    handler: () => openLens('members'),
  })

  useCommand({
    commandId: 'spacewave.space.settings',
    label: 'Space Settings',
    description: 'Name, sync, storage and export for this space',
    menuPath: 'View/Space Settings',
    menuGroup: 40,
    menuOrder: 2,
    active: isTabActive,
    handler: () => openLens('settings'),
  })

  useCommand({
    commandId: 'spacewave.space.plugins',
    label: 'Space Plugins',
    description: 'See and add plugins for this space',
    menuPath: 'View/Space Plugins',
    menuGroup: 40,
    menuOrder: 3,
    active: isTabActive,
    handler: () => openLens('settings', 'plugins'),
  })

  const createObjectSubItems: SubItemsCallback = useCallback(
    async (query, signal) => {
      if (signal.aborted) return []
      const visibleWizards = await loadWizards(signal)
      if (signal.aborted) return []
      const q = query.toLowerCase()
      return visibleWizards.flatMap((w) => {
        if (
          q &&
          !w.displayName?.toLowerCase().includes(q) &&
          !w.category?.toLowerCase().includes(q) &&
          !w.description?.toLowerCase().includes(q)
        ) {
          return []
        }
        return [
          {
            id: w.typeId ?? '',
            label: w.displayName ?? '',
            description: w.description || w.category,
            iconName: w.iconName,
            experimental: w.experimental || undefined,
          },
        ]
      })
    },
    [loadWizards],
  )

  // createObject resolves the wizard for typeId and hands its create to the
  // open Space, which reports the outcome even if this view unmounts while
  // the Space's world reloads.
  const createObject = useCallback(
    (typeId: string) => {
      const start = async () => {
        let wizard = wizards.find((w) => w.typeId === typeId)
        if (!wizard) {
          wizard = (await loadWizards()).find((w) => w.typeId === typeId)
        }
        if (!wizard) return
        const found = wizard
        const name = createName(found)
        creates.create(name, (world) => planCreate(world, found, name))
      }
      start().catch((err: unknown) => {
        console.error('failed to create object', err)
        toast.error('Could not create the object', {
          description: 'The Space could not finish the change.',
        })
      })
    },
    [creates, wizards, loadWizards],
  )

  const handleCreateObject = useCallback(
    (args: Record<string, string>) => {
      if (args.subItemId) {
        createObject(args.subItemId)
        return
      }
      openCommand('spacewave.create-object')
    },
    [openCommand, createObject],
  )

  useCommand({
    commandId: 'spacewave.create-object',
    label: 'Create Object',
    description: 'Create a new object in this space',
    menuPath: 'File/Create Object',
    menuGroup: 10,
    menuOrder: 0,
    defaultBindings: [
      {
        id: 'default',
        binding: { case: 'combo', value: { combo: 'CmdOrCtrl+N' } },
        surface: CommandSurface.WEB,
      },
    ],
    active: isTabActive,
    hasSubItems: true,
    subItems: createObjectSubItems,
    subItemsRevision: wizardsRevision,
    handler: handleCreateObject,
  })

  return null
}

import { useState } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { SkiffOSWorkspace } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import {
  checkDownloads,
  downloadsFolders,
  downloadsSource,
} from './downloads-pin.js'
import type { DownloadsPicker } from './OfflineDownloads.js'
import {
  useSourcePins,
  useSpaceSources,
  type SourceOption,
} from './project-sources.js'

/**
 * useDownloadsPicker reads what the offline downloads section shows while
 * shown: this Space's importable objects once the OS Config pins a folder
 * or a person chooses one, the saved folder's current root, and the chosen
 * folder's root. The list and the roots are watched while Setup shows: one
 * type index listing per source type and one object root read per run,
 * rerun only after a commit changing what they read; nothing reads while
 * Setup is hidden.
 */
export function useDownloadsPicker(
  worldState: Resource<IWorldState>,
  workspace: SkiffOSWorkspace,
  shown: boolean,
): DownloadsPicker {
  const [choosing, setChoosing] = useState(false)
  const [folder, setFolder] = useState<SourceOption>()
  const pinned = !!(workspace.downloadsSourceKey || workspace.downloadsRevision)
  const sources = useSpaceSources(worldState, shown && (choosing || pinned))
  const saved = shown ? downloadsSource(workspace, sources) : undefined
  const current = useSourcePins(worldState, saved)
  const versions = useSourcePins(worldState, choosing ? folder : undefined)
  return {
    check: checkDownloads(workspace, sources, current),
    choosing,
    onChoosing: (next) => {
      setChoosing(next)
      if (!next) setFolder(undefined)
    },
    folders: downloadsFolders(sources),
    folder,
    onFolder: setFolder,
    versions,
  }
}

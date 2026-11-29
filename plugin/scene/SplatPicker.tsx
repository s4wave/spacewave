import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { UnixFSTypeID } from '@s4wave/sdk/unixfs/type.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { useUnixFSRootHandle } from '@s4wave/web/hooks/useUnixFSHandle.js'

import type { SplatRef } from './scene-viewer-state.js'
import { splatChoices } from './splat-source.js'

// SPLAT_EXTENSIONS are the file names the splat plugin reads: a splat GLB,
// or the tileset a capture's tile Step writes.
const SPLAT_EXTENSIONS = ['.glb', 'tileset.json']

// SplatPickerProps are the World to list and where to report the pick.
export interface SplatPickerProps {
  worldState: Resource<IWorldState>
  onPick: (splat: SplatRef) => void
}

// SplatPicker lists every splat file in the Space's UnixFS objects. It
// lists the UnixFS objects once when it opens and watches each one for splat
// files while it stays open, so a file added meanwhile appears.
export function SplatPicker({ worldState, onPick }: SplatPickerProps) {
  const roots = useStreamingResource(
    worldState,
    async function* (world, signal) {
      yield await world.listObjectsWithType(UnixFSTypeID, signal)
    },
    [],
  )
  if (roots.error) {
    return (
      <p role="alert" className="text-destructive text-sm">
        Could not list files: {roots.error.message}
      </p>
    )
  }
  if (!roots.value) {
    return <p className="text-foreground-alt text-sm">Finding splat files</p>
  }
  if (roots.value.length === 0) {
    return (
      <p className="text-foreground-alt text-sm">
        This Space has no files. Upload a splat .glb to pick it here.
      </p>
    )
  }
  return (
    <ul aria-label="Splat files" className="flex flex-col gap-1 text-sm">
      {roots.value.map((objectKey) => (
        <SplatFiles
          key={objectKey}
          worldState={worldState}
          objectKey={objectKey}
          onPick={onPick}
        />
      ))}
    </ul>
  )
}

// SplatFiles lists the splat files of one UnixFS object while mounted.
function SplatFiles({
  worldState,
  objectKey,
  onPick,
}: SplatPickerProps & { objectKey: string }) {
  const root = useUnixFSRootHandle(worldState, objectKey)
  const files = useStreamingResource(
    root,
    async function* (handle, signal) {
      const paths = new Set<string>()
      for await (const resp of handle.watchFiles(SPLAT_EXTENSIONS, 0, signal)) {
        for (const path of resp.removed ?? []) paths.delete(path)
        for (const path of resp.added ?? []) paths.add(path)
        yield splatChoices(paths)
      }
    },
    [],
  )
  return (
    <>
      {(files.value ?? []).map((path) => (
        <li key={path}>
          <button
            type="button"
            className="hover:bg-background-secondary w-full rounded px-2 py-1 text-left"
            onClick={() => onPick({ objectKey, path })}
          >
            {objectKey}/{path.replace(/^\//, '')}
          </button>
        </li>
      ))}
    </>
  )
}

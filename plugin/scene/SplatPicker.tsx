import { useState } from 'react'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { useUnixFSRootHandle } from '@s4wave/web/hooks/useUnixFSHandle.js'
import { MakeSplatDialog } from '@s4wave/app/scene/MakeSplatDialog.js'
import { SPLAT_FORMATS, sourceKind } from '@s4wave/app/scene/source-kind.js'

import type { SplatRef } from './scene-viewer-state.js'
import { splatChoices } from './splat-source.js'
import { FSNodeTypeID } from '@go/github.com/s4wave/spacewave/db/unixfs/block/fstree_typeid.pb.js'

// SPLAT_EXTENSIONS are the file names the picker lists: a splat GLB or the
// tileset a capture's tile Step writes, which the splat plugin reads, and
// each splat format Make a splat tiles into a tileset.
const SPLAT_EXTENSIONS = ['.glb', 'tileset.json', ...SPLAT_FORMATS]

// SplatFile is a splat file to tile: a UnixFS object and the file's path.
interface SplatFile {
  objectKey: string
  path: string
}

// SplatPickerProps are the World to list and where to report the pick.
export interface SplatPickerProps {
  worldState: Resource<IWorldState>
  onPick: (splat: SplatRef) => void
}

// SplatPicker lists every splat file in the Space's UnixFS objects. It
// lists the UnixFS objects once when it opens and watches each one for splat
// files while it stays open, so a file added meanwhile appears. A GLB or
// tileset is picked; any other splat file opens Make a splat to tile it,
// and its tileset appears here once the run stores it.
export function SplatPicker({ worldState, onPick }: SplatPickerProps) {
  const [tiling, setTiling] = useState<SplatFile | null>(null)
  const roots = useStreamingResource(
    worldState,
    async function* (world, signal) {
      yield await world.listObjectsWithType(FSNodeTypeID, signal)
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
        This Space has no files. Upload a splat file to pick it here.
      </p>
    )
  }
  return (
    <>
      <ul aria-label="Splat files" className="flex flex-col gap-1 text-sm">
        {roots.value.map((objectKey) => (
          <SplatFiles
            key={objectKey}
            worldState={worldState}
            objectKey={objectKey}
            onPick={onPick}
            onTile={setTiling}
          />
        ))}
      </ul>
      {tiling && (
        <MakeSplatDialog
          driveKey={tiling.objectKey}
          path={tiling.path}
          onClose={() => setTiling(null)}
        />
      )}
    </>
  )
}

// SplatFiles lists the splat files of one UnixFS object while mounted.
function SplatFiles({
  worldState,
  objectKey,
  onPick,
  onTile,
}: SplatPickerProps & {
  objectKey: string
  onTile: (file: SplatFile) => void
}) {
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
      {(files.value ?? []).map((path) => {
        const label = `${objectKey}/${path.replace(/^\//, '')}`
        if (sourceKind(path) === 'splat') {
          return (
            <li key={path} className="flex items-center gap-2 px-2 py-1">
              <span className="flex-1">{label}</span>
              <button
                type="button"
                aria-label={`Tile ${label}`}
                className="hover:bg-background-secondary rounded px-2 [@media(pointer:coarse)]:min-h-11"
                onClick={() => onTile({ objectKey, path })}
              >
                Tile…
              </button>
            </li>
          )
        }
        return (
          <li key={path}>
            <button
              type="button"
              className="hover:bg-background-secondary w-full rounded px-2 py-1 text-left"
              onClick={() => onPick({ objectKey, path })}
            >
              {label}
            </button>
          </li>
        )
      })}
    </>
  )
}

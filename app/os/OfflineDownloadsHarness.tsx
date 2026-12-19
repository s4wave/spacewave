import { useState } from 'react'

import type { SkiffOSWorkspace } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'

import {
  checkDownloads,
  downloadsFolders,
  downloadsSource,
} from './downloads-pin.js'
import { OfflineDownloads } from './OfflineDownloads.js'
import type {
  Listing,
  PinOption,
  SourceOption,
  SpaceSource,
} from './project-sources.js'

/** OfflineDownloadsHarnessProps is a Space and an OS Config to edit. */
export interface OfflineDownloadsHarnessProps {
  initial: SkiffOSWorkspace
  // sources is what the Space lists; roots is each folder's current root.
  sources: Listing<SpaceSource>
  roots: Record<string, string>
  editable: boolean
}

// rootListing reads a folder's current root as useSourcePins does.
function rootListing(
  roots: Record<string, string>,
  source: SourceOption | undefined,
): Listing<PinOption> {
  const pin = source ? roots[source.key] : undefined
  return {
    state: 'loaded',
    items: pin ? [{ pin, label: `Current contents, ${pin.slice(0, 12)}` }] : [],
  }
}

/**
 * OfflineDownloadsHarness drives the offline downloads section over an
 * in-memory Space, holding the draft the section edits as the editor's
 * reducer does, and shows the draft as JSON for read-back checks.
 */
export function OfflineDownloadsHarness(p: OfflineDownloadsHarnessProps) {
  const [ws, setWs] = useState(p.initial)
  const [choosing, setChoosing] = useState(false)
  const [folder, setFolder] = useState<SourceOption>()
  const saved = downloadsSource(ws, p.sources)
  return (
    <div className="flex flex-col gap-3 text-xs">
      <OfflineDownloads
        workspace={ws}
        editable={p.editable}
        onChange={setWs}
        picker={{
          check: checkDownloads(ws, p.sources, rootListing(p.roots, saved)),
          choosing,
          onChoosing: (next) => {
            setChoosing(next)
            if (!next) setFolder(undefined)
          },
          folders: downloadsFolders(p.sources),
          folder,
          onFolder: setFolder,
          versions: rootListing(p.roots, choosing ? folder : undefined),
        }}
      />
      <output data-testid="draft" className="hidden">
        {JSON.stringify(ws, (_, v: unknown) =>
          typeof v === 'bigint' ? String(v) : v,
        )}
      </output>
    </div>
  )
}

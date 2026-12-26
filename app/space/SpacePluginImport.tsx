import { useCallback, useState } from 'react'
import { useWatchStateRpc } from '@aptre/bldr-react'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import {
  useSharedObjectBodyMount,
  useSharedObjectMount,
  useSpaceContentsMount,
  useSpaceMount,
} from '@s4wave/app/hooks/useSharedMounts.js'
import { useWatchSpacesList } from '@s4wave/app/system/useSystemStatus.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { cn } from '@s4wave/web/style/utils.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import type { Space } from '@s4wave/sdk/space/space.js'
import {
  SpaceContentsState,
  WatchSpaceContentsStateRequest,
} from '@s4wave/sdk/space/space.pb.js'

import { knownSpacePlugin } from './known-plugins.js'
import { PluginOfferRow } from './PluginOfferRow.js'

interface SourceSpace {
  id: string
  name: string
}

interface SpacePluginImportProps {
  // spaceId is the Space plugins are imported into and is not offered as a
  // source.
  spaceId: string
  installedIds: Set<string>
  pending: string
  onImport: (source: Space, pluginId: string) => void
}

// SpacePluginImport is the last row of the add-plugin card. It lists the
// session's other Spaces and, for the one picked, the plugins it stores that
// this Space has not installed. Adding one copies its builds into this Space
// and installs it.
export function SpacePluginImport({
  spaceId,
  installedIds,
  pending,
  onImport,
}: SpacePluginImportProps) {
  const spacesList = useWatchSpacesList()
  const [sourceId, setSourceId] = useState('')

  const sources: SourceSpace[] = []
  for (const entry of spacesList ?? []) {
    const id = entry.entry?.ref?.providerResourceRef?.id ?? ''
    if (!id || id === spaceId) continue
    sources.push({ id, name: entry.spaceMeta?.name || id })
  }
  if (sources.length === 0) return null
  const source = sources.find((space) => space.id === sourceId)

  return (
    <div className="py-1.5">
      <h3 className="text-foreground-alt px-3.5 py-1.5 text-xs select-none">
        From another Space
      </h3>
      <div className="flex flex-wrap gap-1.5 px-3.5 pb-1.5">
        {sources.map((space) => (
          <button
            key={space.id}
            type="button"
            aria-pressed={space.id === sourceId}
            onClick={() => setSourceId(space.id === sourceId ? '' : space.id)}
            disabled={!!pending}
            className={cn(
              'border-foreground/8 text-foreground-alt hover:border-foreground/16 rounded-md border px-2.5 py-1 text-xs transition-colors',
              'focus-visible:outline-brand focus-visible:outline-2',
              space.id === sourceId && 'border-brand/40 text-foreground',
              !!pending && 'cursor-not-allowed opacity-50',
            )}
          >
            {space.name}
          </button>
        ))}
      </div>
      {source && (
        <SourceSpaceCatalog
          key={source.id}
          source={source}
          installedIds={installedIds}
          pending={pending}
          onImport={onImport}
        />
      )}
    </div>
  )
}

interface SourceSpaceCatalogProps {
  source: SourceSpace
  installedIds: Set<string>
  pending: string
  onImport: (source: Space, pluginId: string) => void
}

// SourceSpaceCatalog mounts the source Space and lists the plugins it stores.
function SourceSpaceCatalog({
  source,
  installedIds,
  pending,
  onImport,
}: SourceSpaceCatalogProps) {
  const sessionResource = SessionContext.useContext()
  const sharedObjectResource = useSharedObjectMount(sessionResource, source.id)
  const bodyResource = useSharedObjectBodyMount(sharedObjectResource)
  const spaceResource = useSpaceMount(bodyResource)
  const sourceSpace = useResourceValue(spaceResource)
  const contentsResource = useSpaceContentsMount(spaceResource)
  const contents = useResourceValue(contentsResource)
  const contentsState = useWatchStateRpc(
    useCallback(
      (req: WatchSpaceContentsStateRequest, signal: AbortSignal) =>
        contents?.watchState(req, signal) ?? null,
      [contents],
    ),
    {},
    WatchSpaceContentsStateRequest.equals,
    SpaceContentsState.equals,
  )

  const mountError =
    sharedObjectResource.error ??
    bodyResource.error ??
    spaceResource.error ??
    contentsResource.error
  if (mountError) {
    return (
      <p role="alert" className="text-destructive px-3.5 py-1.5 text-xs">
        Couldn't open {source.name}: {mountError.message}
      </p>
    )
  }
  if (!sourceSpace || !contentsState) {
    return (
      <p
        role="status"
        className="text-foreground-alt flex items-center gap-1.5 px-3.5 py-1.5 text-xs"
      >
        <Spinner size="sm" />
        Reading the plugins in {source.name}
      </p>
    )
  }

  const plugins = (contentsState.availablePlugins ?? []).filter(
    (plugin) => plugin.pluginId && !installedIds.has(plugin.pluginId),
  )
  if (plugins.length === 0) {
    return (
      <p className="text-foreground-alt/60 px-3.5 py-1.5 text-xs">
        {source.name} has no plugin builds this Space lacks.
      </p>
    )
  }

  return (
    <>
      {plugins.map((plugin) => {
        const id = plugin.pluginId ?? ''
        const meta = knownSpacePlugin(id)
        return (
          <PluginOfferRow
            permissionSummary="Asks before running"
            key={id}
            name={meta.name}
            description={plugin.description || meta.description}
            revision={plugin.revision ?? ''}
            icon={meta.icon}
            adding={pending === id}
            disabled={!!pending}
            onAdd={() => onImport(sourceSpace, id)}
          />
        )
      })}
    </>
  )
}

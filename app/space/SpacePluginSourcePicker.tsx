import { useMemo, type ReactNode } from 'react'
import { LuFolder } from 'react-icons/lu'

import type { PluginChoice } from './plugin-choices.js'
import { partitionPluginSources } from './space-plugin-sources.js'
import {
  SpacePluginPicker,
  type PluginPickerWords,
} from './SpacePluginPicker.js'

const words: PluginPickerWords = {
  filter: 'Filter source folders',
  one: 'folder',
  many: 'folders',
  hidden: 'system',
  empty: 'No source folders in this Space yet.',
}

export interface SpacePluginSourcePickerProps {
  label: string
  value: string
  sources: readonly string[]
  placeholder: string
  disabled: boolean
  onChange: (value: string) => void
  children?: ReactNode
}

/**
 * SpacePluginSourcePicker lets a person search and pick a Space source folder.
 * Internal system namespaces (such as glados caches and git-lfs) stay hidden
 * unless explicitly toggled on.
 */
export function SpacePluginSourcePicker({
  sources,
  ...props
}: SpacePluginSourcePickerProps) {
  const { folders, systemFolders } = useMemo(() => {
    const groups = partitionPluginSources(sources)
    return {
      folders: groups.folders.map(folderChoice),
      systemFolders: groups.systemFolders.map(folderChoice),
    }
  }, [sources])
  return (
    <SpacePluginPicker
      {...props}
      shown={folders}
      hidden={systemFolders}
      words={words}
      icon={LuFolder}
    />
  )
}

/** folderChoice names a source folder by its key. */
function folderChoice(key: string): PluginChoice {
  return { key, label: key }
}

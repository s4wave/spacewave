import React from 'react'
import {
  LuBox,
  LuClapperboard,
  LuMonitor,
  LuNotebookPen,
  LuPuzzle,
} from 'react-icons/lu'

// KnownSpacePlugin describes a plugin the app can suggest installing into a
// Space by manifest ID.
export interface KnownSpacePlugin {
  // id is the plugin manifest ID stored in SpaceSettings.pluginIds.
  id: string
  // name is the human-readable plugin name.
  name: string
  // description is a short summary of what the plugin adds.
  description: string
  // icon renders beside the plugin name in the picker.
  icon: React.ComponentType<{ className?: string }>
}

// KNOWN_SPACE_PLUGINS is the curated presentation metadata (name, icon, fallback
// description) for plugin manifest IDs the app recognizes. The browsable catalog
// itself is streamed from the backend as SpaceContentsState.availablePlugins.
// The table supplies display polish for those entries and stands in as the
// browsable set until the catalog has synced.
export const KNOWN_SPACE_PLUGINS: readonly KnownSpacePlugin[] = [
  {
    id: 'spacewave-notes',
    name: 'Notes',
    description: 'Markdown notebooks, blogs, and documentation objects',
    icon: LuNotebookPen,
  },
  {
    id: 'spacewave-v86',
    name: 'x86 VM',
    description: 'x86 virtual machine that runs in the browser',
    icon: LuMonitor,
  },
  {
    id: 'spacewave-scene',
    name: 'Scenes',
    description: '3D views of room splats',
    icon: LuBox,
  },
  {
    id: 'spacewave-timeline',
    name: 'Timelines',
    description: 'Show timelines of audio, motion, and control cues',
    icon: LuClapperboard,
  },
] as const

// knownSpacePlugin returns the catalog entry for a manifest ID, or a generic
// fallback entry when the ID is not in the curated set.
export function knownSpacePlugin(id: string): KnownSpacePlugin {
  return (
    KNOWN_SPACE_PLUGINS.find((plugin) => plugin.id === id) ?? {
      id,
      name: id,
      description: '',
      icon: LuPuzzle,
    }
  )
}

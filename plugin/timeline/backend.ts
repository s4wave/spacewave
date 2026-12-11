import { defineViewerPlugin } from '../../sdk/plugin/viewer-plugin.js'
import {
  CreateTimelineOpTypeID,
  TimelineTypeID,
} from '../../sdk/timeline/timeline_typeid.pb.js'

// The Timeline plugin serves the Timeline viewer and the wizard that creates
// an empty Timeline, so a Space without the plugin offers neither.
export default defineViewerPlugin(
  [
    {
      typeId: TimelineTypeID,
      viewerName: 'Timeline',
      componentId: 'timeline/viewer',
      entry: 'plugin/timeline/TimelineViewer.tsx',
      defaultForType: true,
    },
  ],
  [
    {
      typeId: TimelineTypeID,
      displayName: 'Timeline',
      description: 'A show timeline of audio, motion, and control cues',
      category: 'Content',
      iconName: 'LuClapperboard',
      createOpId: CreateTimelineOpTypeID,
      defaultNamePattern: 'Timeline',
      keyPrefix: 'timeline/',
    },
  ],
)

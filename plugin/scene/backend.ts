import { defineViewerPlugin } from '../../sdk/plugin/viewer-plugin.js'
import {
  CreateSceneOpTypeID,
  SceneTypeID,
} from '../../sdk/scene/scene_typeid.pb.js'

// The Scene plugin serves the Scene viewer and the wizard that creates an
// empty Scene, so a Space without the plugin offers neither.
export default defineViewerPlugin(
  [
    {
      typeId: SceneTypeID,
      viewerName: 'Scene',
      componentId: 'scene/viewer',
      entry: 'plugin/scene/SceneViewer.tsx',
      defaultForType: true,
    },
  ],
  [
    {
      typeId: SceneTypeID,
      displayName: 'Scene',
      description: 'A 3D view of a room splat',
      category: 'Content',
      iconName: 'box',
      createOpId: CreateSceneOpTypeID,
      defaultNamePattern: 'Scene',
      keyPrefix: 'scene/',
    },
  ],
)

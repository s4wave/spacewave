import type { BackendEntrypointFunc } from '@aptre/bldr-sdk'

import { definePlugin as defineSyncPlugin } from '../sync/plugin.js'
import { readAppDeclaration } from './index.js'

/**
 * defineAppPlugin adapts a chained Space app declaration into a Bldr backend
 * entrypoint registering the app's object type, quickstart, and viewer.
 */
export function defineAppPlugin(
  app: { readonly id: string },
  viewerEntry: string,
): BackendEntrypointFunc {
  const declaration = readAppDeclaration(app)
  const { options, createSpec } = declaration
  return defineSyncPlugin({
    app: declaration.toAppDefinition(),
    displayName: options.title,
    description: options.description,
    iconName: options.icon,
    quickstart: createSpec
      ? {
          objectKey: createSpec.key,
          initial: createSpec.seed
            ? { kind: 'mutate', name: createSpec.seed, input: null }
            : undefined,
        }
      : undefined,
    viewer: {
      entry: viewerEntry,
      componentId: options.id,
    },
  })
}

import { describe, expect, it } from 'vitest'
import { keysWorld } from '@s4wave/web/test/world-query.js'
import { CreateComputersDashboardOp } from '@s4wave/sdk/device/device.pb.js'
import { CreateSceneOp } from '@s4wave/sdk/scene/scene.pb.js'
import { CreateTimelineOp } from '@s4wave/sdk/timeline/timeline.pb.js'
import { CreateTimelineOpTypeID } from '@s4wave/sdk/timeline/timeline_typeid.pb.js'
import { ClusterCreateOp } from '@go/github.com/s4wave/spacewave/forge/cluster/cluster.pb.js'
import { CreateObjectOpArgs } from '@s4wave/sdk/world/wizard/wizard.pb.js'
import { CreateDashboardOp } from '@s4wave/sdk/prom/prom.pb.js'
import { CreateDashboardOpTypeID } from '@s4wave/sdk/prom/prom_typeid.pb.js'

import {
  buildCreateOpData,
  buildRequestedObjectKey,
  buildObjectKey,
  buildWizardObjectKey,
} from './create-op-builders.js'

describe('buildObjectKey', () => {
  it('preserves the established numbered convention for non-Forge callers', async () => {
    expect(await buildObjectKey(keysWorld([]), 'canvas/', 'Canvas')).toBe(
      'canvas-1',
    )
    expect(
      await buildObjectKey(
        keysWorld(['canvas-1', 'canvas-2', 'canvas-3', 'canvas-x']),
        'canvas/',
        'Canvas',
      ),
    ).toBe('canvas-4')
    expect(await buildObjectKey(keysWorld([]), 'object-layout/', '')).toBe(
      'object-layout-1',
    )
  })

  it('uses the wizard prefix without coupling to the wizard type id', async () => {
    expect(await buildWizardObjectKey(keysWorld([]), 'Git Repository')).toBe(
      'wizard/git-repository-1',
    )
    expect(
      await buildWizardObjectKey(
        keysWorld(['wizard/git-repository-1']),
        'Git Repository',
      ),
    ).toBe('wizard/git-repository-2')
  })
})

describe('buildRequestedObjectKey', () => {
  it('uses the normalized requested key when it is free', async () => {
    expect(
      await buildRequestedObjectKey(
        keysWorld([]),
        'forge/cluster/',
        'cluster-1',
      ),
    ).toBe('cluster-1')
    expect(
      await buildRequestedObjectKey(keysWorld([]), 'forge/job/', 'Build Job'),
    ).toBe('build-job')
  })

  it('numbers only a colliding bare key and tolerates historical numbered keys', async () => {
    expect(
      await buildRequestedObjectKey(
        keysWorld(['cluster', 'cluster-1', 'cluster-2']),
        'forge/cluster/',
        'cluster',
      ),
    ).toBe('cluster-3')
  })

  it('does not confuse hierarchical graph keys with the bare create key', async () => {
    expect(
      await buildRequestedObjectKey(
        keysWorld(['forge/task/compile']),
        'forge/task/',
        'compile',
      ),
    ).toBe('compile')
  })
})

describe('buildCreateOpData', () => {
  it('encodes a built-in create op in its own message', () => {
    const data = buildCreateOpData(
      'spacewave/computers/create',
      'computers/home',
      'Home',
    )
    const op = CreateComputersDashboardOp.fromBinary(data)
    expect(op.objectKey).toBe('computers/home')
    expect(op.name).toBe('Home')
  })

  it('gives a new Cluster the keys of the session that creates it', () => {
    const data = buildCreateOpData(
      'forge/cluster/create',
      'forge/cluster/main',
      'main',
      undefined,
      { bundleSignature: new Uint8Array([7]) },
    )
    const op = ClusterCreateOp.fromBinary(data)
    expect(op.clusterKey).toBe('forge/cluster/main')
    expect(op.keyBundle?.bundleSignature).toEqual(new Uint8Array([7]))
  })

  it('sends a plugin create op the shared args its message decodes', () => {
    const configData = new Uint8Array([1, 2, 3])
    const data = buildCreateOpData(
      'spacewave/scene/create',
      'scene/lobby-1',
      'Lobby',
      configData,
    )
    const args = CreateObjectOpArgs.fromBinary(data)
    expect(args.objectKey).toBe('scene/lobby-1')
    expect(args.name).toBe('Lobby')
    expect(args.timestamp).toBeDefined()
    expect(args.configData).toEqual(configData)

    // The Scenes plugin decodes the same bytes as its own create op.
    const scene = CreateSceneOp.fromBinary(data)
    expect(scene.objectKey).toBe('scene/lobby-1')
    expect(scene.name).toBe('Lobby')
  })

  it('sends the Dashboard create op the flat key the create menu builds', async () => {
    // The create menu names the Dashboard with buildObjectKey under the
    // wizard's prefix and default name, as SpaceCommands does.
    const objectKey = await buildObjectKey(
      keysWorld(['metrics-1']),
      'prom/dashboard/',
      'metrics',
    )
    expect(objectKey).toBe('metrics-2')

    // The op decodes that key and name; its Validate accepts flat keys.
    const data = buildCreateOpData(
      CreateDashboardOpTypeID,
      objectKey,
      'metrics',
    )
    const op = CreateDashboardOp.fromBinary(data)
    expect(op.objectKey).toBe('metrics-2')
    expect(op.name).toBe('metrics')
  })

  it('builds a Timeline create op with a timebase its validation accepts', () => {
    const data = buildCreateOpData(
      CreateTimelineOpTypeID,
      'timeline/show-1',
      'Show',
    )
    const op = CreateTimelineOp.fromBinary(data)
    expect(op.objectKey).toBe('timeline/show-1')
    expect(op.name).toBe('Show')
    expect(op.timebase).toEqual({ fpsNum: 30, fpsDen: 1 })
    expect(op.timestamp).toBeDefined()
  })
})

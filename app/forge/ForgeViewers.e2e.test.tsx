import { afterEach, describe, expect, it, vi } from 'vitest'
import { page } from 'vitest/browser'
import { render } from 'vitest-browser-react'
import type { ComponentType } from 'react'

import { resourceOf } from '@aptre/bldr-sdk/hooks/index.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'

import { ForgeClusterViewer } from './ForgeClusterViewer.js'
import { ForgeDashboardViewer } from './ForgeDashboardViewer.js'
import { ForgeExecutionViewer } from './ForgeExecutionViewer.js'
import { ForgeJobViewer } from './ForgeJobViewer.js'
import { ForgePassViewer } from './ForgePassViewer.js'
import { ForgeTaskViewer } from './ForgeTaskViewer.js'
import { ForgeWorkerViewer } from './ForgeWorkerViewer.js'

// This file renders each Forge viewer with a realistic graph in a real
// browser, at a desktop and a phone pane, for the surface review. Every
// hook that reads the World answers from the fixture below.

const fx = vi.hoisted(() => {
  const now = Date.now()
  // ago is a time the given minutes before now.
  const ago = (min: number) => new Date(now - min * 60_000)
  const job = 'plugin-builds/063ad88d-2f4b-4c1e-9a7f-3b2d1e0c9f11'
  const peer = '12D3KooWQf8bJ3rXk2p9mVdE7sTn4yHc6LbN1aZx5wRu'
  const worker = 'forge/worker/laptop'
  const cluster = 'forge/cluster/builds'
  const log = Array.from({ length: 40 }, (_, i) => ({
    timestamp: new Date(now - (40 - i) * 2000),
    level: i === 31 ? 'warn' : i === 39 ? 'error' : 'info',
    message:
      i === 31
        ? 'retrying fetch of module cache'
        : i === 39
          ? 'go build: exit status 2'
          : `compiled package ${i} of 38 in ${12 + i}ms`,
  }))
  const failed = {
    success: false,
    failError: 'go build ./plugin/...: exit status 2',
  }

  // blocks are each object's block, by object key.
  const blocks: Record<string, unknown> = {
    [job]: {
      jobState: 3,
      timestamp: ago(41),
      result: failed,
      placement: { workerObjectKey: worker, peerId: peer },
    },
    'forge/job/docs': {
      jobState: 2,
      timestamp: ago(3),
      placement: { workerObjectKey: worker, peerId: peer },
    },
    'forge/task/build': {
      name: 'Build plugin',
      taskState: 4,
      passNonce: 2n,
      timestamp: ago(40),
      result: failed,
      replicas: 1,
      placement: { workerObjectKey: worker, peerId: peer },
      valueSet: {
        inputs: [
          { name: 'source', worldObjectRef: { objectKey: 'git/plugin' } },
        ],
        outputs: [],
      },
    },
    'forge/pass/build-2': {
      passNonce: 2n,
      passState: 4,
      replicas: 1,
      timestamp: ago(35),
      result: failed,
      execStates: [{}],
      peerId: peer,
    },
    'forge/execution/build-2a': {
      executionState: 2,
      peerId: peer,
      timestamp: ago(4),
      logEntries: log.slice(0, 30),
      placement: { workerObjectKey: worker, peerId: peer },
      valueSet: { inputs: [{ name: 'source' }], outputs: [] },
    },
    [worker]: { name: 'Laptop worker' },
    [cluster]: { name: 'Plugin builds', peerId: peer },
  }

  // sets are each link set, by origin key.
  const sets: Record<string, [string, unknown][]> = {
    [job]: [
      [
        'forge/task/fetch',
        {
          name: 'Fetch sources',
          taskState: 4,
          result: { success: true },
          timestamp: ago(41),
        },
      ],
      ['forge/task/build', blocks['forge/task/build']],
      [
        'forge/task/publish',
        {
          name: 'Publish bundle',
          taskState: 4,
          result: { canceled: true },
          timestamp: ago(30),
        },
      ],
    ],
    'forge/job/docs': [
      [
        'forge/task/docs',
        { name: 'Render docs', taskState: 2, passNonce: 1n, timestamp: ago(3) },
      ],
    ],
    'forge/task/docs': [
      [
        'forge/pass/docs-1',
        {
          passNonce: 1n,
          passState: 2,
          replicas: 1,
          timestamp: ago(3),
          execStates: [{}],
        },
      ],
    ],
    'forge/pass/docs-1': [
      [
        'forge/execution/docs-1a',
        {
          executionState: 2,
          peerId: peer,
          timestamp: ago(3),
          logEntries: log.slice(0, 18),
        },
      ],
    ],
    'forge/task/build': [
      [
        'forge/pass/build-1',
        {
          passNonce: 1n,
          passState: 4,
          replicas: 1,
          timestamp: ago(39),
          result: { success: false, failError: 'lease expired' },
          execStates: [{}],
        },
      ],
      ['forge/pass/build-2', blocks['forge/pass/build-2']],
    ],
    'forge/pass/build-2': [
      [
        'forge/execution/build-2a',
        {
          executionState: 3,
          peerId: peer,
          timestamp: ago(35),
          result: failed,
          logEntries: log,
        },
      ],
    ],
  }

  // links are each reverse link, by object key.
  const links: Record<string, { objectKey: string; typeId: string }[]> = {
    [job]: [{ objectKey: cluster, typeId: 'forge/cluster' }],
    'forge/job/docs': [{ objectKey: cluster, typeId: 'forge/cluster' }],
    'forge/task/build': [{ objectKey: job, typeId: 'forge/job' }],
    'forge/pass/build-2': [
      { objectKey: 'forge/task/build', typeId: 'forge/task' },
    ],
    'forge/execution/build-2a': [
      { objectKey: 'forge/pass/build-2', typeId: 'forge/pass' },
    ],
    [worker]: [{ objectKey: cluster, typeId: 'forge/cluster' }],
  }

  const snapshot = {
    jobs: [
      { objectKey: job, clusterKey: cluster, data: blocks[job] },
      {
        objectKey: 'forge/job/docs',
        clusterKey: cluster,
        data: blocks['forge/job/docs'],
      },
      {
        objectKey: 'forge/job/release',
        clusterKey: cluster,
        data: { jobState: 1, timestamp: ago(1) },
      },
    ],
    tasks: [
      ...sets[job].map(([objectKey, data]) => ({
        objectKey,
        jobKey: job,
        data,
      })),
      {
        objectKey: 'forge/task/docs',
        jobKey: 'forge/job/docs',
        data: sets['forge/job/docs'][0][1],
      },
    ],
    passes: [],
    executions: [
      {
        objectKey: 'forge/execution/docs-1a',
        clusterKey: cluster,
        jobKey: 'forge/job/docs',
        taskKey: 'forge/task/docs',
        passKey: 'forge/pass/docs-1',
        workerKey: worker,
        data: sets['forge/pass/docs-1'][0][1],
      },
      {
        objectKey: 'forge/execution/build-2a',
        clusterKey: cluster,
        jobKey: job,
        taskKey: 'forge/task/build',
        passKey: 'forge/pass/build-2',
        workerKey: worker,
        data: sets['forge/pass/build-2'][0][1],
      },
    ],
    workers: [
      {
        objectKey: worker,
        clusterKeys: [cluster],
        keypairKeys: [],
        peerIds: [peer],
        data: { name: 'Laptop worker' },
      },
      {
        objectKey: 'forge/worker/ci',
        clusterKeys: [cluster],
        keypairKeys: [],
        peerIds: [],
        data: { name: 'CI worker' },
      },
    ],
  }

  const dashboard = {
    entities: [
      { objectKey: job, typeId: 'forge/job' },
      { objectKey: 'forge/job/docs', typeId: 'forge/job' },
      { objectKey: cluster, typeId: 'forge/cluster' },
      { objectKey: worker, typeId: 'forge/worker' },
      { objectKey: 'forge/worker/ci', typeId: 'forge/worker' },
    ],
    entries: [
      {
        id: '1',
        objectKey: 'forge/task/docs',
        typeId: 'forge/task',
        title: 'Render docs is running',
        detail: 'Docs job, pass 1',
        timestamp: ago(3),
        active: true,
      },
      {
        id: '2',
        objectKey: 'forge/task/build',
        typeId: 'forge/task',
        title: 'Build plugin failed',
        detail: 'go build ./plugin/...: exit status 2',
        timestamp: ago(35),
      },
      {
        id: '3',
        objectKey: job,
        typeId: 'forge/job',
        title: 'Plugin build started',
        detail: job,
        timestamp: ago(41),
      },
      {
        id: '4',
        objectKey: worker,
        typeId: 'forge/worker',
        title: 'Laptop worker joined Plugin builds',
        detail: worker,
        timestamp: ago(60 * 26),
      },
    ],
    bindings: [
      { objectKey: worker, typeId: 'forge/worker', approved: true },
      { objectKey: 'forge/worker/ci', typeId: 'forge/worker', approved: false },
    ],
  }

  return { blocks, sets, links, snapshot, dashboard, current: { key: '' } }
})

// set is a read link set holding rows.
function set(rows: [string, unknown][]) {
  return resourceOf({
    value: {
      seqno: 1n,
      keys: rows.map(([k]) => k),
      rows: new Map(rows.map(([k, value]) => [k, { value }])),
      complete: true,
    },
    loading: false,
    error: null,
    retry: () => {},
  })
}

vi.mock('@s4wave/web/forge/useForgeBlockData.js', () => ({
  useForgeBlock: () => ({
    value: fx.blocks[fx.current.key] ?? null,
    loading: false,
    error: null,
    retry: () => {},
  }),
  useForgeBlockData: () => ({ name: 'Forge' }),
}))

vi.mock('@s4wave/web/hooks/useEntitySet.js', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useEntitySet: (_w: unknown, q: { origin: string }) =>
    set(fx.sets[q.origin] ?? []),
}))

vi.mock('@s4wave/web/forge/useForgeLinkedEntities.js', () => ({
  useForgeLinkedEntities: (_w: unknown, key: string) => ({
    entities: fx.links[key] ?? [],
    loading: false,
  }),
}))

vi.mock('./useForgeClusterSnapshot.js', () => ({
  useForgeClusterSnapshot: () => ({
    snapshot: fx.snapshot,
    loading: false,
    error: null,
    retry: () => {},
  }),
}))

vi.mock('./useForgeTaskDependencyGraph.js', () => ({
  useForgeTaskDependencyGraph: () => ({
    edges: [
      { from: 'forge/task/fetch', to: 'forge/task/build', kind: 'depends' },
      { from: 'forge/task/build', to: 'forge/task/publish', kind: 'depends' },
    ],
    loading: false,
  }),
}))

vi.mock('./useForgeDashboardActivity.js', () => ({
  useForgeDashboardWork: () => ({
    members: set([]),
    entities: fx.dashboard.entities,
    entries: fx.dashboard.entries,
  }),
}))

vi.mock('../space/useVisibleObjectWizardTypeSet.js', () => ({
  useVisibleObjectWizardTypeSet: () =>
    new Set(['forge/job', 'forge/task', 'forge/cluster']),
}))

vi.mock('@aptre/bldr-sdk/hooks/useResource.js', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useResourceValue: () => ({ setProcessBinding: () => Promise.resolve() }),
}))

vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: () => ({
    value: { processBindings: fx.dashboard.bindings },
    loading: false,
    error: null,
    retry: () => {},
  }),
}))

// cases are each viewer and the object it shows.
const cases: [
  string,
  ComponentType<ObjectViewerComponentProps>,
  string,
  string,
][] = [
  [
    'job-failed',
    ForgeJobViewer,
    'plugin-builds/063ad88d-2f4b-4c1e-9a7f-3b2d1e0c9f11',
    'forge/job',
  ],
  ['job-running', ForgeJobViewer, 'forge/job/docs', 'forge/job'],
  ['task-failed', ForgeTaskViewer, 'forge/task/build', 'forge/task'],
  ['pass-failed', ForgePassViewer, 'forge/pass/build-2', 'forge/pass'],
  [
    'execution-running',
    ForgeExecutionViewer,
    'forge/execution/build-2a',
    'forge/execution',
  ],
  ['worker', ForgeWorkerViewer, 'forge/worker/laptop', 'forge/worker'],
  ['cluster', ForgeClusterViewer, 'forge/cluster/builds', 'forge/cluster'],
  [
    'dashboard',
    ForgeDashboardViewer,
    'forge/dashboard',
    'spacewave/forge/dashboard',
  ],
]

const world = { listObjectsWithType: () => Promise.resolve([]) }

describe('Forge viewers', () => {
  afterEach(() => page.viewport(1280, 800))

  it.each(cases)('draws %s', async (name, Viewer, objectKey, objectType) => {
    fx.current.key = objectKey
    for (const [width, height] of [
      [1280, 800],
      [390, 844],
    ]) {
      await page.viewport(width, height)
      const view = await render(
        <SpaceContainerContext.Provider
          spaceId="space-1"
          spaceState={{ ready: true }}
          spaceWorldResource={{
            value: world as never,
            loading: false,
            error: null,
            retry: () => {},
          }}
          spaceWorld={world as never}
          navigateToRoot={() => {}}
          navigateToObjects={() => {}}
          openObjectInNewTab={() => {}}
          navigateToSubPath={() => {}}
        >
          <div className="viewer-pane h-dvh w-full">
            <Viewer
              objectInfo={{
                info: {
                  case: 'worldObjectInfo',
                  value: { objectKey, objectType },
                },
              }}
              worldState={resourceOf({
                value: world as never,
                loading: false,
                error: null,
                retry: () => {},
              })}
              objectState={{} as never}
            />
          </div>
        </SpaceContainerContext.Provider>,
      )
      await expect.element(page.getByRole('banner')).toBeVisible()
      expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(width)
      await page.screenshot({
        path: `__screenshots__/forge-viewers/${name}-${width}.png`,
      })
      await view.unmount()
    }
  })
})

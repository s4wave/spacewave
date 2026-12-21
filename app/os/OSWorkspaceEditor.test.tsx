import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { pushable, type Pushable } from 'it-pushable'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import {
  BuildMode,
  InvalidationReason,
  PreviewAction,
  RunPhase,
  type BuildPreview,
  type BuildRunSnapshot,
  type CancelBuildRunRequest,
  type InspectArtifactTreeRequest,
  type PlanBuildRequest,
  type PromoteArtifactRequest,
  type StartBuildRequest,
  type WatchBuildRunRequest,
} from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'
import type { OSBuildService } from '@go/github.com/s4wave/spacewave/os/build/service/service_srpc.pb.js'
import {
  SourceSlot,
  type ApplyProviderSelectionRequest,
  type ApplyProviderSelectionResponse,
  type InspectWorkspaceSourcesResponse,
  type PreviewProviderChangeRequest,
  type PreviewProviderChangeResponse,
} from '@go/github.com/s4wave/spacewave/os/sources/service/service.pb.js'
import type { OSSourcesService } from '@go/github.com/s4wave/spacewave/os/sources/service/service_srpc.pb.js'
import type {
  ImportProjectRequest,
  ImportProjectResponse,
  PreviewLayersRequest,
  ResolveDraftRequest,
  SaveDraftRequest,
} from '@go/github.com/s4wave/spacewave/os/workspace/authoring.pb.js'
import type { WorkspaceAuthoringService } from '@go/github.com/s4wave/spacewave/os/workspace/authoring_srpc.pb.js'
import {
  KernelConfigMode,
  SystemSourceMode,
  SystemSourceProviderKind,
  type SkiffOSWorkspace,
} from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import {
  atom,
  StateNamespaceContext,
  type StateNamespace,
} from '@s4wave/web/state/persist-store.js'

import { OSAuthoringContext } from './os-authoring-context.js'
import { OSBuildContext } from './os-build-context.js'
import { OSHostContext, type OSHostState } from './os-host-context.js'
import { OSSourcesContext } from './os-sources-context.js'
import type { EditorAccess } from './editor-access.js'
import {
  available,
  linuxCatalog,
  previewPlan,
  resolved,
  saved,
} from './os-editor-fixtures.js'
import { OSWorkspaceEditor } from './OSWorkspaceViewer.js'

// The World holds savedValue; a test sets it before rendering.
let savedValue: SkiffOSWorkspace | null = null
vi.mock('@s4wave/web/sync/useObjectQuery.js', () => ({
  useObjectQuery: () => ({ value: savedValue, loading: false, error: null }),
}))

const sha = '0123456789abcdef0123456789abcdef01234567'
vi.mock('./project-sources.js', () => {
  const sources = () => ({
    state: 'loaded',
    items: [
      { key: 'fs/dl', kind: 'unixfs' },
      { key: 'git/skiffos', kind: 'repo' },
    ],
  })
  return {
    useProjectSources: sources,
    useSpaceSources: sources,
    useSourcePins: (_w: unknown, source?: { key: string }) =>
      source
        ? {
            state: 'loaded',
            items: [{ pin: sha, label: 'master at 0123456789ab' }],
          }
        : { state: 'loaded', items: [] },
  }
})

// fakeService answers like the authoring bridge, recording each request.
function fakeService(
  importProject: (req: ImportProjectRequest) => ImportProjectResponse,
) {
  const calls = {
    imports: [] as ImportProjectRequest[],
    previews: [] as PreviewLayersRequest[],
    resolves: [] as ResolveDraftRequest[],
    saves: [] as SaveDraftRequest[],
  }
  const svc = {
    ImportProject: async (req: ImportProjectRequest) => {
      calls.imports.push(req)
      return importProject(req)
    },
    PreviewLayers: async (req: PreviewLayersRequest) => {
      calls.previews.push(req)
      return { layerPlan: previewPlan(req.board ?? '', req.layers ?? []) }
    },
    ResolveDraft: async (req: ResolveDraftRequest) => {
      calls.resolves.push(req)
      return { solveState: resolved(req.draftRevision ?? 0n, true) }
    },
    SaveDraft: async (req: SaveDraftRequest) => {
      calls.saves.push(req)
      return { saved: true }
    },
    GetCatalog: async () => ({}),
    WatchAuthoringState: async function* (_req: unknown, signal?: AbortSignal) {
      await new Promise((resolve) => signal?.addEventListener('abort', resolve))
      yield* []
    },
  }
  return { svc: svc as unknown as WorkspaceAuthoringService, calls }
}

function renderEditor(svc: WorkspaceAuthoringService) {
  return render(
    <OSAuthoringContext value={svc}>
      <OSWorkspaceEditor
        workspaceKey="os/workspace/lab"
        worldState={{} as Resource<IWorldState>}
        access="writer"
        onViewObject={() => {}}
      />
    </OSAuthoringContext>,
  )
}

describe('OSWorkspaceEditor', () => {
  afterEach(() => {
    cleanup()
    savedValue = null
  })

  it('starts a new OS Config from a pinned source and saves it', async () => {
    const user = userEvent.setup()
    const { svc, calls } = fakeService((req) => ({
      state: {
        workspaceKey: req.workspaceKey,
        committedRevision: 0n,
        activeDraftRevision: 0n,
        workspace: {
          name: 'lab',
          skiffosSourceKey: 'git/skiffos',
          skiffosRevision: sha,
          sourceMode: SystemSourceMode.SKIFFOS,
        },
      },
      availableLayers: available,
    }))
    renderEditor(svc)

    expect(screen.getByText('Start an OS Config')).toBeTruthy()
    await user.selectOptions(screen.getByLabelText('Source'), 'git/skiffos')
    await user.type(screen.getByLabelText('OS Config name'), 'Lab VM')
    await user.click(screen.getByRole('button', { name: 'Import' }))

    await waitFor(() => expect(calls.imports).toHaveLength(1))
    expect(calls.imports[0]).toEqual({
      workspaceKey: 'os/workspace/lab',
      sourceRoot: `git/skiffos@${sha}`,
      skiffWorkspaceName: 'default',
      sourceMode: SystemSourceMode.SKIFFOS,
    })

    // The import is a draft past the Worker's revision, resolved before Save.
    await waitFor(() => expect(calls.resolves.length).toBeGreaterThan(0))
    expect(calls.resolves[0].draftRevision).toBe(1n)
    expect(calls.resolves[0].workspace?.name).toBe('Lab VM')
    const save = await screen.findAllByRole('button', { name: 'Save' })
    await user.click(save[0])
    await waitFor(() => expect(calls.saves).toHaveLength(1))
    expect(calls.saves[0]).toEqual({
      workspaceKey: 'os/workspace/lab',
      draftRevision: 1n,
      expectedCommittedRevision: 0n,
    })

    // The source's layers are offered once imported.
    expect(screen.getByRole('button', { name: 'Add apps/docker' })).toBeTruthy()
  })

  it('reloads the saved source by its bare key and previews a layer', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const { svc, calls } = fakeService(() => ({
      state: {
        committedRevision: 4n,
        activeDraftRevision: 4n,
        workspace: saved,
      },
      availableLayers: available,
    }))
    renderEditor(svc)

    await waitFor(() => expect(calls.imports).toHaveLength(1))
    expect(calls.imports[0].sourceRoot).toBe('git/skiffos')
    await user.click(
      await screen.findByRole('button', { name: 'Add apps/docker' }),
    )
    await waitFor(() => expect(calls.previews).toHaveLength(1))
    expect(calls.previews[0].layers?.map((l) => l.name)).toEqual([
      'intel/x64',
      'virt/qemu',
      'apps/docker',
    ])
    expect(
      await screen.findByRole('button', { name: 'Apply layers' }),
    ).toBeTruthy()
    // Reloading the saved source makes no draft.
    expect(calls.resolves).toHaveLength(0)
  })

  it('reads back, re-pins, clears and chooses offline downloads after reopening', async () => {
    const user = userEvent.setup()
    // The saved pin is older than the folder's current root, sha.
    const stale = 'cc'.repeat(34)
    savedValue = {
      ...saved,
      downloadsSourceKey: 'fs/dl',
      downloadsRevision: stale,
    }
    const { svc, calls } = fakeService(() => ({
      state: {
        committedRevision: 4n,
        activeDraftRevision: 4n,
        workspace: savedValue ?? {},
      },
      availableLayers: available,
    }))
    renderEditor(svc)

    const section = await screen.findByRole('region', {
      name: 'Offline downloads',
    })
    const inSection = within(section)
    expect(inSection.getByTitle('fs/dl')).toBeTruthy()
    expect(inSection.getByTitle(stale)).toBeTruthy()
    expect(inSection.getByRole('alert').textContent).toContain(
      'changed since it was pinned',
    )
    // lastDraft is the draft the editor last asked the Worker to resolve.
    const lastDraft = () => calls.resolves.at(-1)?.workspace ?? {}
    const keepsOthers = (ws: SkiffOSWorkspace) => {
      expect(ws.skiffosSourceKey).toBe(saved.skiffosSourceKey)
      expect(ws.skiffosRevision).toBe(saved.skiffosRevision)
      expect(ws.layers).toEqual(saved.layers)
    }

    await user.click(
      inSection.getByRole('button', { name: 'Pin current contents' }),
    )
    await waitFor(() => expect(lastDraft().downloadsRevision).toBe(sha))
    expect(lastDraft().downloadsSourceKey).toBe('fs/dl')
    keepsOthers(lastDraft())
    expect(inSection.queryByRole('alert')).toBeNull()

    await user.click(inSection.getByRole('button', { name: 'Clear' }))
    await waitFor(() => expect(lastDraft().downloadsSourceKey ?? '').toBe(''))
    expect(lastDraft().downloadsRevision ?? '').toBe('')
    keepsOthers(lastDraft())
    expect(inSection.getByText(/No offline downloads/)).toBeTruthy()

    await user.click(inSection.getByRole('button', { name: 'Choose folder' }))
    const folders = inSection.getByLabelText('Downloads folder')
    expect([...folders.querySelectorAll('option')].map((o) => o.value)).toEqual(
      ['', 'fs/dl'],
    )
    await user.selectOptions(folders, 'fs/dl')
    await user.click(inSection.getByRole('button', { name: 'Pin this folder' }))
    await waitFor(() => expect(lastDraft().downloadsSourceKey).toBe('fs/dl'))
    expect(lastDraft().downloadsRevision).toBe(sha)
    keepsOthers(lastDraft())

    const save = await screen.findAllByRole('button', { name: 'Save' })
    await user.click(save[0])
    await waitFor(() => expect(calls.saves).toHaveLength(1))
  })

  it('says the Worker cannot import standalone Buildroot yet', async () => {
    const user = userEvent.setup()
    const { svc } = fakeService(() => {
      throw new Error('authoring: import skiffos project: configs dir missing')
    })
    renderEditor(svc)

    await user.click(screen.getByLabelText('Standalone Buildroot'))
    await user.selectOptions(screen.getByLabelText('Source'), 'git/skiffos')
    await user.click(screen.getByRole('button', { name: 'Import' }))
    expect((await screen.findByRole('alert')).textContent).toContain(
      'The Worker cannot import a standalone Buildroot project yet.',
    )
  })
})

// World queries read one key; the build tests read no Space sources.
const deviceKeys = {
  value: ['device/lab'],
  loading: false,
  error: null,
  retry: () => {},
}
vi.mock('@s4wave/web/hooks/useWorldQuery.js', () => ({
  useWorldQuery: () => deviceKeys,
}))

// linkedHost is an OS host choice whose chosen Device is linked.
function linkedHost(key: string, label: string): OSHostState {
  const host = { key, label, peerId: `peer-${key}`, local: false, problem: '' }
  return {
    status: {
      kind: 'ready',
      host,
      connection: { client: {} as never, released: false },
    },
    devices: [host],
    chosen: key,
    choose: () => {},
    retry: () => {},
  }
}
const labHost = linkedHost('device/lab', 'Lab Device')

// snap is a snapshot of run-1 of saved revision 4, whose plan granted the
// images a copy.
function snap(phase: RunPhase, extra?: Partial<BuildRunSnapshot>) {
  return {
    promoteTargets: ['os/workspace/lab/images'],
    runId: 'run-1',
    childSpaceId: 'child-1',
    jobKey: 'job-1',
    workspaceKey: 'os/workspace/lab',
    workspaceRevision: 4n,
    planDigest: 'plan-1',
    deviceKey: 'device/lab',
    phase,
    ...extra,
  } satisfies BuildRunSnapshot
}

const preview: BuildPreview = {
  buildCount: 1,
  reuseCount: 1,
  estimatedDurationKnown: false,
  nodes: [
    {
      name: 'linux',
      version: '6.12.4',
      action: PreviewAction.REUSE,
    },
    {
      name: 'busybox',
      version: '1.37.0',
      action: PreviewAction.BUILD,
      reasons: [InvalidationReason.PATCH_CHANGED],
      whyNeeded: [{ packages: ['rootfs', 'busybox'] }],
    },
  ],
}

// fakeBuild answers like the OS build service. Each watch is a stream the
// test feeds; runs is what ListBuildRuns returns.
function fakeBuild(runs: BuildRunSnapshot[] = []) {
  const calls = {
    lists: 0,
    plans: [] as PlanBuildRequest[],
    starts: [] as StartBuildRequest[],
    watches: [] as WatchBuildRunRequest[],
    cancels: [] as CancelBuildRunRequest[],
    inspects: [] as InspectArtifactTreeRequest[],
    promotes: [] as PromoteArtifactRequest[],
  }
  const streams: Pushable<BuildRunSnapshot>[] = []
  const svc = {
    ListBuildRuns: async () => {
      calls.lists++
      return { runs }
    },
    PlanBuild: async (req: PlanBuildRequest) => {
      calls.plans.push(req)
      return { snapshot: snap(RunPhase.PLANNED, { preview }) }
    },
    StartBuild: async (req: StartBuildRequest) => {
      calls.starts.push(req)
      return { snapshot: snap(RunPhase.RUNNING) }
    },
    WatchBuildRun: (req: WatchBuildRunRequest, signal?: AbortSignal) => {
      calls.watches.push(req)
      const stream = pushable<BuildRunSnapshot>({ objectMode: true })
      signal?.addEventListener('abort', () => stream.end())
      streams.push(stream)
      return stream
    },
    CancelBuildRun: async (req: CancelBuildRunRequest) => {
      calls.cancels.push(req)
      return {}
    },
    InspectArtifactTree: async (req: InspectArtifactTreeRequest) => {
      calls.inspects.push(req)
      return {
        verified: true,
        manifest: {
          name: 'images',
          entryCount: 2,
          entries: [
            { path: 'bzImage', size: 9_437_184n },
            { path: 'rootfs.squashfs', size: 52_428_800n },
          ],
        },
      }
    },
    PromoteArtifact: async (req: PromoteArtifactRequest) => {
      calls.promotes.push(req)
      return { targetObjectKey: req.targetObjectKey }
    },
  }
  return { svc: svc as unknown as OSBuildService, calls, streams }
}

const world: Resource<IWorldState> = {
  value: {} as IWorldState,
  loading: false,
  error: null,
  retry: () => {},
}

// renderBuild renders the editor with a build service, sharing the tab's
// state across renders so a reopened editor finds the run it showed.
function renderBuild(
  svc: WorkspaceAuthoringService,
  build: OSBuildService,
  state: StateNamespace,
  onViewObject: (key: string) => void = () => {},
) {
  const view = render(buildTree(svc, build, state, onViewObject, labHost))
  return {
    ...view,
    // swap gives the editor another build service, or none, as a daemon
    // restart does; with host it is another host's service.
    swap: (next: OSBuildService | null, host: OSHostState = labHost) =>
      view.rerender(buildTree(svc, next, state, onViewObject, host)),
  }
}

function buildTree(
  svc: WorkspaceAuthoringService,
  build: OSBuildService | null,
  state: StateNamespace,
  onViewObject: (key: string) => void,
  host: OSHostState,
) {
  return (
    <StateNamespaceContext value={state}>
      <OSHostContext value={host}>
        <OSAuthoringContext value={svc}>
          <OSBuildContext value={build}>
            <OSWorkspaceEditor
              workspaceKey="os/workspace/lab"
              worldState={world}
              access="writer"
              onViewObject={onViewObject}
            />
          </OSBuildContext>
        </OSAuthoringContext>
      </OSHostContext>
    </StateNamespaceContext>
  )
}

// savedSession is an authoring service holding the saved OS Config.
function savedSession() {
  return fakeService(() => ({
    state: { committedRevision: 4n, activeDraftRevision: 4n, workspace: saved },
    availableLayers: available,
  }))
}

// openBuild opens the Build view from the bar's View choice.
async function openBuild(user: ReturnType<typeof userEvent.setup>) {
  const view = screen.getByRole('group', { name: 'View' })
  await user.click(within(view).getByRole('button', { name: 'Build' }))
}

describe('OSWorkspaceEditor builds', () => {
  afterEach(() => {
    cleanup()
    savedValue = null
  })

  it('starts the Build view over on another host and plans there', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const state: StateNamespace = { namespace: [], stateAtom: atom({}) }
    const { svc } = savedSession()
    const lab = fakeBuild()
    const view = renderBuild(svc, lab.svc, state)
    await waitFor(() => expect(lab.calls.lists).toBe(1))
    await openBuild(user)
    await user.click(await screen.findByRole('button', { name: 'Plan build' }))
    expect(
      await screen.findByRole('heading', { name: 'Build planned' }),
    ).toBeTruthy()

    // Another host shows none of the lab host's runs, lists its own and
    // plans on itself; the lab host gets no further request.
    const other = fakeBuild()
    view.swap(other.svc, linkedHost('device/other', 'Other Device'))
    await waitFor(() => expect(other.calls.lists).toBe(1))
    expect(screen.queryByRole('heading', { name: 'Build planned' })).toBeNull()
    const form = await screen.findByRole('region', { name: 'Plan a build' })
    expect(within(form).getByText('Other Device')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: 'Plan build' }))
    await waitFor(() => expect(other.calls.plans).toHaveLength(1))
    expect(other.calls.plans[0]?.deviceKey).toBe('device/other')
    expect(lab.calls.plans).toHaveLength(1)
  })

  it('offers no plan without a linked host', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const state: StateNamespace = { namespace: [], stateAtom: atom({}) }
    const { svc } = savedSession()
    const view = renderBuild(svc, fakeBuild().svc, state)
    const unlinked: OSHostState = { ...labHost, status: { kind: 'unchosen' } }
    view.swap(null, unlinked)
    await openBuild(user)
    expect(
      await screen.findByText('Builds run on the OS host. Connect one above.'),
    ).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Plan build' })).toBeNull()
  })

  it('plans, starts, verifies and promotes a build, then reconnects', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const state: StateNamespace = { namespace: [], stateAtom: atom({}) }
    const { svc } = savedSession()
    const build = fakeBuild()
    const onViewObject = vi.fn()
    const view = renderBuild(svc, build.svc, state, onViewObject)
    await waitFor(() => expect(build.calls.lists).toBe(1))
    await openBuild(user)

    // Plan saved revision 4 on the linked OS host.
    const form = await screen.findByRole('region', { name: 'Plan a build' })
    expect(within(form).getByText('Lab Device')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: 'Plan build' }))
    await waitFor(() => expect(build.calls.plans).toHaveLength(1))
    expect(build.calls.plans[0]).toMatchObject({
      workspaceKey: 'os/workspace/lab',
      expectedWorkspaceRevision: 4n,
      deviceKey: 'device/lab',
      mode: BuildMode.GRAPH,
      promoteTargets: ['os/workspace/lab/images'],
    })

    // The plan shows what it reuses and why the rest rebuilds.
    expect(
      await screen.findByRole('heading', { name: 'Build planned' }),
    ).toBeTruthy()
    expect(screen.getByText(': Patches changed')).toBeTruthy()
    expect(screen.getByText('Needed by rootfs → busybox')).toBeTruthy()
    expect(screen.getAllByText('Unknown').length).toBeGreaterThan(0)
    await waitFor(() => expect(build.calls.watches).toHaveLength(1))
    expect(build.calls.watches[0]).toMatchObject({
      runId: 'run-1',
      childSpaceId: 'child-1',
    })

    // Start the planned run at the revision it planned.
    await user.click(screen.getByRole('button', { name: 'Start build' }))
    await waitFor(() => expect(build.calls.starts).toHaveLength(1))
    expect(build.calls.starts[0]).toEqual({
      runId: 'run-1',
      planDigest: 'plan-1',
      expectedWorkspaceRevision: 4n,
    })
    expect(await screen.findByText('Building on Lab Device.')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Cancel build' })).toBeTruthy()

    // Succeeded without verified outputs still reads verifying.
    build.streams[0].push(snap(RunPhase.SUCCEEDED, { preview }))
    expect(await screen.findByText(/Verifying every output file/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: /Copy images/ })).toBeNull()
    build.streams[0].push(
      snap(RunPhase.SUCCEEDED, {
        preview,
        outputsVerified: true,
        artifacts: [
          {
            name: 'images',
            entryCount: 2,
            totalBytes: 61_865_984n,
            digest: 'd1',
          },
        ],
        outcome: { case: 'succeeded', value: { verifiedArtifactCount: 1 } },
      }),
    )
    expect(
      await screen.findByText('Built and verified 1 output tree.'),
    ).toBeTruthy()

    // Read the verified files, then copy them into this Space.
    await user.click(screen.getByRole('button', { name: 'Show files' }))
    expect(
      await screen.findByText('2 files match their recorded hashes.'),
    ).toBeTruthy()
    expect(build.calls.inspects[0]).toEqual({
      runId: 'run-1',
      childSpaceId: 'child-1',
      // An empty name asks for the plan's primary tree.
      artifactName: undefined,
    })
    await user.click(
      screen.getByRole('button', { name: 'Copy images to this Space' }),
    )
    await user.click(await screen.findByRole('button', { name: 'Open images' }))
    expect(build.calls.promotes[0]).toEqual({
      runId: 'run-1',
      childSpaceId: 'child-1',
      // An empty name asks for the plan's primary tree.
      artifactName: undefined,
      targetObjectKey: 'os/workspace/lab/images',
    })
    expect(onViewObject).toHaveBeenCalledWith('os/workspace/lab/images')

    // A reopened editor watches the remembered run without listing runs.
    view.unmount()
    const again = fakeBuild()
    renderBuild(svc, again.svc, state)
    await waitFor(() => expect(again.calls.watches).toHaveLength(1))
    expect(again.calls.watches[0].runId).toBe('run-1')
    expect(again.calls.lists).toBe(0)
  })

  it('inspects and copies a Spacewave OS role output to its granted key', async () => {
    const user = userEvent.setup()
    savedValue = spacewaveOS
    const state: StateNamespace = { namespace: [], stateAtom: atom({}) }
    const { svc } = fakeService(() => ({
      state: {
        committedRevision: 4n,
        activeDraftRevision: 4n,
        workspace: spacewaveOS,
      },
      availableLayers: available,
    }))
    const build = fakeBuild()
    // The service refuses a target the plan did not grant, as
    // AuthorizePromote does.
    build.svc.PromoteArtifact = async (req: PromoteArtifactRequest) => {
      build.calls.promotes.push(req)
      if (req.artifactName === 'role:kernel')
        throw new Error(
          'promote grant missing for parent key "os/workspace/lab/roles/kernel"',
        )
      return { targetObjectKey: req.targetObjectKey }
    }
    const onViewObject = vi.fn()
    renderBuild(svc, build.svc, state, onViewObject)
    await waitFor(() => expect(build.calls.lists).toBe(1))
    await openBuild(user)

    // A Spacewave OS plan grants the images and every handoff role a key.
    await user.click(await screen.findByRole('button', { name: 'Plan build' }))
    await waitFor(() => expect(build.calls.plans).toHaveLength(1))
    const targets = build.calls.plans[0].promoteTargets ?? []
    expect(targets).toContain('os/workspace/lab/images')
    expect(targets).toContain('os/workspace/lab/roles/base_root')
    expect(targets).toContain('os/workspace/lab/roles/kernel')
    await waitFor(() => expect(build.streams).toHaveLength(1))
    build.streams[0].push(
      snap(RunPhase.SUCCEEDED, {
        outputsVerified: true,
        // The run's plan granted no firmware key; the service refuses
        // the kernel copy anyway, as after a grant revoked elsewhere.
        promoteTargets: [
          'os/workspace/lab/images',
          'os/workspace/lab/roles/base_root',
          'os/workspace/lab/roles/kernel',
        ],
        artifacts: [
          { name: 'images', entryCount: 2 },
          { name: 'role:base_root', entryCount: 40 },
          { name: 'role:firmware', entryCount: 3 },
          { name: 'role:kernel', entryCount: 1 },
        ],
        outcome: {
          case: 'succeeded',
          value: { primaryOutputTree: 'images', verifiedArtifactCount: 4 },
        },
      }),
    )

    // Show the base root's files, then copy it to its role key.
    const output = (await screen.findByLabelText('Output')) as HTMLSelectElement
    await user.selectOptions(output, 'role:base_root')
    await user.click(screen.getByRole('button', { name: 'Show files' }))
    await waitFor(() => expect(build.calls.inspects).toHaveLength(1))
    expect(build.calls.inspects[0]).toEqual({
      runId: 'run-1',
      childSpaceId: 'child-1',
      artifactName: 'role:base_root',
    })
    await user.click(
      screen.getByRole('button', { name: 'Copy base root to this Space' }),
    )
    await user.click(
      await screen.findByRole('button', { name: 'Open base root' }),
    )
    expect(build.calls.promotes[0]).toEqual({
      runId: 'run-1',
      childSpaceId: 'child-1',
      artifactName: 'role:base_root',
      targetObjectKey: 'os/workspace/lab/roles/base_root',
    })
    expect(onViewObject).toHaveBeenCalledWith(
      'os/workspace/lab/roles/base_root',
    )

    // A tree the plan did not grant offers no copy and says why.
    await user.selectOptions(output, 'role:firmware')
    expect(
      screen.queryByRole('button', { name: 'Copy firmware to this Space' }),
    ).toBeNull()
    expect(
      screen.getByText(/planned without permission to copy the firmware/),
    ).toBeTruthy()
    expect(build.calls.promotes).toHaveLength(1)

    // A refused grant says to plan again rather than repeating the error.
    await user.selectOptions(output, 'role:kernel')
    expect(screen.queryByText(/Copied the verified/)).toBeNull()
    await user.click(
      screen.getByRole('button', { name: 'Copy kernel to this Space' }),
    )
    expect(
      await screen.findByText(/Plan the build again to copy it/),
    ).toBeTruthy()
    expect(build.calls.promotes[1].targetObjectKey).toBe(
      'os/workspace/lab/roles/kernel',
    )
  })

  it('cancels and promotes a remembered run by its run Space after a restart', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const state: StateNamespace = { namespace: [], stateAtom: atom({}) }
    const { svc } = savedSession()
    const first = fakeBuild()
    const view = renderBuild(svc, first.svc, state)
    await waitFor(() => expect(first.calls.lists).toBe(1))
    await openBuild(user)
    await user.click(await screen.findByRole('button', { name: 'Plan build' }))
    await user.click(await screen.findByRole('button', { name: 'Start build' }))
    await waitFor(() => expect(first.calls.starts).toHaveLength(1))
    view.unmount()

    // The daemon restarted: a new service knows the run only by its record
    // in the run Space, so Cancel names that Space from the remembered ref,
    // even when the watch's snapshots leave it out.
    const again = fakeBuild()
    renderBuild(svc, again.svc, state)
    await openBuild(user)
    await waitFor(() => expect(again.calls.watches).toHaveLength(1))
    again.streams[0].push(snap(RunPhase.RUNNING, { childSpaceId: '' }))
    await user.click(
      await screen.findByRole('button', { name: 'Cancel build' }),
    )
    await waitFor(() => expect(again.calls.cancels).toHaveLength(1))
    expect(again.calls.cancels[0]).toEqual({
      runId: 'run-1',
      childSpaceId: 'child-1',
      reason: 'Canceled in the OS Editor',
    })
    cleanup()

    // After another restart the run succeeded; Copy names the run Space too.
    const third = fakeBuild()
    renderBuild(svc, third.svc, state)
    await openBuild(user)
    await waitFor(() => expect(third.calls.watches).toHaveLength(1))
    third.streams[0].push(
      snap(RunPhase.SUCCEEDED, { childSpaceId: '', outputsVerified: true }),
    )
    await user.click(
      await screen.findByRole('button', { name: 'Copy images to this Space' }),
    )
    await screen.findByRole('button', { name: 'Open images' })
    expect(third.calls.promotes).toEqual([
      {
        runId: 'run-1',
        childSpaceId: 'child-1',
        // An empty name asks for the plan's primary tree.
        artifactName: undefined,
        targetObjectKey: 'os/workspace/lab/images',
      },
    ])
  })

  it('sends Cancel and Copy once across a restart and fails them when the service goes', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const state: StateNamespace = { namespace: [], stateAtom: atom({}) }
    const { svc } = savedSession()
    const build = fakeBuild([snap(RunPhase.RUNNING)])
    // Cancel and Copy wait until the test answers them.
    const answers: { reject: (err: Error) => void }[] = []
    const hang =
      <T,>(calls: T[]) =>
      (req: T) => {
        calls.push(req)
        return new Promise<never>((_, reject) => answers.push({ reject }))
      }
    build.svc.CancelBuildRun = hang(build.calls.cancels)
    const view = renderBuild(svc, build.svc, state)
    await openBuild(user)
    await waitFor(() => expect(build.streams).toHaveLength(1))
    build.streams[0].push(snap(RunPhase.RUNNING))
    await user.click(
      await screen.findByRole('button', { name: 'Cancel build' }),
    )
    await waitFor(() => expect(build.calls.cancels).toHaveLength(1))

    // A new service object for the same Space does not send Cancel again.
    const churn = fakeBuild([snap(RunPhase.RUNNING)])
    churn.svc.CancelBuildRun = hang(churn.calls.cancels)
    view.swap(churn.svc)
    await waitFor(() => expect(churn.calls.watches).toHaveLength(1))
    expect(churn.calls.cancels).toHaveLength(0)
    expect(screen.getAllByText('Canceling build').length).toBeGreaterThan(0)

    // The daemon goes away: the press fails instead of waiting forever.
    view.swap(null)
    expect(
      await screen.findByText(/disconnected before it answered/),
    ).toBeTruthy()

    // It comes back: nothing is sent again until the person presses.
    const back = fakeBuild([snap(RunPhase.RUNNING)])
    view.swap(back.svc)
    await waitFor(() => expect(back.calls.watches).toHaveLength(1))
    back.streams[0].push(snap(RunPhase.SUCCEEDED, { outputsVerified: true }))
    expect(back.calls.cancels).toHaveLength(0)
    expect(build.calls.cancels).toHaveLength(1)

    // A Copy the old service refuses late is dropped; one that fails states why.
    back.svc.PromoteArtifact = hang(back.calls.promotes)
    await user.click(
      await screen.findByRole('button', { name: 'Copy images to this Space' }),
    )
    await waitFor(() => expect(back.calls.promotes).toHaveLength(1))
    answers[0].reject(new Error('stream reset'))
    answers[1].reject(new Error('run not found: child space is gone'))
    const alert = await screen.findByText(
      /Could not copy the images: run not found/,
    )
    expect(alert).toBeTruthy()
    expect(screen.queryByText(/stream reset/)).toBeNull()

    // Copy is offered again; the next copy fails when the service drops.
    await user.click(
      screen.getByRole('button', { name: 'Copy images to this Space' }),
    )
    await waitFor(() => expect(back.calls.promotes).toHaveLength(2))
    const churned = fakeBuild()
    churned.svc.PromoteArtifact = hang(churned.calls.promotes)
    view.swap(churned.svc)
    await waitFor(() => expect(churned.streams).toHaveLength(1))
    churned.streams[0].push(snap(RunPhase.SUCCEEDED, { outputsVerified: true }))
    expect(await screen.findByText(/Copying the images to/)).toBeTruthy()
    expect(churned.calls.promotes).toHaveLength(0)
    view.swap(null)
    expect(
      await screen.findByText(
        /Could not copy the images: The build service disconnected/,
      ),
    ).toBeTruthy()
    expect(back.calls.promotes).toHaveLength(2)
  })

  it('states a lost watch, reconnects, and states each refusal', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const state: StateNamespace = { namespace: [], stateAtom: atom({}) }
    const { svc } = savedSession()
    const build = fakeBuild([snap(RunPhase.RUNNING)])
    renderBuild(svc, build.svc, state)
    await waitFor(() => expect(build.calls.watches).toHaveLength(1))
    await openBuild(user)

    // The watch fails after a snapshot: the notice shows, the watch reopens.
    build.streams[0].push(snap(RunPhase.RUNNING))
    expect(await screen.findByText('Building on Lab Device.')).toBeTruthy()
    build.streams[0].end(new Error('stream reset'))
    expect(
      await screen.findByText(/Lost the build's watch: stream reset/),
    ).toBeTruthy()
    await waitFor(() => expect(build.calls.watches).toHaveLength(2))
    build.streams[1].push(
      snap(RunPhase.FAILED, {
        outcome: {
          case: 'failed',
          value: {
            reason: 'gcc exited 1',
            failedTaskName: 'compile linux',
            logTail: ['make: *** [vmlinux] Error 1'],
          },
        },
      }),
    )
    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toContain('Failed in compile linux: gcc exited 1')
    expect(screen.getByLabelText('Log tail').textContent).toContain('Error 1')
    expect(screen.queryByText(/Lost the build's watch/)).toBeNull()

    // A plan the service refuses states its reason and keeps Plan.
    build.svc.PlanBuild = async () => {
      throw new Error('device device/lab is not approved for bwrap builds')
    }
    await user.click(screen.getByRole('button', { name: 'Plan again' }))
    expect(
      await screen.findByText(/not approved for bwrap builds/),
    ).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Plan again' })).toBeTruthy()
  })

  it('reconnects a watch the service closes before the run ends', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const state: StateNamespace = { namespace: [], stateAtom: atom({}) }
    const { svc } = savedSession()
    const build = fakeBuild([snap(RunPhase.RUNNING)])
    renderBuild(svc, build.svc, state)
    await waitFor(() => expect(build.calls.watches).toHaveLength(1))
    await openBuild(user)
    build.streams[0].push(snap(RunPhase.RUNNING))
    expect(await screen.findByText('Building on Lab Device.')).toBeTruthy()

    // A clean end of a live run's watch is a lost watch, not a quiet build.
    build.streams[0].end()
    expect(
      await screen.findByText(/closed the watch before the run ended/),
    ).toBeTruthy()
    await waitFor(() => expect(build.calls.watches).toHaveLength(2))
    build.streams[1].push(snap(RunPhase.VERIFYING))
    expect(await screen.findByText(/Verifying every output file/)).toBeTruthy()
    expect(screen.queryByText(/Lost the build's watch/)).toBeNull()
  })

  it('states an unreachable remembered run and reconnects on request', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const state: StateNamespace = { namespace: [], stateAtom: atom({}) }
    const { svc } = savedSession()
    const first = fakeBuild()
    const view = renderBuild(svc, first.svc, state)
    await waitFor(() => expect(first.calls.lists).toBe(1))
    await openBuild(user)
    await user.click(await screen.findByRole('button', { name: 'Plan build' }))
    await waitFor(() => expect(first.calls.plans).toHaveLength(1))
    expect(
      await screen.findByRole('heading', { name: 'Build planned' }),
    ).toBeTruthy()
    view.unmount()

    // The reopened editor's first watch fails before any snapshot.
    const again = fakeBuild()
    const watch = again.svc.WatchBuildRun.bind(again.svc)
    let failures = 1
    again.svc.WatchBuildRun = (req, signal) => {
      if (failures-- > 0) {
        again.calls.watches.push(req)
        throw new Error('run not found')
      }
      return watch(req, signal)
    }
    renderBuild(svc, again.svc, state)
    await openBuild(user)
    expect(
      await screen.findByText(/Lost the build's watch: run not found\./),
    ).toBeTruthy()
    expect(screen.queryByText(/Not built/)).toBeNull()
    expect(screen.getAllByText('Build unreachable').length).toBeGreaterThan(0)
    // Plan stays available; Reconnect reopens the watch.
    expect(screen.getByRole('button', { name: 'Plan build' })).toBeTruthy()
    await user.click(screen.getByRole('button', { name: 'Reconnect' }))
    await waitFor(() => expect(again.calls.watches).toHaveLength(2))
    again.streams[0].push(snap(RunPhase.PLANNED, { preview }))
    expect(
      await screen.findByRole('heading', { name: 'Build planned' }),
    ).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Reconnect' })).toBeNull()
  })

  it('says why Build is missing when the Space has no build service', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const state: StateNamespace = { namespace: [], stateAtom: atom({}) }
    const { svc } = savedSession()
    const build = fakeBuild()
    build.svc.ListBuildRuns = async () => {
      throw new Error('unimplemented: OSBuildService')
    }
    renderBuild(svc, build.svc, state)
    await openBuild(user)
    expect(
      await screen.findByText(/does not run the OS build service yet/),
    ).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Plan build' })).toBeNull()
  })

  it('keeps the draft while a save waits and after it fails', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const state: StateNamespace = { namespace: [], stateAtom: atom({}) }
    const { svc, calls } = savedSession()
    let fail: (err: Error) => void = () => {}
    svc.SaveDraft = (req: SaveDraftRequest) => {
      calls.saves.push(req)
      return new Promise((_resolve, reject) => {
        fail = reject
      })
    }
    renderBuild(svc, fakeBuild().svc, state)

    // Add a layer to the draft and resolve it.
    await user.click(
      await screen.findByRole('button', { name: 'Add apps/docker' }),
    )
    await user.click(
      await screen.findByRole('button', { name: 'Apply layers' }),
    )
    expect(await screen.findByText(/3 layers/)).toBeTruthy()
    const save = await screen.findAllByRole('button', { name: 'Save' })
    await user.click(save[0])
    await waitFor(() => expect(calls.saves).toHaveLength(1))

    // While the save waits, the draft stays and building waits for it.
    expect(
      screen.getAllByRole('button', { name: 'Saving…' }).length,
    ).toBeGreaterThan(0)
    expect(screen.getByText(/3 layers/)).toBeTruthy()
    await openBuild(user)
    expect(screen.queryByRole('button', { name: 'Plan build' })).toBeNull()

    // A failed save keeps the draft for another try.
    fail(new Error('save timed out'))
    expect(await screen.findByText('Save failed')).toBeTruthy()
    expect(screen.getByText(/3 layers/)).toBeTruthy()
    expect(
      screen.getByText(
        'A build uses the saved OS Config. Save or discard the draft first.',
      ),
    ).toBeTruthy()
  })
})

// fakeSources answers like the OS sources service, recording each request.
// inspects lists the answers to successive InspectWorkspaceSources calls.
function fakeSources(
  inspects: InspectWorkspaceSourcesResponse[],
  preview: (req: PreviewProviderChangeRequest) => PreviewProviderChangeResponse,
  apply: (
    req: ApplyProviderSelectionRequest,
  ) => ApplyProviderSelectionResponse = () => ({ workspaceRevision: 5n }),
) {
  const calls = {
    inspects: 0,
    previews: [] as PreviewProviderChangeRequest[],
    applies: [] as ApplyProviderSelectionRequest[],
  }
  const svc = {
    InspectWorkspaceSources: async () =>
      inspects[Math.min(calls.inspects++, inspects.length - 1)],
    PreviewProviderChange: async (req: PreviewProviderChangeRequest) => {
      calls.previews.push(req)
      return preview(req)
    },
    ApplyProviderSelection: async (req: ApplyProviderSelectionRequest) => {
      calls.applies.push(req)
      return apply(req)
    },
  }
  return { svc: svc as unknown as OSSourcesService, calls }
}

// prebuilt is a Spacewave OS Config whose Debian kernel is prebuilt.
const prebuilt: InspectWorkspaceSourcesResponse = {
  workspaceRevision: 4n,
  sourceMode: SystemSourceMode.SPACEWAVE_OS,
  boardAdapterProvider: SystemSourceProviderKind.SKIFFOS,
  baseRoot: {
    provider: SystemSourceProviderKind.DEBIAN,
    suite: 'bookworm',
    snapshotInput: { objectKey: 'unixfs/debian', pin: 'ab'.repeat(32) },
  },
  kernel: { provider: SystemSourceProviderKind.DEBIAN, suite: 'bookworm' },
  kernelConfigMode: KernelConfigMode.PREBUILT_PUBLISHED_CONFIG,
  showLinuxKconfig: false,
  offerSwitchToSourceKernel: true,
  targetArch: 'amd64',
  targetAbi: 'glibc',
  bootProtocol: 'efi',
}

const spacewaveOS: SkiffOSWorkspace = {
  ...saved,
  sourceMode: SystemSourceMode.SPACEWAVE_OS,
}

function renderSources(
  svc: WorkspaceAuthoringService,
  sources: OSSourcesService | null,
) {
  const ui = () => (
    <OSAuthoringContext value={svc}>
      <OSSourcesContext value={sources}>
        <OSWorkspaceEditor
          workspaceKey="os/workspace/lab"
          worldState={{} as Resource<IWorldState>}
          access="writer"
          onViewObject={() => {}}
        />
      </OSSourcesContext>
    </OSAuthoringContext>
  )
  const view = render(ui())
  return { ...view, rerenderSaved: () => view.rerender(ui()) }
}

// viewNames lists the bar's View choices.
function viewNames(): string[] {
  const view = screen.getByRole('group', { name: 'View' })
  return within(view)
    .getAllByRole('button')
    .map((b) => b.textContent ?? '')
}

describe('OSWorkspaceEditor providers', () => {
  afterEach(() => {
    cleanup()
    savedValue = null
  })

  it('hides Linux for a prebuilt kernel and switches it to source behind a fenced preview', async () => {
    const user = userEvent.setup()
    savedValue = spacewaveOS
    const { svc } = savedSession()
    const sources = fakeSources(
      [
        prebuilt,
        {
          ...prebuilt,
          workspaceRevision: 5n,
          showLinuxKconfig: true,
          offerSwitchToSourceKernel: false,
          kernelConfigMode: KernelConfigMode.SOURCE_KCONFIG,
          kernel: { provider: SystemSourceProviderKind.SKIFFOS },
        },
      ],
      () => ({
        previousProvider: SystemSourceProviderKind.DEBIAN,
        candidateProvider: SystemSourceProviderKind.SKIFFOS,
        candidatePlan: {
          planDigest: 'plan-1',
          kernelRelease: '6.12.4',
          kernelConfigMode: KernelConfigMode.SOURCE_KCONFIG,
          trustVerified: true,
          trustVerifier: 'ed25519',
        },
        uncarriedSettings: [
          {
            key: 'kernel_package_prefix',
            value: 'linux-image-',
            reason: 'SkiffOS builds its kernel',
          },
        ],
        preservedPreviousDraft: {
          slot: 'kernel',
          selection: { provider: SystemSourceProviderKind.DEBIAN },
        },
        showLinuxKconfig: true,
      }),
    )
    const view = renderSources(svc, sources.svc)

    const section = await screen.findByRole('region', {
      name: 'System sources',
    })
    expect(await within(section).findAllByText('Debian bookworm')).toHaveLength(
      2,
    )
    expect(viewNames()).not.toContain('Linux kernel')
    await user.click(
      within(section).getByRole('button', {
        name: 'Switch kernel to source build (SkiffOS/Buildroot)',
      }),
    )
    await waitFor(() => expect(sources.calls.previews).toHaveLength(1))
    expect(sources.calls.previews[0]).toMatchObject({
      workspaceKey: 'os/workspace/lab',
      expectedWorkspaceRevision: 4n,
      slot: SourceSlot.KERNEL,
      candidate: {
        provider: SystemSourceProviderKind.SKIFFOS,
        snapshotInput: { objectKey: 'git/skiffos', pin: saved.skiffosRevision },
      },
    })
    const change = await screen.findByRole('region', {
      name: 'Provider change',
    })
    await within(change).findByText(/kernel_package_prefix=linux-image-/)
    within(change).getByText('Verified by ed25519')
    within(change).getByText(/A preview: nothing is saved/)
    await user.click(
      within(change).getByRole('button', { name: 'Apply provider' }),
    )
    await waitFor(() => expect(sources.calls.applies).toHaveLength(1))
    expect(sources.calls.applies[0]).toMatchObject({
      expectedWorkspaceRevision: 4n,
      slot: SourceSlot.KERNEL,
      restorePreservedDraft: false,
    })

    // The World saves revision 5; Setup reads the providers again and the
    // source-built kernel's Linux view returns.
    savedValue = { ...spacewaveOS, draftRevision: 5n }
    view.rerenderSaved()
    await waitFor(() => expect(sources.calls.inspects).toBe(2))
    await waitFor(() => expect(viewNames()).toContain('Linux kernel'))
  })

  it('blocks Apply on a blocking error and asks for a new preview once the World saves first', async () => {
    const user = userEvent.setup()
    savedValue = spacewaveOS
    const { svc } = savedSession()
    let blocking = ['the kernel does not supply s4fs']
    const sources = fakeSources([prebuilt], () => ({
      previousProvider: SystemSourceProviderKind.DEBIAN,
      candidateProvider: SystemSourceProviderKind.ARCH,
      blockingErrors: blocking,
    }))
    const view = renderSources(svc, sources.svc)

    const section = await screen.findByRole('region', {
      name: 'System sources',
    })
    await user.click(
      await within(section).findByRole('button', { name: 'Change base root' }),
    )
    const form = screen.getByRole('form', { name: 'Change base root' })
    await user.selectOptions(
      within(form).getByLabelText('Provider'),
      'Arch Linux',
    )
    await user.selectOptions(
      within(form).getByLabelText('Snapshot'),
      'git/skiffos',
    )
    expect(
      within(form).getByRole('button', { name: 'Preview change' }),
    ).toHaveProperty('disabled', true)
    await user.selectOptions(
      within(form).getByLabelText('Keyring'),
      'git/skiffos',
    )
    await user.click(
      within(form).getByRole('button', { name: 'Preview change' }),
    )
    await waitFor(() => expect(sources.calls.previews).toHaveLength(1))
    expect(sources.calls.previews[0].candidate).toMatchObject({
      provider: SystemSourceProviderKind.ARCH,
      snapshotInput: { objectKey: 'git/skiffos', pin: sha },
      keyringInput: { objectKey: 'git/skiffos', pin: sha },
    })
    const change = await screen.findByRole('region', {
      name: 'Provider change',
    })
    await within(change).findByText('the kernel does not supply s4fs')
    expect(
      within(change).getByRole('button', { name: 'Apply provider' }),
    ).toHaveProperty('disabled', true)

    // Another writer saves revision 5 before this change applies.
    blocking = []
    savedValue = { ...spacewaveOS, draftRevision: 5n }
    view.rerenderSaved()
    await within(change).findByText(/saved again since this preview/)
    await user.click(
      within(change).getByRole('button', { name: 'Preview again' }),
    )
    await waitFor(() => expect(sources.calls.previews).toHaveLength(2))
    expect(sources.calls.previews[1].expectedWorkspaceRevision).toBe(5n)
    expect(
      await within(change).findByRole('button', { name: 'Apply provider' }),
    ).toHaveProperty('disabled', false)
  })

  it('says why providers cannot change, and asks nothing of a SkiffOS project', async () => {
    savedValue = spacewaveOS
    const { svc } = savedSession()
    const sources = fakeSources([prebuilt], () => ({}))
    sources.svc.InspectWorkspaceSources = async () => {
      throw new Error('unimplemented')
    }
    renderSources(svc, sources.svc)
    await screen.findByText(
      'The Worker for this Space does not offer provider choices yet.',
    )
    expect(viewNames()).not.toContain('Linux kernel')
    cleanup()

    renderSources(svc, null)
    await screen.findByText(/No Space is connected, so the providers/)
    cleanup()

    savedValue = saved
    const skiff = fakeSources([prebuilt], () => ({}))
    renderSources(svc, skiff.svc)
    await screen.findByRole('button', { name: 'Add apps/docker' })
    expect(screen.queryByRole('region', { name: 'System sources' })).toBeNull()
    expect(viewNames()).toContain('Linux kernel')
    expect(skiff.calls.inspects).toBe(0)
  })
})

// ProviderPane is what a provider test can change between renders.
interface ProviderPane {
  workspaceKey: string
  access: EditorAccess
  sources: OSSourcesService | null
}

// renderProviders renders a Spacewave OS Config's editor; rerender changes
// the OS Config, the person's access or the sources service.
function renderProviders(svc: WorkspaceAuthoringService, start: ProviderPane) {
  let pane = start
  const ui = () => (
    <OSAuthoringContext value={svc}>
      <OSSourcesContext value={pane.sources}>
        <OSWorkspaceEditor
          workspaceKey={pane.workspaceKey}
          worldState={{} as Resource<IWorldState>}
          access={pane.access}
          onViewObject={() => {}}
        />
      </OSSourcesContext>
    </OSAuthoringContext>
  )
  const view = render(ui())
  return {
    rerender: (next: Partial<ProviderPane>) => {
      pane = { ...pane, ...next }
      view.rerender(ui())
    },
  }
}

// previewArch previews Arch Linux as the base root and returns the change.
async function previewArch(
  user: ReturnType<typeof userEvent.setup>,
  previews: () => number,
) {
  const section = await screen.findByRole('region', { name: 'System sources' })
  await user.click(
    await within(section).findByRole('button', { name: 'Change base root' }),
  )
  const form = screen.getByRole('form', { name: 'Change base root' })
  await user.selectOptions(
    within(form).getByLabelText('Provider'),
    'Arch Linux',
  )
  await user.selectOptions(
    within(form).getByLabelText('Snapshot'),
    'git/skiffos',
  )
  await user.selectOptions(
    within(form).getByLabelText('Keyring'),
    'git/skiffos',
  )
  await user.click(within(form).getByRole('button', { name: 'Preview change' }))
  await waitFor(() => expect(previews()).toBe(1))
  return screen.findByRole('region', { name: 'Provider change' })
}

const lab = { workspaceKey: 'os/workspace/lab', access: 'writer' } as const

const archPreview = () => ({
  previousProvider: SystemSourceProviderKind.DEBIAN,
  candidateProvider: SystemSourceProviderKind.ARCH,
})

describe('OSWorkspaceEditor provider refusals, reconnects and access', () => {
  afterEach(() => {
    cleanup()
    savedValue = null
  })

  it('turns stale by the saved revision a refused Apply reads back', async () => {
    const user = userEvent.setup()
    savedValue = spacewaveOS
    const { svc } = savedSession()
    // The refusal's words say nothing of the fence; the World's watch has
    // not reported revision 6 yet. Only the read back shows it.
    const sources = fakeSources(
      [prebuilt, { ...prebuilt, workspaceRevision: 6n }],
      archPreview,
      () => {
        throw new Error('save refused')
      },
    )
    renderProviders(svc, { ...lab, sources: sources.svc })
    const change = await previewArch(user, () => sources.calls.previews.length)
    await user.click(
      await within(change).findByRole('button', { name: 'Apply provider' }),
    )
    await within(change).findByText(/saved again since this preview/)
    expect(
      within(change).queryByRole('button', { name: 'Apply provider' }),
    ).toBeNull()
    await user.click(
      within(change).getByRole('button', { name: 'Preview again' }),
    )
    await waitFor(() => expect(sources.calls.previews).toHaveLength(2))
    expect(sources.calls.previews[1].expectedWorkspaceRevision).toBe(6n)
  })

  it('reads a refused fence as stale when the read back fails too', async () => {
    const user = userEvent.setup()
    savedValue = spacewaveOS
    const { svc } = savedSession()
    const sources = fakeSources([prebuilt], archPreview, () => {
      throw new Error(
        'workspace "os/workspace/lab" expected revision 4, actual 6: workspace: revision conflict',
      )
    })
    renderProviders(svc, { ...lab, sources: sources.svc })
    const change = await previewArch(user, () => sources.calls.previews.length)
    sources.svc.InspectWorkspaceSources = async () => {
      throw new Error('connection lost')
    }
    await user.click(
      await within(change).findByRole('button', { name: 'Apply provider' }),
    )
    await within(change).findByText(/saved again since this preview/)
    expect(within(change).queryByText(/Not saved/)).toBeNull()
  })

  it('sends Apply once across a new service object and fails it when the service goes', async () => {
    const user = userEvent.setup()
    savedValue = spacewaveOS
    const { svc } = savedSession()
    const sources = fakeSources([prebuilt], archPreview, () => {
      throw new Error('unreachable')
    })
    sources.svc.ApplyProviderSelection = (
      req: ApplyProviderSelectionRequest,
    ) => {
      sources.calls.applies.push(req)
      return new Promise<ApplyProviderSelectionResponse>(() => {})
    }
    const pane = renderProviders(svc, { ...lab, sources: sources.svc })
    const change = await previewArch(user, () => sources.calls.previews.length)
    await user.click(
      await within(change).findByRole('button', { name: 'Apply provider' }),
    )
    await within(change).findByRole('button', { name: 'Saving…' })

    // The Space context hands over a new service object for the same Space.
    pane.rerender({ sources: { ...sources.svc } as OSSourcesService })
    await screen.findByRole('button', { name: 'Saving…' })
    expect(sources.calls.applies).toHaveLength(1)

    // The service goes, then returns: the save failed and Apply is offered
    // again under the same fence.
    pane.rerender({ sources: null })
    await screen.findByText(/No Space is connected, so the providers/)
    pane.rerender({ sources: sources.svc })
    const back = await screen.findByRole('region', { name: 'Provider change' })
    await within(back).findByText(/Not saved: No Space is connected/)
    expect(
      within(back).getByRole('button', { name: 'Apply provider' }),
    ).toHaveProperty('disabled', false)
    expect(sources.calls.applies).toHaveLength(1)
  })

  it('shows nothing of the last OS Config after switching to another', async () => {
    const user = userEvent.setup()
    savedValue = spacewaveOS
    const { svc } = savedSession()
    const sources = fakeSources([prebuilt], archPreview)
    sources.svc.InspectWorkspaceSources = (req) =>
      req.workspaceKey === lab.workspaceKey
        ? Promise.resolve(prebuilt)
        : new Promise<InspectWorkspaceSourcesResponse>(() => {})
    const pane = renderProviders(svc, { ...lab, sources: sources.svc })
    const section = await screen.findByRole('region', {
      name: 'System sources',
    })
    await user.click(
      await within(section).findByRole('button', { name: 'Change base root' }),
    )
    screen.getByRole('form', { name: 'Change base root' })

    pane.rerender({ workspaceKey: 'os/workspace/other' })
    await screen.findByText('Reading the providers…')
    expect(screen.queryByText('Debian bookworm')).toBeNull()
    expect(screen.queryByRole('form', { name: 'Change base root' })).toBeNull()
  })

  it('takes every provider press away from a person who loses write access', async () => {
    const user = userEvent.setup()
    savedValue = spacewaveOS
    const { svc } = savedSession()
    const sources = fakeSources([prebuilt], archPreview)
    const pane = renderProviders(svc, { ...lab, sources: sources.svc })
    const change = await previewArch(user, () => sources.calls.previews.length)
    await within(change).findByRole('button', { name: 'Apply provider' })

    pane.rerender({ access: 'reader' })
    const shown = await screen.findByRole('region', { name: 'Provider change' })
    await within(shown).findByText(
      /not change it, so this change cannot be saved/,
    )
    expect(within(shown).queryAllByRole('button')).toHaveLength(0)
    const section = screen.getByRole('region', { name: 'System sources' })
    expect(
      within(section).queryByRole('button', { name: /^Change / }),
    ).toBeNull()
  })

  it("clears the last provider's suite and packages and each form's picks", async () => {
    const user = userEvent.setup()
    savedValue = spacewaveOS
    const { svc } = savedSession()
    const sources = fakeSources([prebuilt], archPreview)
    renderProviders(svc, { ...lab, sources: sources.svc })
    const section = await screen.findByRole('region', {
      name: 'System sources',
    })
    await user.click(
      await within(section).findByRole('button', { name: 'Change base root' }),
    )
    const form = screen.getByRole('form', { name: 'Change base root' })
    const suite = () => within(form).getByLabelText('Suite') as HTMLInputElement
    const packages = () =>
      within(form).getByLabelText('Packages') as HTMLInputElement
    expect(suite().value).toBe('bookworm')
    await user.type(packages(), 'curl')
    await user.selectOptions(
      within(form).getByLabelText('Provider'),
      'Arch Linux',
    )
    expect(suite().value).toBe('')
    expect(packages().value).toBe('')
    await user.selectOptions(within(form).getByLabelText('Provider'), 'Debian')
    expect(suite().value).toBe('bookworm')

    // A snapshot chosen for the base root does not carry to the kernel.
    await user.selectOptions(
      within(form).getByLabelText('Snapshot'),
      'git/skiffos',
    )
    await user.click(within(form).getByRole('button', { name: 'Cancel' }))
    await user.click(
      within(section).getByRole('button', {
        name: 'Change kernel and modules',
      }),
    )
    const kernel = screen.getByRole('form', {
      name: 'Change kernel and modules',
    })
    expect(
      (within(kernel).getByLabelText('Snapshot') as HTMLSelectElement).value,
    ).toBe('')
  })
})

// renderAccess renders the editor for a person with the given access over a
// service a test can drop and restore; rerender redraws the World's save.
function renderAccess(
  svc: WorkspaceAuthoringService,
  access: EditorAccess = 'writer',
) {
  const ui = (service: WorkspaceAuthoringService | null) => (
    <OSAuthoringContext value={service}>
      <OSWorkspaceEditor
        workspaceKey="os/workspace/lab"
        worldState={{} as Resource<IWorldState>}
        access={access}
        onViewObject={() => {}}
      />
    </OSAuthoringContext>
  )
  const view = render(ui(svc))
  return {
    ...view,
    rerenderSaved: () => view.rerender(ui(svc)),
    setService: (next: WorkspaceAuthoringService | null) =>
      view.rerender(ui(next)),
  }
}

// addDocker adds a layer to the saved OS Config's draft and waits for Save.
async function addDocker(user: ReturnType<typeof userEvent.setup>) {
  await user.click(
    await screen.findByRole('button', { name: 'Add apps/docker' }),
  )
  await user.click(await screen.findByRole('button', { name: 'Apply layers' }))
  return screen.findAllByRole('button', { name: 'Save' })
}

describe('OSWorkspaceEditor access, fences and catalogs', () => {
  afterEach(() => {
    cleanup()
    savedValue = null
  })

  it('keeps Save fenced on the draft base when someone else saves', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const { svc, calls } = savedSession()
    const view = renderAccess(svc)
    await addDocker(user)
    expect(calls.resolves.at(-1)?.baseCommittedRevision).toBe(4n)

    // Another writer saves revision 5 while this draft waits for Save.
    savedValue = { ...saved, board: 'pi/4', draftRevision: 5n }
    view.rerenderSaved()
    expect((await screen.findByRole('alert')).textContent).toContain(
      'Someone saved this OS Config after your draft started',
    )
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    expect(screen.getByText('Saved elsewhere')).toBeTruthy()

    // Keeping my changes resolves against revision 5 and saves over it.
    await user.click(screen.getByRole('button', { name: 'Keep my changes' }))
    await waitFor(() =>
      expect(calls.resolves.at(-1)?.baseCommittedRevision).toBe(5n),
    )
    const save = await screen.findAllByRole('button', { name: 'Save' })
    await user.click(save[0])
    await waitFor(() => expect(calls.saves).toHaveLength(1))
    expect(calls.saves[0].expectedCommittedRevision).toBe(5n)
  })

  it('takes the newer save when the person discards their draft', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const { svc, calls } = savedSession()
    const view = renderAccess(svc)
    await addDocker(user)
    savedValue = { ...saved, board: 'pi/4', draftRevision: 5n }
    view.rerenderSaved()
    await user.click(
      await screen.findByRole('button', { name: 'Discard my changes' }),
    )
    expect(await screen.findByText(/pi\/4, 2 layers/)).toBeTruthy()
    expect(screen.queryByRole('alert')).toBeNull()
    expect(calls.saves).toHaveLength(0)
  })

  it('shows a reader no write press', async () => {
    savedValue = saved
    const { svc } = savedSession()
    renderAccess(svc, 'reader')
    expect(await screen.findByText(/, read only/)).toBeTruthy()
    for (const name of ['Change source', 'Add apps/docker', 'Save', 'Discard'])
      expect(screen.queryByRole('button', { name })).toBeNull()
  })

  it('offers nothing to press while access is pending', async () => {
    const { svc, calls } = savedSession()
    renderAccess(svc, 'pending')
    expect(await screen.findByText('Checking access')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Import' })).toBeNull()
    cleanup()

    savedValue = saved
    renderAccess(svc, 'pending')
    expect(await screen.findByText(/, checking access/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Change source' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Add apps/docker' })).toBeNull()
    expect(calls.resolves).toHaveLength(0)
  })

  it('reads the catalog again for a new source and never shows the old one', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const newPin = 'fe'.repeat(20)
    const { svc } = fakeService((req) => ({
      state: {
        committedRevision: 4n,
        activeDraftRevision: 4n,
        workspace: req.sourceRoot?.includes('@')
          ? { ...saved, skiffosRevision: newPin }
          : saved,
      },
      availableLayers: available,
    }))
    const catalogs: unknown[] = []
    let release: () => void = () => {}
    svc.GetCatalog = async (req) => {
      catalogs.push(req)
      if (catalogs.length > 1)
        await new Promise<void>((resolve) => {
          release = resolve
        })
      return { catalog: linuxCatalog }
    }
    renderAccess(svc)
    const view = () => screen.getByRole('group', { name: 'View' })
    await user.click(
      await within(view()).findByRole('button', { name: 'Linux kernel' }),
    )
    await waitFor(() => expect(catalogs).toHaveLength(1))
    await user.click(within(view()).getByRole('button', { name: 'Setup' }))

    // Change source imports a new pin; the open Linux catalog reads again.
    await user.click(screen.getByRole('button', { name: 'Change source' }))
    await user.selectOptions(screen.getByLabelText('Source'), 'git/skiffos')
    await user.click(screen.getByRole('button', { name: 'Import' }))
    await waitFor(() => expect(catalogs).toHaveLength(2))
    await user.click(
      within(view()).getByRole('button', { name: 'Linux kernel' }),
    )
    expect(screen.getByText('Loading catalog')).toBeTruthy()
    release()
    await waitFor(() =>
      expect(screen.queryByText('Loading catalog')).toBeNull(),
    )
  })

  it('hides Save while no Worker is reachable and resolves once one returns', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const { svc, calls } = savedSession()
    const view = renderAccess(svc)
    await addDocker(user)

    // The Worker leaves: Save hides and the draft says why; it returns
    // with the Worker.
    view.setService(null)
    expect(await screen.findByText(/Save returns when its host/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    expect(screen.getByText('No OS host')).toBeTruthy()
    view.setService(svc)
    expect(await screen.findAllByRole('button', { name: 'Save' })).toBeTruthy()

    // A Worker lost mid-resolve leaves the draft waiting; it resolves again
    // once a Worker returns.
    const answer = svc.ResolveDraft
    svc.ResolveDraft = (req, signal) => {
      calls.resolves.push(req)
      return new Promise((_resolve, reject) =>
        signal?.addEventListener('abort', () => reject(new Error('aborted'))),
      )
    }
    await user.click(screen.getByRole('button', { name: 'Add pi/common' }))
    await user.click(
      await screen.findByRole('button', { name: 'Apply layers' }),
    )
    await waitFor(() => expect(calls.resolves).toHaveLength(2))
    view.setService(null)
    expect(await screen.findByText('No OS host')).toBeTruthy()
    svc.ResolveDraft = answer
    view.setService(svc)
    await waitFor(() => expect(calls.resolves).toHaveLength(3))
    expect(await screen.findAllByRole('button', { name: 'Save' })).toBeTruthy()
  })

  it('asks for the version again when a worktree drifted from its pin', async () => {
    const user = userEvent.setup()
    const { svc } = fakeService(() => {
      throw new Error(
        'authoring bridge: resolve source: worktree "git/wt" workdir root "2Xa" does not match pin "1220ab" (Git worktrees must pin the immutable workdir root ref): authoring bridge: source revision pin does not match Space World object',
      )
    })
    renderAccess(svc)
    await user.selectOptions(screen.getByLabelText('Source'), 'git/skiffos')
    await user.click(screen.getByRole('button', { name: 'Import' }))
    expect((await screen.findByRole('alert')).textContent).toContain(
      'The pinned version no longer matches this source. Choose its version again.',
    )
  })

  it('ignores a failed ResolveDraft response settled after abort', async () => {
    const user = userEvent.setup()
    savedValue = saved
    const { svc, calls } = savedSession()
    const defaultResolve = svc.ResolveDraft
    svc.ResolveDraft = (req, signal) => {
      calls.resolves.push(req)
      if (calls.resolves.length === 1) {
        return new Promise((resolve) => {
          signal?.addEventListener('abort', () => {
            resolve({
              solveState: {
                draftRevision: req.draftRevision ?? 0n,
                state: {
                  case: 'failed',
                  value: {
                    message:
                      'kconfig sandbox evaluate failed (exit -1): context canceled',
                  },
                },
              },
            })
          })
        })
      }
      return defaultResolve(req, signal)
    }
    renderAccess(svc)
    await user.click(
      await screen.findByRole('button', { name: 'Add pi/common' }),
    )
    await user.click(
      await screen.findByRole('button', { name: 'Apply layers' }),
    )
    await waitFor(() => expect(calls.resolves).toHaveLength(1))
    await user.click(screen.getByRole('button', { name: 'Discard' }))
    await waitFor(() => expect(calls.resolves.length).toBeGreaterThanOrEqual(2))
    expect(screen.queryByText(/context canceled/i)).toBeNull()
  })
})

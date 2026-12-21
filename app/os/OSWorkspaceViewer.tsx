import {
  use,
  useEffect,
  useReducer,
  useState,
  type Dispatch,
  type ReactNode,
} from 'react'
import { LuCpu, LuFolderInput } from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useResource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import {
  KconfigDomain,
  type KconfigEdit,
} from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'
import type { WorkspaceAuthoringService } from '@go/github.com/s4wave/spacewave/os/workspace/authoring_srpc.pb.js'
import type { SourceSlot } from '@go/github.com/s4wave/spacewave/os/sources/service/service.pb.js'
import {
  SkiffOSWorkspace,
  SystemSourceMode,
} from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'
import { SkiffOSWorkspaceTypeID } from '@go/github.com/s4wave/spacewave/os/workspace/workspace_typeid.pb.js'
import type { ObjectQuery } from '@s4wave/sdk/sync/object-query.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import { useObjectQuery } from '@s4wave/web/sync/useObjectQuery.js'

import {
  authoringReducer,
  canBuild,
  canEdit,
  initialAuthoring,
} from './authoring-model.js'
import { useEditorAccess, type EditorAccess } from './editor-access.js'
import type { KconfigCatalogState } from './kconfig/KconfigEditor.js'
import { OSAuthoringContext } from './os-authoring-context.js'
import { OSBuildContext } from './os-build-context.js'
import { OSSourcesContext } from './os-sources-context.js'
import { OSHostContext } from './os-host-context.js'
import { OSHostPicker } from './OSHostPicker.js'
import { OSHostProvider } from './OSHostProvider.js'
import { OSBuildView } from './OSBuildView.js'
import { OSEditorView, type OSEditorTab } from './OSEditorView.js'
import type { LayerBrowserSlot } from './OSSetupForm.js'
import { useDownloadsPicker } from './useDownloadsPicker.js'
import {
  applyBlock,
  initialProject,
  projectReducer,
  type ImportJob,
} from './project-model.js'
import {
  useProjectSources,
  useSourcePins,
  type SourceOption,
} from './project-sources.js'
import { ProjectImport, type ProjectRequest } from './ProjectImport.js'
import { pressClass } from './setup-styles.js'
import { sourceProblem, type SourceProblem } from './source-ref.js'
import { SystemSources } from './SystemSources.js'
import { useBuildRun } from './useBuildRun.js'
import { useSystemSources } from './useSystemSources.js'

// blockQuery decodes an object's block of one type, or null when it holds none.
function blockQuery<T>(
  blockType: string,
  decode: (data: Uint8Array) => T,
): ObjectQuery<T | null> {
  return async (object, signal) => {
    using cursor = await object.accessWorldState(undefined, signal)
    const resp = await cursor.unmarshal({ blockType }, signal)
    if (!resp.found || !resp.data?.length) return null
    return decode(resp.data)
  }
}

const workspaceQuery = blockQuery(SkiffOSWorkspaceTypeID, (d) =>
  SkiffOSWorkspace.fromBinary(d),
)

// noWorker is the reason a draft waits when no OS host is linked.
const noWorker = 'no OS host is connected'
const noWorkerProblem: SourceProblem = {
  kind: 'other',
  text: 'No OS host is connected. Choose a host above, then try again.',
}

// skiffosInput is the saved SkiffOS source pinned as a provider input, which
// a prebuilt kernel can switch to; none when the OS Config has no SkiffOS
// source pin.
function skiffosInput(ws: SkiffOSWorkspace) {
  if (!ws.skiffosSourceKey || !ws.skiffosRevision) return undefined
  return { objectKey: ws.skiffosSourceKey, pin: ws.skiffosRevision }
}

// projectSource names the saved source an import reloads: the key and pin
// that identify it, and the bare key the service pins from the saved one.
function projectSource(ws: SkiffOSWorkspace): {
  key: string
  id: string
} {
  const key = ws.skiffosSourceKey || ws.buildrootSourceKey || ''
  const pin = ws.skiffosSourceKey ? ws.skiffosRevision : ws.buildrootRevision
  return { key, id: key ? `${key}@${pin ?? ''}` : '' }
}

/** OSWorkspaceViewer binds the OS Editor to an os/workspace object. */
export function OSWorkspaceViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const { navigateToObjects } = SpaceContainerContext.useContext()
  const access = useEditorAccess()
  return (
    <OSHostProvider workspaceKey={objectKey} worldState={worldState}>
      <OSWorkspaceEditor
        workspaceKey={objectKey}
        worldState={worldState}
        access={access}
        onViewObject={(key) => navigateToObjects([key])}
      />
    </OSHostProvider>
  )
}

/** OSWorkspaceEditorProps edits one OS Config by its object key. */
export interface OSWorkspaceEditorProps {
  workspaceKey: string
  worldState: Resource<IWorldState>
  // access is what the Space lets the person do with the OS Config.
  access: EditorAccess
  onViewObject: (key: string) => void
  // onSaved runs once the World holds a saved OS Config at workspaceKey, by
  // this editor's Save or any other writer. A wizard finishes on it.
  onSaved?: () => void
  // onCancelNew offers Cancel on the import form of an OS Config with no
  // source, such as the wizard's Delete.
  onCancelNew?: () => void
}

/**
 * OSWorkspaceEditor edits an OS Config. The World holds the saved OS Config;
 * the Worker's authoring service imports its project source, previews layer
 * changes, resolves and saves drafts and reads Kconfig catalogs. The draft
 * lives in authoringReducer and the import and layer proposal in
 * projectReducer, so an answer for an older draft, import or proposal never
 * relabels a newer one. An OS Config with no source starts with the import.
 * useBuildRun follows the saved OS Config's build through the OS build
 * service from OSBuildContext. Every piece of its state belongs to one OS
 * Config, so another workspaceKey mounts a fresh editor.
 */
export function OSWorkspaceEditor(props: OSWorkspaceEditorProps) {
  return <WorkspaceEditor key={props.workspaceKey} {...props} />
}

// WorkspaceEditor edits the one OS Config its key names.
function WorkspaceEditor({
  workspaceKey,
  worldState,
  access,
  onViewObject,
  onSaved,
  onCancelNew,
}: OSWorkspaceEditorProps) {
  const writer = access === 'writer'
  const service = use(OSAuthoringContext)
  const [model, dispatch] = useReducer(authoringReducer, undefined, () =>
    initialAuthoring(),
  )
  const [project, dispatchProject] = useReducer(projectReducer, initialProject)
  const [tab, setTab] = useState<OSEditorTab>('setup')
  const [opened, setOpened] = useState<ReadonlySet<OSEditorTab>>(
    () => new Set(['setup']),
  )
  const [changing, setChanging] = useState(false)
  const [choice, setChoice] = useState<SourceOption>()

  const saved = useSavedSession(
    service,
    worldState,
    workspaceKey,
    model,
    project,
    dispatch,
    dispatchProject,
    onSaved,
  )
  useAuthoringWatch(service, workspaceKey, dispatch)
  useImportRun(
    service,
    project.importing,
    dispatch,
    dispatchProject,
    setChanging,
  )
  usePreviewRun(service, workspaceKey, project.proposal, dispatchProject)
  useResolveRun(service, workspaceKey, model, dispatch)
  const importing = project.importing

  // Read each domain's catalog once its view first opens, for the draft's
  // sources and layer plan; a catalog is large, so Setup alone reads none.
  const catalogSource = draftSourceKey(model)
  const linux = useCatalog(
    service,
    workspaceKey,
    KconfigDomain.LINUX,
    opened.has('linux'),
    catalogSource,
  )
  const buildroot = useCatalog(
    service,
    workspaceKey,
    KconfigDomain.BUILDROOT,
    opened.has('buildroot'),
    catalogSource,
  )

  // The import form reads this Space's sources only while it shows.
  const fresh = !projectSource(model.workspace).key
  const choosing = writer && (fresh || changing)
  const sources = useProjectSources(worldState, choosing)
  const pins = useSourcePins(worldState, choosing ? choice : undefined)

  const downloads = useDownloadsPicker(
    worldState,
    model.workspace,
    tab === 'setup',
  )

  const providers = useProviderSection(
    worldState,
    workspaceKey,
    model,
    writer,
    fresh,
  )

  // Follow the saved OS Config's build on its host once it has a source to
  // build. Each host keeps its own runs.
  const buildService = use(OSBuildContext)
  const hostStatus = use(OSHostContext)?.status
  const host = hostStatus?.kind === 'ready' ? hostStatus.host : undefined
  const run = useBuildRun(
    fresh ? null : buildService,
    workspaceKey,
    model.committedRevision,
    host?.key ?? '',
  )

  // Save asks the Worker to write the resolved draft over the saved revision
  // it was made against; the Worker refuses it when the World moved on.
  async function save() {
    if (!service) return
    const revision = model.draftRevision
    dispatch({ type: 'saveRequested' })
    try {
      const response = await service.SaveDraft({
        workspaceKey,
        draftRevision: revision,
        expectedCommittedRevision: model.baseRevision,
      })
      dispatch({ type: 'saveSettled', revision, response })
    } catch (err) {
      dispatch({ type: 'saveFailed', revision, message: errorText(err) })
    }
  }

  // startImport imports the source a person chose as the draft's source.
  function startImport(req: ProjectRequest) {
    const job: ImportJob = {
      request: {
        workspaceKey,
        sourceRoot: req.sourceRoot,
        skiffWorkspaceName: req.skiffWorkspaceName,
        sourceMode: req.mode,
      },
      replace: true,
      name: req.name || undefined,
    }
    dispatchProject({ type: 'importStarted', job })
  }

  // Remember which domain views opened, so their catalogs stay read.
  function openTab(next: OSEditorTab) {
    setTab(next)
    setOpened((cur) => (cur.has(next) ? cur : new Set(cur).add(next)))
  }

  const importForm = (
    <ProjectImport
      fresh={fresh}
      writer={writer}
      sources={sources}
      source={choice}
      onSource={setChoice}
      pins={pins}
      importing={importing.kind === 'importing' && importing.job.replace}
      problem={replaceProblem(importing)}
      onImport={startImport}
      onCancel={fresh ? onCancelNew : () => setChanging(false)}
    />
  )

  // An OS Config with no source starts with the import, once the World said
  // whether one is saved.
  if (fresh)
    return (
      <NewConfigShell loading={saved.loading && !saved.value} access={access}>
        {importForm}
      </NewConfigShell>
    )

  const layers = layerSlot(model, project, dispatch, dispatchProject)

  return (
    <OSEditorView
      model={model}
      catalogs={{ linux, buildroot }}
      build={{
        phase: run.phase,
        jobKey: run.model.run?.jobKey,
        view: (
          <OSBuildView
            session={run}
            host={host}
            workspaceKey={workspaceKey}
            service={!!buildService}
            writer={writer}
            saved={canBuild(model)}
            roleOutputs={
              model.committed.sourceMode === SystemSourceMode.SPACEWAVE_OS
            }
            onViewObject={onViewObject}
          />
        ),
      }}
      layers={layers}
      systemSources={providers.section}
      linuxKconfig={providers.linuxKconfig}
      downloads={downloads}
      source={sourceSlot(changing, writer && canEdit(model), importForm, () =>
        setChanging(true),
      )}
      access={access}
      online={!!service}
      tab={tab}
      onTab={openTab}
      onWorkspace={(workspace) =>
        dispatch({ type: 'editWorkspace', workspace })
      }
      onEdit={(edits: KconfigEdit[]) => {
        for (const edit of edits) dispatch({ type: 'editSymbol', edit })
      }}
      onDiscard={() => dispatch({ type: 'discard' })}
      onKeepMine={() => dispatch({ type: 'keepMine' })}
      onResolve={() => dispatch({ type: 'resolveRequested' })}
      onSave={() => void save()}
      onViewFlowgraph={() =>
        onViewObject(model.committed.releaseObjectKey || workspaceKey)
      }
    />
  )
}

type AuthoringModel = ReturnType<typeof authoringReducer>
type AuthoringDispatch = Dispatch<Parameters<typeof authoringReducer>[1]>
type ProjectModel = ReturnType<typeof projectReducer>
type ProjectDispatch = Dispatch<Parameters<typeof projectReducer>[1]>
type Service = WorkspaceAuthoringService | null

// useSavedSession follows the saved OS Config in the World, tells the host
// once one exists and reloads its source into the OS host's session.
function useSavedSession(
  service: Service,
  worldState: Resource<IWorldState>,
  workspaceKey: string,
  model: AuthoringModel,
  project: ProjectModel,
  dispatch: AuthoringDispatch,
  dispatchProject: ProjectDispatch,
  onSaved: (() => void) | undefined,
) {
  // Follow the saved OS Config in the World. Each new snapshot settles into
  // the model while rendering, so the draft and the saved revision never
  // disagree for a paint.
  const saved = useObjectQuery(worldState, workspaceKey, workspaceQuery)
  const [seenSaved, setSeenSaved] = useState<SkiffOSWorkspace | null>(null)
  if (saved.value && saved.value !== seenSaved) {
    setSeenSaved(saved.value)
    dispatch({ type: 'saved', workspace: saved.value })
  }

  // Tell the host once the World holds a saved OS Config.
  const hasSaved = !!saved.value
  useEffect(() => {
    if (hasSaved) onSaved?.()
  }, [hasSaved, onSaved])

  // Reload the saved source into the host's session once per linked host and
  // saved key and pin, which also lists the layers it offers. The bare key
  // asks the service to pin it from the saved OS Config, so a reader may
  // reload it too. An import this editor ran for that same source on the
  // same host needs no reload, and one still running is sent again to the
  // new host by useImportRun. The draft stays in the model; the import's
  // answer sends a changed draft to the new host to resolve.
  const savedSource = projectSource(model.committed)
  const [hydrated, setHydrated] = useState<{ service: Service; id: string }>({
    service: null,
    id: '',
  })
  const lastJob =
    project.importing.kind === 'idle' ? undefined : project.importing.job
  const hostChanged = service !== hydrated.service
  if (
    service &&
    savedSource.id &&
    (hostChanged || savedSource.id !== hydrated.id)
  ) {
    setHydrated({ service, id: savedSource.id })
    const rerun = project.importing.kind === 'importing'
    if (hostChanged ? !rerun : lastJob?.request.sourceRoot !== savedSource.id)
      dispatchProject({
        type: 'importStarted',
        job: {
          request: {
            workspaceKey,
            sourceRoot: savedSource.key,
            skiffWorkspaceName: model.committed.skiffWorkspaceName,
            sourceMode: model.committed.sourceMode,
          },
          replace: false,
        },
      })
  }
  return saved
}

// useProviderSection binds a Spacewave OS Config's provider section to the
// OS sources service, and says whether its kernel's options are editable.
// Any other project has no section and keeps the Linux kernel view. The
// pickers read this Space's sources only while a change form shows.
function useProviderSection(
  worldState: Resource<IWorldState>,
  workspaceKey: string,
  model: AuthoringModel,
  writer: boolean,
  fresh: boolean,
): { section?: ReactNode; linuxKconfig: boolean } {
  const [editing, setEditing] = useState<SourceSlot>()
  const [snapshot, setSnapshot] = useState<SourceOption>()
  const [keyring, setKeyring] = useState<SourceOption>()
  // Each change form starts with no snapshot or keyring chosen.
  const onEditing = (slot: SourceSlot | undefined) => {
    setEditing(slot)
    setSnapshot(undefined)
    setKeyring(undefined)
  }
  const spacewaveOS =
    model.committed.sourceMode === SystemSourceMode.SPACEWAVE_OS
  const session = useSystemSources(
    use(OSSourcesContext),
    workspaceKey,
    model.committedRevision,
    spacewaveOS && !fresh,
  )
  const picking = editing !== undefined
  const sources = useProjectSources(worldState, picking)
  const snapshotPins = useSourcePins(worldState, picking ? snapshot : undefined)
  const keyringPins = useSourcePins(worldState, picking ? keyring : undefined)
  if (!spacewaveOS) return { linuxKconfig: true }
  const inspect = session.inspect
  return {
    linuxKconfig:
      inspect.state === 'loaded' && (inspect.value.showLinuxKconfig ?? false),
    section: (
      <SystemSources
        session={session}
        board={model.committed.board ?? ''}
        savedRevision={model.committedRevision}
        dirty={model.dirty}
        writer={writer}
        switchToSource={skiffosInput(model.committed)}
        editing={editing}
        onEditing={onEditing}
        picker={{
          sources,
          snapshot: {
            source: snapshot,
            onSource: setSnapshot,
            pins: snapshotPins,
          },
          keyring: { source: keyring, onSource: setKeyring, pins: keyringPins },
        }}
      />
    ),
  }
}

// useAuthoringWatch follows the Worker's authoring state for an OS Config.
function useAuthoringWatch(
  service: Service,
  workspaceKey: string,
  dispatch: AuthoringDispatch,
) {
  // Follow the Worker's authoring state for this OS Config, which carries
  // its layer plan and the solve of the active draft.
  const serviceRes = useResource(async () => service, [service])
  useStreamingResource(
    serviceRes,
    async function* (svc, signal) {
      if (!svc) return
      for await (const state of svc.WatchAuthoringState(
        { workspaceKey },
        signal,
      )) {
        dispatch({ type: 'state', state })
        yield state
      }
    },
    [workspaceKey],
    { reconnect: true },
  )
}

// useImportRun runs the project model's latest import.
function useImportRun(
  service: Service,
  importing: ProjectModel['importing'],
  dispatch: AuthoringDispatch,
  dispatchProject: ProjectDispatch,
  setChanging: (changing: boolean) => void,
) {
  // Run the latest import. A newer import aborts this one, and the project
  // model drops an answer for any other import.
  const importSeq = importing.kind === 'importing' ? importing.seq : 0
  useResource(
    async (signal) => {
      if (importing.kind !== 'importing') return null
      const { seq, job } = importing
      if (!service) {
        dispatchProject({ type: 'importFailed', seq, problem: noWorkerProblem })
        return null
      }
      try {
        const resp = await service.ImportProject(job.request, signal)
        if (signal.aborted) return null
        if (!resp.state) throw new Error('the Worker sent no project')
        dispatch({
          type: 'imported',
          state: resp.state,
          replace: job.replace,
          name: job.name,
        })
        dispatchProject({
          type: 'imported',
          seq,
          available: resp.availableLayers ?? [],
        })
        if (job.replace) setChanging(false)
      } catch (err) {
        if (!signal.aborted)
          dispatchProject({
            type: 'importFailed',
            seq,
            problem: sourceProblem(err),
          })
      }
      return null
    },
    [service, importSeq],
  )
}

// usePreviewRun previews the latest layer proposal.
function usePreviewRun(
  service: Service,
  workspaceKey: string,
  proposal: ProjectModel['proposal'],
  dispatchProject: ProjectDispatch,
) {
  // Preview the latest layer proposal with the Worker.
  const previewSeq = proposal?.preview.kind === 'pending' ? proposal.seq : 0
  useResource(
    async (signal) => {
      if (!proposal || !previewSeq) return null
      if (!service) {
        dispatchProject({
          type: 'previewFailed',
          seq: previewSeq,
          problem: noWorkerProblem,
        })
        return null
      }
      try {
        const resp = await service.PreviewLayers(
          { workspaceKey, board: proposal.board, layers: proposal.layers },
          signal,
        )
        if (signal.aborted) return null
        if (!resp.layerPlan) throw new Error('the Worker sent no layer plan')
        dispatchProject({
          type: 'previewed',
          seq: previewSeq,
          plan: resp.layerPlan,
        })
      } catch (err) {
        if (!signal.aborted)
          dispatchProject({
            type: 'previewFailed',
            seq: previewSeq,
            problem: sourceProblem(err),
          })
      }
      return null
    },
    [service, workspaceKey, previewSeq],
  )
}

// useResolveRun resolves the active draft.
function useResolveRun(
  service: Service,
  workspaceKey: string,
  model: AuthoringModel,
  dispatch: AuthoringDispatch,
) {
  // A draft left waiting because no Worker was reachable resolves again
  // once one connects.
  const [linked, setLinked] = useState(service)
  if (linked !== service) {
    setLinked(service)
    if (service && model.solve.state?.case === 'stale')
      dispatch({ type: 'resolveRequested' })
  }

  // Resolve the active draft while it waits for an answer. A new draft
  // aborts the request for the older one, and the reducer drops any answer
  // that is not for the active revision. The request carries the saved
  // revision the draft was made against, which the Worker fences Save on.
  const resolving = model.solve.state?.case === 'running'
  useResource(
    async (signal) => {
      if (!resolving) return null
      const revision = model.draftRevision
      if (!service) {
        dispatch({ type: 'workerLost', revision, reason: noWorker })
        return null
      }
      try {
        const resp = await service.ResolveDraft(
          {
            workspaceKey,
            draftRevision: revision,
            baseCommittedRevision: model.baseRevision,
            workspace: model.workspace,
            edits: model.edits,
            domains: [KconfigDomain.BUILDROOT, KconfigDomain.LINUX],
          },
          signal,
        )
        if (signal.aborted) return null
        if (resp.solveState)
          dispatch({ type: 'solved', state: resp.solveState })
        else
          dispatch({
            type: 'solveFailed',
            revision,
            message: 'The Worker sent no answer.',
          })
      } catch (err) {
        if (!signal.aborted)
          dispatch({ type: 'solveFailed', revision, message: errorText(err) })
      }
      return null
    },
    [service, workspaceKey, resolving, model.draftRevision],
  )
}

// layerSlot binds the layer browser to the project model: a proposal
// previews first, and Apply moves it into the draft only once nothing
// blocks it.
function layerSlot(
  model: AuthoringModel,
  project: ProjectModel,
  dispatch: AuthoringDispatch,
  dispatchProject: ProjectDispatch,
): LayerBrowserSlot {
  const { importing, proposal } = project
  return {
    importing,
    proposal,
    onPropose: (board, next) =>
      dispatchProject({ type: 'proposed', board, layers: next }),
    onApply: () => {
      if (!proposal || applyBlock(proposal)) return
      dispatch({
        type: 'editWorkspace',
        workspace: {
          ...model.workspace,
          board: proposal.board,
          layers: proposal.layers,
        },
      })
      dispatchProject({ type: 'proposalClosed' })
    },
    onCancel: () => dispatchProject({ type: 'proposalClosed' }),
    onRetryImport:
      importing.kind === 'failed'
        ? () => dispatchProject({ type: 'importStarted', job: importing.job })
        : undefined,
  }
}

// replaceProblem is why a source change failed; a failed reload of the saved
// source shows in the layer browser instead.
function replaceProblem(importing: ProjectModel['importing']) {
  return importing.kind === 'failed' && importing.job.replace
    ? importing.problem
    : undefined
}

// sourceSlot is Setup's source press: the import form while changing, the
// press that opens it for a writer who may edit, and nothing otherwise.
function sourceSlot(
  changing: boolean,
  editable: boolean,
  importForm: ReactNode,
  onChange: () => void,
): ReactNode {
  if (changing) return importForm
  return editable ? <ChangeSourceButton onPress={onChange} /> : undefined
}

// NewConfigShell frames an OS Config with no source yet: loading until the
// World says whether one is saved, checking access until the Space says,
// then the import form.
function NewConfigShell(props: {
  loading: boolean
  access: EditorAccess
  children: ReactNode
}) {
  if (props.loading) return <EditorShell description="Loading" />
  if (props.access === 'pending')
    return <EditorShell description="Checking access" />
  return (
    <EditorShell description="No project source">{props.children}</EditorShell>
  )
}

// ChangeSourceButton opens the import form over an imported OS Config.
function ChangeSourceButton(props: { onPress: () => void }) {
  return (
    <button
      type="button"
      onClick={props.onPress}
      className={`${pressClass} self-start`}
    >
      <LuFolderInput aria-hidden />
      Change source
    </button>
  )
}

// EditorShell frames the editor before an OS Config has a project source.
function EditorShell(props: { description: string; children?: ReactNode }) {
  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <ViewerBar
        icon={<LuCpu />}
        title="OS Config"
        description={<span>{props.description}</span>}
      />
      <OSHostPicker />
      <div className="viewer-inset min-h-0 flex-1 overflow-y-auto">
        {props.children}
      </div>
    </div>
  )
}

// draftSourceKey names what a catalog is read for: the draft's source keys
// and pins and its layer plan. The Worker reads the catalog from the source
// its session imported, so a new import or layer change reads it again.
function draftSourceKey(m: AuthoringModel): string {
  const ws = m.workspace
  return [
    ws.skiffosSourceKey,
    ws.skiffosRevision,
    ws.buildrootSourceKey,
    ws.buildrootRevision,
    ws.linuxRevision,
    m.layerPlan?.planDigest,
  ].join('\n')
}

// useCatalog reads one domain's catalog for the draft's source once wanted.
// A read for a newer source shows loading, never the older catalog.
function useCatalog(
  service: WorkspaceAuthoringService | null,
  workspaceKey: string,
  domain: KconfigDomain,
  wanted: boolean,
  source: string,
): KconfigCatalogState {
  const res = useResource(
    async (signal) => {
      if (!wanted || !service) return null
      const resp = await service.GetCatalog({ workspaceKey, domain }, signal)
      if (!resp.catalog) throw new Error('the Worker sent no catalog')
      return resp.catalog
    },
    [service, workspaceKey, domain, wanted, source],
  )
  if (!service) return { state: 'failed', message: noWorker }
  if (res.loading) return { state: 'loading' }
  if (res.value) return { state: 'loaded', catalog: res.value }
  if (res.error)
    return { state: 'failed', message: res.error.message, retry: res.retry }
  return { state: 'loading' }
}

// errorText states a thrown error for a person.
function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

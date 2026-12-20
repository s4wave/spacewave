import { useState, type ReactNode } from 'react'
import {
  LuCpu,
  LuGitBranch,
  LuRefreshCw,
  LuSave,
  LuUndo2,
} from 'react-icons/lu'

import {
  KconfigDomain,
  type KconfigEdit,
} from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'
import type { SkiffOSWorkspace } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'
import {
  ViewerBar,
  type ViewerBarAction,
} from '@s4wave/web/object/ViewerBar.js'
import { Badge } from '@s4wave/web/ui/badge.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'

import {
  canEdit,
  canSave,
  domainEdits,
  domainResolution,
  type AuthoringModel,
} from './authoring-model.js'
import type { BuildPhase } from './build-run.js'
import type { EditorAccess } from './editor-access.js'
import { editorChip } from './editor-status.js'
import { EditorNotices } from './EditorNotices.js'
import {
  KconfigEditor,
  type KconfigCatalogState,
} from './kconfig/KconfigEditor.js'
import { KconfigResolution } from './kconfig/KconfigResolution.js'
import type { DownloadsPicker } from './OfflineDownloads.js'
import { OSHostPicker } from './OSHostPicker.js'
import { OSSetupForm, type LayerBrowserSlot } from './OSSetupForm.js'

/** OSEditorTab is the view of the OS Editor: Setup, a Kconfig domain or Build. */
export type OSEditorTab = 'setup' | 'linux' | 'buildroot' | 'build'

/** OSEditorBuild is the saved OS Config's build: its phase and its view. */
export interface OSEditorBuild {
  phase: BuildPhase
  jobKey?: string
  // view is the Build view, drawn only while its tab shows.
  view: ReactNode
}

/** OSEditorCatalogs holds the catalog load of each Kconfig domain. */
interface OSEditorCatalogs {
  linux: KconfigCatalogState
  buildroot: KconfigCatalogState
}

/** OSEditorViewProps draws one OS Config draft and its presses. */
export interface OSEditorViewProps {
  model: AuthoringModel
  catalogs: OSEditorCatalogs
  build: OSEditorBuild
  // layers drives Setup's layer browser; source is the press that changes
  // the project's source.
  layers: LayerBrowserSlot
  source?: ReactNode
  // systemSources is a Spacewave OS Config's provider section in Setup.
  // linuxKconfig is false when its kernel is prebuilt, which hides the
  // Linux kernel view: its options cannot be edited.
  systemSources?: ReactNode
  linuxKconfig?: boolean
  // downloads is Setup's offline downloads section, when the owner reads
  // the Space for it.
  downloads?: DownloadsPicker
  // access is what the Space lets the person do; only a writer sees a
  // write press, and a pending person sees none until the Space says.
  access: EditorAccess
  // online is false while no Worker is reachable: Save and Resolve again
  // hide, and the draft waits.
  online: boolean
  // tab is the view shown; onTab asks for another, so the owner can read a
  // domain's catalog only once its view opens.
  tab: OSEditorTab
  onTab: (next: OSEditorTab) => void
  onWorkspace: (next: SkiffOSWorkspace) => void
  onEdit: (edits: KconfigEdit[]) => void
  onDiscard: () => void
  // onKeepMine keeps the draft over a newer save, moving its fence there.
  onKeepMine: () => void
  onResolve: () => void
  onSave: () => void
  onViewFlowgraph: () => void
}

// accessNote is the bar's word for access short of writing.
const accessNote: Record<EditorAccess, string> = {
  pending: ', checking access',
  reader: ', read only',
  writer: '',
}

const tabs: { id: OSEditorTab; label: string }[] = [
  { id: 'setup', label: 'Setup' },
  { id: 'linux', label: 'Linux kernel' },
  { id: 'buildroot', label: 'Buildroot' },
  { id: 'build', label: 'Build' },
]

// tabDomain maps a Kconfig view to its domain.
const tabDomain = {
  linux: KconfigDomain.LINUX,
  buildroot: KconfigDomain.BUILDROOT,
} as const

/**
 * OSEditorView edits one OS Config: Setup for its board, layers and build
 * options, and one view per Kconfig domain for Linux and Buildroot options.
 * Every edit makes a new draft that a Worker resolves; Save writes a draft
 * only after the Worker resolved and verified it, and the Build view plans
 * and builds the saved OS Config, reading Succeeded only once the build
 * service verified every output.
 * The presses come from the model alone, as OSEditor.tla specifies.
 */
export function OSEditorView({
  model,
  catalogs,
  build,
  layers,
  source,
  systemSources,
  linuxKconfig,
  downloads,
  access,
  online,
  tab: askedTab,
  onTab,
  onWorkspace,
  onEdit,
  onDiscard,
  onKeepMine,
  onResolve,
  onSave,
  onViewFlowgraph,
}: OSEditorViewProps) {
  const [reveal, setReveal] = useState<{ name: string; seq: number }>()
  const writer = access === 'writer'
  const editable = writer && canEdit(model)
  const { tab, shownTabs } = viewTabs(askedTab, linuxKconfig)

  // Open an option a diagnostic or a resolution row names, in its domain.
  function openSymbol(name: string) {
    const domainTab = name.startsWith('BR2_') ? 'buildroot' : 'linux'
    if (tab !== domainTab) onTab(domainTab)
    setReveal((r) => ({ name, seq: (r?.seq ?? 0) + 1 }))
  }

  // The chip follows the catalog of the domain view shown.
  const catalog =
    tab === 'linux' || tab === 'buildroot' ? catalogs[tab].state : 'loaded'
  const chip = editorChip(model, catalog, build.phase, online)
  const actions = editorActions({
    model,
    writer,
    online,
    onDiscard,
    onResolve,
    onSave,
    onViewFlowgraph,
  })
  const ws = model.workspace
  const layerCount = ws.layers?.length ?? 0

  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <ViewerBar
        icon={<LuCpu />}
        title={ws.name || 'OS Config'}
        state={<Badge variant={chip.variant}>{chip.label}</Badge>}
        description={
          <span>
            {ws.board || 'No board'}, {layerCount}{' '}
            {layerCount === 1 ? 'layer' : 'layers'}
            {accessNote[access]}
          </span>
        }
        choice={{
          label: 'View',
          options: shownTabs,
          value: tab,
          onChange: (id) => onTab(id as OSEditorTab),
          unfold: 'xl',
        }}
        actions={actions}
        details={{
          label: 'OS Config',
          facts: (
            <>
              <FactRow
                label="Saved revision"
                value={String(model.committedRevision)}
                kind="text"
              />
              <FactRow
                label="Draft revision"
                value={String(model.draftRevision)}
                kind="text"
              />
              <FactRow label="Plan" value={model.layerPlan?.planDigest ?? ''} />
              <FactRow label="Build job" value={build.jobKey ?? ''} />
            </>
          ),
        }}
      />

      <OSHostPicker />

      <EditorNotices
        model={model}
        online={online}
        behind={writer ? { onKeepMine, onDiscard } : undefined}
        onSelect={openSymbol}
      />

      <div className="viewer-inset min-h-0 flex-1 overflow-y-auto">
        {tab === 'setup' ? (
          <OSSetupForm
            workspace={ws}
            layerPlan={model.layerPlan}
            layerPlanStale={
              model.solve.state?.case !== 'resolved' && !!model.layerPlan
            }
            editable={editable}
            onChange={onWorkspace}
            layers={layers}
            source={source}
            systemSources={systemSources}
            downloads={downloads}
          />
        ) : tab === 'build' ? (
          build.view
        ) : (
          <DomainView
            key={tab}
            domain={tabDomain[tab]}
            model={model}
            catalog={catalogs[tab]}
            editable={editable}
            reveal={reveal}
            onEdit={onEdit}
            onSelect={openSymbol}
          />
        )}
      </div>
    </div>
  )
}

// viewTabs lists the views offered and picks the one drawn: the Linux kernel
// view hides, and Setup shows instead, while the kernel's options cannot be
// edited.
function viewTabs(asked: OSEditorTab, linuxKconfig: boolean | undefined) {
  if (linuxKconfig !== false) return { tab: asked, shownTabs: tabs }
  return {
    tab: asked === 'linux' ? 'setup' : asked,
    shownTabs: tabs.filter((t) => t.id !== 'linux'),
  }
}

// DomainView lays one domain's editor beside its resolution from a 42rem
// pane, and the resolution under the editor below it.
function DomainView(props: {
  domain: KconfigDomain
  model: AuthoringModel
  catalog: KconfigCatalogState
  editable: boolean
  reveal?: { name: string; seq: number }
  onEdit: (edits: KconfigEdit[]) => void
  onSelect: (name: string) => void
}) {
  const { resolution, stale } = domainResolution(props.model, props.domain)
  return (
    <div className="@pane-2xl:grid-cols-os-domain grid gap-4">
      <KconfigEditor
        domain={props.domain}
        catalog={props.catalog}
        resolution={resolution}
        resolutionStale={stale}
        edits={domainEdits(props.model, props.domain)}
        editable={props.editable}
        onEdit={props.onEdit}
        reveal={props.reveal}
      />
      <KconfigResolution
        domain={props.domain}
        resolution={resolution}
        stale={stale}
        resolving={props.model.solve.state?.case === 'running'}
        onSelect={props.onSelect}
      />
    </div>
  )
}

// editorActions lists the presses the model allows, as OSEditor.tla's Shown:
// a press that cannot work is left out, and one whose action runs is shown
// disabled with a label saying so. Save and Resolve again need a Worker.
function editorActions(p: {
  model: AuthoringModel
  writer: boolean
  online: boolean
  onDiscard: () => void
  onResolve: () => void
  onSave: () => void
  onViewFlowgraph: () => void
}): ViewerBarAction[] {
  const { model, writer } = p
  const out: ViewerBarAction[] = []
  if (!writer) {
    out.push({
      id: 'flowgraph',
      label: 'View Flowgraph',
      icon: <LuGitBranch />,
      onClick: p.onViewFlowgraph,
      fold: 'menu',
    })
    return out
  }
  const saving = model.save.kind === 'saving'

  // Save a resolved, verified draft.
  if (saving) {
    out.push({
      id: 'save',
      label: 'Saving…',
      icon: <LuSave />,
      onClick: p.onSave,
      disabled: true,
      variant: 'primary',
    })
  } else if (canSave(model) && p.online) {
    out.push({
      id: 'save',
      label: 'Save',
      icon: <LuSave />,
      onClick: p.onSave,
      variant: 'primary',
    })
  }

  // Ask the Worker again after a failed solve.
  if (model.solve.state?.case === 'failed' && p.online) {
    out.push({
      id: 'resolve',
      label: 'Resolve again',
      icon: <LuRefreshCw />,
      onClick: p.onResolve,
    })
  }

  // Drop the draft for the saved OS Config.
  if (model.dirty && !saving) {
    out.push({
      id: 'discard',
      label: 'Discard',
      icon: <LuUndo2 />,
      onClick: p.onDiscard,
      fold: 'md',
    })
  }

  out.push({
    id: 'flowgraph',
    label: 'View Flowgraph',
    icon: <LuGitBranch />,
    onClick: p.onViewFlowgraph,
    fold: 'menu',
  })
  return out
}

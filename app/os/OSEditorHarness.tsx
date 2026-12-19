import { useReducer, useState } from 'react'

import type { KconfigEdit } from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'

import { authoringReducer, type AuthoringModel } from './authoring-model.js'
import type { EditorAccess } from './editor-access.js'
import type { KconfigCatalogState } from './kconfig/KconfigEditor.js'
import {
  available,
  buildrootCatalog,
  linuxCatalog,
  loaded,
  previewPlan,
} from './os-editor-fixtures.js'
import {
  OSEditorView,
  type OSEditorBuild,
  type OSEditorTab,
} from './OSEditorView.js'
import {
  applyBlock,
  projectReducer,
  type ImportPhase,
} from './project-model.js'

export interface OSEditorHarnessProps {
  start: AuthoringModel
  tab?: OSEditorTab
  build?: OSEditorBuild
  importing?: ImportPhase
  catalogs?: { linux: KconfigCatalogState; buildroot: KconfigCatalogState }
  // access defaults to writer and online to a reachable Worker.
  access?: EditorAccess
  online?: boolean
  onEdit?: (edits: KconfigEdit[]) => void
  onTab?: (tab: OSEditorTab) => void
  onSave?: () => void
}

const job = { request: { workspaceKey: 'os/workspace/lab' }, replace: false }

// noBuild is a Build view with no run yet.
const noBuild: OSEditorBuild = { phase: 'none', view: <p>No build yet.</p> }

// OSEditorHarness owns the tab, the model and the layer proposal as
// OSWorkspaceEditor does, with no Worker: an edit leaves the draft resolving
// until a test answers it, and a proposal's preview comes from previewPlan.
export function OSEditorHarness(p: OSEditorHarnessProps) {
  const [m, dispatch] = useReducer(authoringReducer, p.start)
  const [project, dispatchProject] = useReducer(projectReducer, {
    seq: 1,
    importing: p.importing ?? { kind: 'ready', seq: 1, job, available },
  })
  const [tab, setTab] = useState<OSEditorTab>(p.tab ?? 'setup')
  const proposal = project.proposal
  return (
    <OSEditorView
      model={m}
      catalogs={
        p.catalogs ?? {
          linux: loaded(linuxCatalog),
          buildroot: loaded(buildrootCatalog),
        }
      }
      build={p.build ?? noBuild}
      layers={{
        importing: project.importing,
        proposal,
        onPropose: (board, layers) => {
          dispatchProject({ type: 'proposed', board, layers })
          dispatchProject({
            type: 'previewed',
            seq: project.seq + 1,
            plan: previewPlan(board, layers),
          })
        },
        onApply: () => {
          if (!proposal || applyBlock(proposal)) return
          dispatch({
            type: 'editWorkspace',
            workspace: {
              ...m.workspace,
              board: proposal.board,
              layers: proposal.layers,
            },
          })
          dispatchProject({ type: 'proposalClosed' })
        },
        onCancel: () => dispatchProject({ type: 'proposalClosed' }),
      }}
      access={p.access ?? 'writer'}
      online={p.online ?? true}
      tab={tab}
      onTab={(next) => {
        p.onTab?.(next)
        setTab(next)
      }}
      onWorkspace={(workspace) =>
        dispatch({ type: 'editWorkspace', workspace })
      }
      onEdit={(edits) => {
        p.onEdit?.(edits)
        for (const edit of edits) dispatch({ type: 'editSymbol', edit })
      }}
      onDiscard={() => dispatch({ type: 'discard' })}
      onKeepMine={() => dispatch({ type: 'keepMine' })}
      onResolve={() => dispatch({ type: 'resolveRequested' })}
      onSave={p.onSave ?? (() => {})}
      onViewFlowgraph={() => {}}
    />
  )
}

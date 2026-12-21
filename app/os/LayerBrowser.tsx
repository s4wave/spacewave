import { useId, useState } from 'react'
import {
  LuArrowDown,
  LuArrowUp,
  LuCircleAlert,
  LuPlus,
  LuRefreshCw,
  LuTrash2,
} from 'react-icons/lu'

import type {
  LayerPlan,
  ResolvedLayer,
} from '@go/github.com/s4wave/spacewave/os/workspace/authoring.pb.js'
import type { SkiffOSLayer } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'

import { LayerPlanView } from './LayerPlanView.js'
import {
  applyBlock,
  duplicateLayers,
  layerImpact,
  type ImportPhase,
  type Proposal,
} from './project-model.js'
import { fieldClass, iconPressClass, pressClass } from './setup-styles.js'

/** LayerBrowserProps edits an OS Config's board and layers. */
export interface LayerBrowserProps {
  // board and layers are the draft's; plan is the Worker's latest merge
  // order for them, and planStale marks one for an older draft.
  board: string
  layers: SkiffOSLayer[]
  plan?: LayerPlan
  planStale: boolean
  // importing holds the layers the project's source offers.
  importing: ImportPhase
  // proposal is a change the Worker is previewing before it joins the draft.
  proposal?: Proposal
  editable: boolean
  onPropose: (board: string, layers: SkiffOSLayer[]) => void
  onApply: () => void
  onCancel: () => void
  onRetryImport?: () => void
}

/**
 * LayerBrowser picks the board and layers from the ones the project's source
 * offers. A change is first a proposal the Worker previews: the merge order
 * with every dependency, what the change adds, drops and moves, and any
 * duplicate, cycle or missing layer. Apply makes the previewed change a
 * draft edit; it stays off while the preview runs or reports a problem.
 */
export function LayerBrowser(p: LayerBrowserProps) {
  const board = p.proposal?.board ?? p.board
  const layers = p.proposal?.layers ?? p.layers
  const available = p.importing.kind === 'ready' ? p.importing.available : []
  const boards = useId()

  // propose replaces the board or the layer list as one proposal.
  function propose(next: SkiffOSLayer[], nextBoard = board) {
    p.onPropose(nextBoard, next)
  }
  // move swaps a layer with its neighbor.
  function move(index: number, delta: -1 | 1) {
    const next = [...layers]
    const [item] = next.splice(index, 1)
    next.splice(index + delta, 0, item)
    propose(next)
  }

  return (
    <section aria-label="Board and layers" className="flex flex-col gap-3">
      <BoardField
        key={board}
        board={board}
        listId={boards}
        available={available}
        editable={p.editable}
        onCommit={(b) => b !== board && propose(layers, b)}
      />
      <ChosenLayers
        layers={layers}
        available={available}
        editable={p.editable}
        onMove={move}
        onRemove={(i) => propose(layers.filter((_, j) => j !== i))}
      />
      {p.editable && (
        <AvailableLayers
          importing={p.importing}
          chosen={layers}
          onAdd={(name) => propose([...layers, { name }])}
          onRetry={p.onRetryImport}
        />
      )}
      {p.proposal ? (
        <ProposalPanel
          proposal={p.proposal}
          current={p.plan}
          onApply={p.onApply}
          onCancel={p.onCancel}
        />
      ) : (
        <LayerPlanView
          plan={p.plan}
          stale={p.planStale}
          editable={p.editable}
        />
      )}
    </section>
  )
}

// BoardField names the target board, suggesting the source's layers; the
// board changes when the field is left or Enter is pressed.
function BoardField(props: {
  board: string
  listId: string
  available: ResolvedLayer[]
  editable: boolean
  onCommit: (board: string) => void
}) {
  // The parent keys this field by board, so a new board resets the text.
  const commit = (text: string) => props.onCommit(text.trim())
  return (
    <label className="flex flex-col gap-1">
      <span className="text-foreground-alt">Board</span>
      <input
        type="text"
        aria-label="Target board"
        list={props.listId}
        defaultValue={props.board}
        disabled={!props.editable}
        onBlur={(e) => commit(e.currentTarget.value)}
        onKeyDown={(e) => e.key === 'Enter' && commit(e.currentTarget.value)}
        placeholder={props.available.length ? 'Choose a board layer' : 'pi/4'}
        className={fieldClass}
      />
      <datalist id={props.listId}>
        {props.available.map((l) => (
          <option key={l.name} value={l.name}>
            {l.description}
          </option>
        ))}
      </datalist>
    </label>
  )
}

// ChosenLayers orders the chosen layers and removes one; a layer chosen
// twice is marked.
function ChosenLayers(props: {
  layers: SkiffOSLayer[]
  available: ResolvedLayer[]
  editable: boolean
  onMove: (index: number, delta: -1 | 1) => void
  onRemove: (index: number) => void
}) {
  const dup = new Set(duplicateLayers(props.layers))
  const byName = new Map(props.available.map((l) => [l.name ?? '', l]))
  const { layers } = props
  // A layer chosen twice keys by its name and which time it appears, so a
  // row keeps its key when another layer moves past it.
  const seen = new Map<string, number>()
  const keys = layers.map((l) => {
    const n = seen.get(l.name ?? '') ?? 0
    seen.set(l.name ?? '', n + 1)
    return `${l.name ?? ''}#${n}`
  })
  return (
    <div className="flex flex-col gap-1">
      <h3 className="text-foreground-alt font-medium">Chosen layers</h3>
      {layers.length === 0 ? (
        <p className="text-foreground-alt/60">No layers chosen yet.</p>
      ) : (
        <ol aria-label="Chosen layers" className="flex flex-col">
          {layers.map((layer, index) => {
            const name = layer.name ?? ''
            const deps = byName.get(name)?.directDependencies ?? []
            return (
              <li
                key={keys[index]}
                className="border-foreground/6 min-h-viewer-row flex items-baseline justify-between gap-2 border-b py-1 last:border-b-0"
              >
                <div className="flex min-w-0 flex-col">
                  <span className="truncate font-mono">{name}</span>
                  {dup.has(name) && (
                    <span className="text-destructive">Chosen twice</span>
                  )}
                  {deps.length > 0 && (
                    <span className="text-foreground-alt/60 truncate">
                      Needs {deps.join(', ')}
                    </span>
                  )}
                </div>
                {props.editable && (
                  <div className="flex shrink-0 items-center">
                    <button
                      type="button"
                      aria-label={`Move ${name} up`}
                      disabled={index === 0}
                      onClick={() => props.onMove(index, -1)}
                      className={iconPressClass}
                    >
                      <LuArrowUp />
                    </button>
                    <button
                      type="button"
                      aria-label={`Move ${name} down`}
                      disabled={index === layers.length - 1}
                      onClick={() => props.onMove(index, 1)}
                      className={iconPressClass}
                    >
                      <LuArrowDown />
                    </button>
                    <button
                      type="button"
                      aria-label={`Remove ${name}`}
                      onClick={() => props.onRemove(index)}
                      className={iconPressClass}
                    >
                      <LuTrash2 />
                    </button>
                  </div>
                )}
              </li>
            )
          })}
        </ol>
      )}
    </div>
  )
}

// AvailableLayers lists the source's layers with their descriptions and
// dependencies, filtered by a search, each one addable once.
function AvailableLayers(props: {
  importing: ImportPhase
  chosen: SkiffOSLayer[]
  onAdd: (name: string) => void
  onRetry?: () => void
}) {
  const [query, setQuery] = useState('')
  const { importing } = props
  if (importing.kind === 'idle') {
    return (
      <p className="text-foreground-alt/60">
        Import the project source to browse its layers.
      </p>
    )
  }
  if (importing.kind === 'importing') {
    return (
      <p role="status" className="text-foreground-alt">
        Reading the layers in this source…
      </p>
    )
  }
  if (importing.kind === 'failed') {
    return (
      <div role="alert" className="text-destructive flex items-center gap-2">
        <LuCircleAlert aria-hidden className="size-3.5 shrink-0" />
        <span className="min-w-0 flex-1">
          Could not read the source&apos;s layers: {importing.problem.text}
        </span>
        {props.onRetry && (
          <button type="button" onClick={props.onRetry} className={pressClass}>
            <LuRefreshCw aria-hidden />
            Try again
          </button>
        )}
      </div>
    )
  }
  const chosen = new Set(props.chosen.map((l) => l.name ?? ''))
  const q = query.trim().toLowerCase()
  const shown = importing.available.filter(
    (l) =>
      !q ||
      (l.name ?? '').toLowerCase().includes(q) ||
      (l.description ?? '').toLowerCase().includes(q),
  )
  return (
    <div className="flex flex-col gap-1">
      <h3 className="text-foreground-alt font-medium">
        Layers in this source ({importing.available.length})
      </h3>
      <input
        type="search"
        aria-label="Find a layer"
        value={query}
        onChange={(e) => setQuery(e.target.value)}
        placeholder="Find a layer"
        className={fieldClass}
      />
      {shown.length === 0 ? (
        <p className="text-foreground-alt/60">
          {importing.available.length
            ? 'No layer matches.'
            : 'This source offers no layers.'}
        </p>
      ) : (
        <ul
          aria-label="Layers in this source"
          className="border-foreground/6 flex max-h-64 flex-col overflow-y-auto rounded border"
        >
          {shown.map((l) => {
            const name = l.name ?? ''
            const deps = l.directDependencies ?? []
            return (
              <li
                key={name}
                className="border-foreground/6 min-h-viewer-row flex items-baseline justify-between gap-2 border-b px-2 py-1 last:border-b-0"
              >
                <div className="flex min-w-0 flex-col">
                  <span className="truncate font-mono">{name}</span>
                  {l.description && (
                    <span className="text-foreground-alt truncate">
                      {l.description}
                    </span>
                  )}
                  {deps.length > 0 && (
                    <span className="text-foreground-alt/60 truncate">
                      Needs {deps.join(', ')}
                    </span>
                  )}
                </div>
                {chosen.has(name) ? (
                  <span className="text-foreground-alt/60 shrink-0">
                    Chosen
                  </span>
                ) : (
                  <button
                    type="button"
                    aria-label={`Add ${name}`}
                    onClick={() => props.onAdd(name)}
                    className={pressClass}
                  >
                    <LuPlus aria-hidden />
                    Add
                  </button>
                )}
              </li>
            )
          })}
        </ul>
      )}
    </div>
  )
}

// ProposalPanel shows a proposal's preview: what it changes in the merge
// order, why it cannot apply yet, and the proposed merge order.
function ProposalPanel(props: {
  proposal: Proposal
  current?: LayerPlan
  onApply: () => void
  onCancel: () => void
}) {
  const { proposal } = props
  const block = applyBlock(proposal)
  const preview = proposal.preview
  const impact =
    preview.kind === 'ready' ? layerImpact(props.current, preview.plan) : null
  // A blocked plan states its own problems below; the reason repeats only
  // what the plan does not say.
  const planSaysBlock =
    preview.kind === 'ready' &&
    (preview.plan.blocked ?? false) &&
    duplicateLayers(proposal.layers).length === 0
  return (
    <section
      aria-label="Proposed layers"
      className="border-foreground/10 flex flex-col gap-2 rounded border p-2"
    >
      <h3 className="text-foreground-alt font-medium">Proposed change</h3>
      {impact && <ImpactList impact={impact} />}
      {block && !planSaysBlock && (
        <p
          role={preview.kind === 'pending' ? 'status' : 'alert'}
          className={
            preview.kind === 'pending'
              ? 'text-foreground-alt'
              : 'text-destructive'
          }
        >
          {block}
        </p>
      )}
      {preview.kind === 'ready' && (
        <LayerPlanView plan={preview.plan} stale={false} />
      )}
      <div className="flex flex-wrap gap-2">
        <button
          type="button"
          disabled={!!block}
          onClick={props.onApply}
          className={pressClass}
        >
          Apply layers
        </button>
        <button type="button" onClick={props.onCancel} className={pressClass}>
          Cancel
        </button>
      </div>
    </section>
  )
}

// ImpactList states what a proposal adds, drops and moves, or that the merge
// order stays the same.
function ImpactList({ impact }: { impact: ReturnType<typeof layerImpact> }) {
  const rows: [string, string[]][] = [
    ['Adds', impact.added],
    ['Drops', impact.dropped],
    ['Moves', impact.moved],
  ]
  const shown = rows.filter(([, names]) => names.length > 0)
  if (shown.length === 0)
    return (
      <p className="text-foreground-alt">The merge order stays the same.</p>
    )
  return (
    <dl
      aria-label="Change to the merge order"
      className="flex flex-col gap-0.5"
    >
      {shown.map(([label, names]) => (
        <div key={label} className="flex gap-2">
          <dt className="text-foreground-alt w-12 shrink-0">{label}</dt>
          <dd className="min-w-0 font-mono break-words">{names.join(', ')}</dd>
        </div>
      ))}
    </dl>
  )
}

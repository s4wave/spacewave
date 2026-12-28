import { useEffect, useState, type ReactNode } from 'react'
import { LuCirclePlus } from 'react-icons/lu'

import type {
  FlowgraphNodeTemplate,
  GetFlowgraphCatalogResponse,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import { cn } from '@s4wave/web/style/utils.js'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@s4wave/web/ui/Popover.js'

import { nodeStep, type FlowgraphGraph } from './flowgraphGraph.js'
import { newNodeId } from './flowgraphNodeEdit.js'
import type { FlowgraphEditor } from './useFlowgraphEditor.js'

// CatalogRead is the graph's catalog, or why it cannot be read.
type CatalogRead =
  | { kind: 'loading' }
  | { kind: 'ready'; catalog: GetFlowgraphCatalogResponse }
  | { kind: 'failed'; message: string }

// useCatalog reads the catalog once per mount.
function useCatalog(read: FlowgraphEditor['catalog']): CatalogRead {
  const [state, setState] = useState<CatalogRead>({ kind: 'loading' })
  useEffect(() => {
    const abort = new AbortController()
    read(abort.signal).then(
      (catalog) => {
        if (!abort.signal.aborted) setState({ kind: 'ready', catalog })
      },
      (err: unknown) => {
        if (abort.signal.aborted) return
        const message = err instanceof Error ? err.message : String(err)
        setState({ kind: 'failed', message })
      },
    )
    return () => abort.abort()
  }, [read])
  return state
}

/**
 * FlowgraphAddNode is the press that opens the list of nodes to add. Picking
 * one adds it to the graph and selects it, where the inspector binds its
 * object and Device.
 */
export function FlowgraphAddNode({
  graph,
  editor,
  onAdded,
  children,
}: {
  graph: FlowgraphGraph
  editor: FlowgraphEditor
  onAdded: (nodeId: string) => void
  // children is the button that opens the list.
  children: ReactNode
}) {
  const [open, setOpen] = useState(false)
  const add = async (template: FlowgraphNodeTemplate) => {
    if (!template.node) return
    const nodeId = newNodeId(template.name ?? '', graph)
    setOpen(false)
    const added = await editor.apply({ setNodes: { [nodeId]: template.node } })
    if (added) onAdded(nodeId)
  }
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>{children}</PopoverTrigger>
      <PopoverContent
        align="start"
        aria-label="Add node"
        className="max-h-96 w-72 overflow-y-auto"
      >
        <TemplateList read={editor.catalog} busy={editor.busy} onPick={add} />
      </PopoverContent>
    </Popover>
  )
}

// TemplateList lists the nodes to add: operations, then services.
function TemplateList({
  read,
  busy,
  onPick,
}: {
  read: FlowgraphEditor['catalog']
  busy: boolean
  onPick: (template: FlowgraphNodeTemplate) => Promise<void>
}) {
  const state = useCatalog(read)
  if (state.kind !== 'ready') return <CatalogNote state={state} />
  const templates = state.catalog.templates ?? []
  const isStep = (t: FlowgraphNodeTemplate) => !!(t.node && nodeStep(t.node))
  const groups = [
    { title: 'Operations', items: templates.filter(isStep) },
    {
      title: 'Services and objects',
      items: templates.filter((t) => !isStep(t)),
    },
  ]
  return groups.map(({ title, items }) =>
    items.length === 0 ? null : (
      <section key={title} aria-label={title}>
        <h3 className="text-muted-foreground px-2 pt-2 pb-1 text-xs font-medium">
          {title}
        </h3>
        <ul>
          {items.map((template) => (
            <li key={`${template.node?.typeId}/${template.name}`}>
              <CatalogPress
                name={template.name ?? ''}
                description={template.description}
                disabled={busy}
                onClick={() => void onPick(template)}
              />
            </li>
          ))}
        </ul>
      </section>
    ),
  )
}

/**
 * FlowgraphStart is an empty graph's offer: start from a preset or add the
 * first node. A preset is an ordinary edit, so the graph it leaves is edited
 * and saved like any other.
 */
export function FlowgraphStart({
  graph,
  editor,
  onAdded,
}: {
  graph: FlowgraphGraph
  editor: FlowgraphEditor
  onAdded: (nodeId: string) => void
}) {
  const state = useCatalog(editor.catalog)
  return (
    <div className="pointer-events-none absolute inset-0 flex items-center justify-center p-4">
      <section
        aria-label="Start this Flowgraph"
        data-interactive-content
        onPointerDown={(e) => e.stopPropagation()}
        className="pointer-events-auto flex w-80 flex-col gap-2 text-sm"
      >
        {state.kind === 'ready' ? (
          (state.catalog.presets ?? []).map((preset) => (
            <CatalogPress
              key={preset.id}
              name={preset.name ?? ''}
              description={preset.description}
              disabled={editor.busy || !preset.edit}
              className="border-foreground/10 border px-3 py-2"
              onClick={() => preset.edit && void editor.apply(preset.edit)}
            />
          ))
        ) : (
          <CatalogNote state={state} />
        )}
        <FlowgraphAddNode graph={graph} editor={editor} onAdded={onAdded}>
          <button
            type="button"
            className="focus-ring text-foreground-alt hover:bg-foreground/6 hover:text-foreground flex h-8 items-center justify-center gap-1.5 rounded text-xs font-medium transition-colors"
          >
            <LuCirclePlus aria-hidden className="size-3.5" />
            Add a node
          </button>
        </FlowgraphAddNode>
      </section>
    </div>
  )
}

// CatalogNote says the catalog is loading or cannot be read.
function CatalogNote({
  state,
}: {
  state: Exclude<CatalogRead, { kind: 'ready' }>
}) {
  return state.kind === 'failed' ? (
    <p role="alert" className="text-error-text p-2 text-xs">
      {state.message}
    </p>
  ) : (
    <p className="text-muted-foreground p-2 text-xs">Loading</p>
  )
}

// CatalogPress is one template or preset to pick.
function CatalogPress({
  name,
  description,
  disabled,
  className,
  onClick,
}: {
  name: string
  description?: string
  disabled: boolean
  className?: string
  onClick: () => void
}) {
  return (
    <button
      type="button"
      disabled={disabled}
      onClick={onClick}
      className={cn(
        'focus-ring hover:bg-foreground/6 flex w-full flex-col rounded px-2 py-1.5 text-start transition-colors disabled:opacity-50',
        className,
      )}
    >
      <span className="text-foreground text-xs font-medium">{name}</span>
      {description ? (
        <span className="text-muted-foreground text-xs">{description}</span>
      ) : null}
    </button>
  )
}

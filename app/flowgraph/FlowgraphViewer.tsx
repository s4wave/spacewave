import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import { ViewerSide } from '@s4wave/web/object/ViewerSide.js'
import {
  resourceStatus,
  ViewerStatus,
} from '@s4wave/web/object/ViewerStatus.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'
import { toast } from '@s4wave/web/ui/toaster.js'
import { useCallback, useState } from 'react'
import {
  LuCheck,
  LuGitBranch,
  LuLink2,
  LuTrash2,
  LuTriangleAlert,
  LuUnlink,
} from 'react-icons/lu'

import {
  FlowgraphBindingState,
  FlowgraphPlacementKind,
  FlowgraphPortDirection,
  type FlowgraphBinding,
  type FlowgraphConnection,
  type FlowgraphNode,
  type FlowgraphPlacements,
  type FlowgraphSnapshot,
  type FlowgraphTrial,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import { FlowgraphTypeID } from '@s4wave/sdk/flowgraph/flowgraph_typeid.pb.js'
import { FlowgraphHandle } from '@s4wave/sdk/flowgraph/flowgraph.js'

interface SelectedOutput {
  nodeId: string
  port: string
}

/** FlowgraphViewer renders a live Spacewave Flowgraph and edits its cables and trials. */
export function FlowgraphViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const flowgraphKey = getObjectKey(objectInfo)
  const { navigateToObjects } = SpaceContainerContext.useContext()
  const handle = useAccessTypedHandle(
    worldState,
    flowgraphKey,
    FlowgraphHandle,
    FlowgraphTypeID,
  )

  const streamFactory = useCallback(
    (h: FlowgraphHandle, signal: AbortSignal) => h.watch(signal),
    [],
  )
  const snapshotResource = useStreamingResource(handle, streamFactory, [])
  const snapshot = snapshotResource.value
  const editor = useFlowgraphEditor(handle.value)
  const status = flowgraphStatus(snapshot, snapshotResource)
  const pendingTrial = activePendingTrial(snapshot)
  const facts = snapshot ? <FlowgraphFacts snapshot={snapshot} /> : null

  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <FlowgraphHeader
        flowgraphKey={flowgraphKey}
        snapshot={snapshot}
        pendingTrial={pendingTrial}
        facts={facts}
        editor={editor}
      />
      {status ? <ViewerStatus {...status} /> : null}
      {snapshot ? (
        <ViewerSide label="Flowgraph" facts={facts}>
          <FlowgraphBody
            snapshot={snapshot}
            editor={editor}
            onNavigate={navigateToObjects}
          />
        </ViewerSide>
      ) : null}
    </div>
  )
}

function flowgraphStatus(
  snapshot: FlowgraphSnapshot | null | undefined,
  snapshotResource: Parameters<typeof resourceStatus>[1],
) {
  if (snapshot) return null
  return (
    resourceStatus('the Flowgraph', snapshotResource) ?? {
      state: 'failed' as const,
      message: 'The Flowgraph returned no snapshot.',
      retry: snapshotResource.retry,
    }
  )
}

function activePendingTrial(
  snapshot: FlowgraphSnapshot | null | undefined,
): FlowgraphTrial | null {
  const trial = snapshot?.state?.trial
  return trial && trial.trialId && !trial.confirmed ? trial : null
}

function FlowgraphHeader({
  flowgraphKey,
  snapshot,
  pendingTrial,
  facts,
  editor,
}: {
  flowgraphKey: string
  snapshot: FlowgraphSnapshot | null | undefined
  pendingTrial: FlowgraphTrial | null
  facts: React.ReactNode
  editor: ReturnType<typeof useFlowgraphEditor>
}) {
  return (
    <>
      <ViewerBar
        icon={<LuGitBranch />}
        title={snapshot?.state?.name || flowgraphKey || 'Flowgraph'}
        description={
          snapshot ? `rev ${(snapshot.revision ?? 0n).toString()}` : undefined
        }
        details={
          facts ? { label: 'Flowgraph', facts, narrow: true } : undefined
        }
        actions={
          pendingTrial
            ? [
                {
                  id: 'confirm-trial',
                  label: 'Confirm Trial',
                  icon: <LuCheck />,
                  onClick: () => void editor.confirmTrial(pendingTrial),
                },
              ]
            : []
        }
      />
      {pendingTrial ? (
        <TrialBanner
          trial={pendingTrial}
          busy={editor.busy}
          onConfirm={editor.confirmTrial}
        />
      ) : null}
      {editor.selectedOutput ? (
        <WiringBanner
          selectedOutput={editor.selectedOutput}
          onCancel={editor.clearSelection}
        />
      ) : null}
    </>
  )
}

function useFlowgraphEditor(handle: FlowgraphHandle | null | undefined) {
  const [selectedOutput, setSelectedOutput] = useState<SelectedOutput | null>(
    null,
  )
  const [busy, setBusy] = useState(false)

  const commitUpdate = useCallback(
    async (
      update: Parameters<FlowgraphHandle['update']>[0],
      errMessage: string,
    ) => {
      if (!handle || busy) return
      setBusy(true)
      try {
        await handle.update(update)
      } catch (err) {
        toast.error(err instanceof Error ? err.message : errMessage)
      } finally {
        setBusy(false)
      }
    },
    [busy, handle],
  )

  const selectOutput = useCallback((nodeId: string, port: string) => {
    setSelectedOutput((prev) =>
      prev && prev.nodeId === nodeId && prev.port === port
        ? null
        : { nodeId, port },
    )
  }, [])

  const clearSelection = useCallback(() => setSelectedOutput(null), [])

  const connectToInput = useCallback(
    async (inputNode: string, inputPort: string) => {
      if (!selectedOutput) return
      const id = `${selectedOutput.nodeId}.${selectedOutput.port}->${inputNode}.${inputPort}`
      setSelectedOutput(null)
      await commitUpdate(
        {
          setConnections: {
            [id]: {
              outputNode: selectedOutput.nodeId,
              outputPort: selectedOutput.port,
              inputNode,
              inputPort,
            },
          },
        },
        'Failed to connect ports',
      )
    },
    [commitUpdate, selectedOutput],
  )

  const disconnect = useCallback(
    async (connectionId: string) => {
      await commitUpdate(
        { removeConnectionIds: [connectionId] },
        'Failed to remove cable',
      )
    },
    [commitUpdate],
  )

  const removeNode = useCallback(
    async (nodeId: string) => {
      await commitUpdate({ removeNodeIds: [nodeId] }, 'Failed to remove node')
    },
    [commitUpdate],
  )

  const confirmTrial = useCallback(
    async (trial: FlowgraphTrial) => {
      await commitUpdate(
        { setTrial: { ...trial, confirmed: true } },
        'Failed to confirm trial revision',
      )
    },
    [commitUpdate],
  )

  return {
    selectedOutput,
    busy,
    selectOutput,
    clearSelection,
    connectToInput,
    disconnect,
    removeNode,
    confirmTrial,
  }
}

function TrialBanner({
  trial,
  busy,
  onConfirm,
}: {
  trial: FlowgraphTrial
  busy: boolean
  onConfirm: (trial: FlowgraphTrial) => Promise<void>
}) {
  return (
    <div
      role="status"
      className="border-foreground/8 bg-warning/10 text-warning viewer-inset-x flex shrink-0 items-center justify-between gap-2 border-b py-1.5 text-xs"
    >
      <span className="flex items-center gap-1.5">
        <LuTriangleAlert aria-hidden className="size-3.5 shrink-0" />
        <span>
          Trial {trial.trialId} pending (rollback to rev{' '}
          {(trial.acceptedRevision ?? 0n).toString()})
        </span>
      </span>
      <button
        type="button"
        disabled={busy}
        onClick={() => void onConfirm(trial)}
        className="border-warning/40 hover:bg-warning/20 rounded border px-2 py-0.5 font-medium"
      >
        Confirm trial
      </button>
    </div>
  )
}

function WiringBanner({
  selectedOutput,
  onCancel,
}: {
  selectedOutput: SelectedOutput
  onCancel: () => void
}) {
  return (
    <div className="border-foreground/8 bg-accent/10 viewer-inset-x flex shrink-0 items-center justify-between gap-2 border-b py-1 text-xs">
      <span>
        Wiring from{' '}
        <code className="font-mono">
          {selectedOutput.nodeId}.{selectedOutput.port}
        </code>{' '}
        to an input port
      </span>
      <button
        type="button"
        onClick={onCancel}
        className="text-muted-foreground hover:text-foreground underline"
      >
        Cancel
      </button>
    </div>
  )
}

function FlowgraphBody({
  snapshot,
  editor,
  onNavigate,
}: {
  snapshot: FlowgraphSnapshot
  editor: ReturnType<typeof useFlowgraphEditor>
  onNavigate: (keys: string[]) => void
}) {
  const nodes = snapshot.state?.nodes ?? {}
  const connections = snapshot.state?.connections ?? {}
  const placements = snapshot.placements ?? {}
  const bindings = snapshot.bindings ?? {}
  const sortedNodeIds = Object.keys(nodes).sort()
  const sortedConnectionIds = Object.keys(connections).sort()

  return (
    <div className="viewer-inset-x flex flex-col gap-6 py-4">
      <section aria-label="Nodes" className="flex flex-col gap-2">
        <h2 className="text-muted-foreground text-xs font-medium tracking-wide uppercase">
          Nodes ({sortedNodeIds.length})
        </h2>
        {sortedNodeIds.length === 0 ? (
          <p className="text-muted-foreground text-xs">
            No nodes authored yet.
          </p>
        ) : (
          <div className="flex flex-col gap-2">
            {sortedNodeIds.map((nodeId) => (
              <FlowgraphNodeCard
                key={nodeId}
                nodeId={nodeId}
                node={nodes[nodeId]!}
                placements={placements[nodeId]}
                binding={bindings[nodeId]}
                selectedOutput={editor.selectedOutput}
                busy={editor.busy}
                onNavigate={onNavigate}
                onSelectOutput={editor.selectOutput}
                onConnectToInput={editor.connectToInput}
                onRemoveNode={editor.removeNode}
              />
            ))}
          </div>
        )}
      </section>

      <section aria-label="Cables" className="flex flex-col gap-2">
        <h2 className="text-muted-foreground text-xs font-medium tracking-wide uppercase">
          Cables ({sortedConnectionIds.length})
        </h2>
        {sortedConnectionIds.length === 0 ? (
          <p className="text-muted-foreground text-xs">No cables wired yet.</p>
        ) : (
          <ul className="divide-foreground/8 border-foreground/10 divide-y rounded-md border">
            {sortedConnectionIds.map((cid) => (
              <CableRow
                key={cid}
                connectionId={cid}
                connection={connections[cid]!}
                busy={editor.busy}
                onDisconnect={editor.disconnect}
              />
            ))}
          </ul>
        )}
      </section>
    </div>
  )
}

function FlowgraphFacts({ snapshot }: { snapshot: FlowgraphSnapshot }) {
  const nodes = snapshot.state?.nodes ?? {}
  const cableCount = Object.keys(snapshot.state?.connections ?? {}).length
  const { standingCount, stepCount } = countNodes(nodes)
  const trial = snapshot.state?.trial
  const trialLabel =
    trial && trial.trialId
      ? trial.confirmed
        ? `${trial.trialId} (confirmed)`
        : `${trial.trialId} (pending)`
      : 'None'
  return (
    <>
      <FactRow
        label="Revision"
        value={(snapshot.revision ?? 0n).toString()}
        kind="text"
        control={null}
      />
      <FactRow
        label="Standing"
        value={String(standingCount)}
        kind="text"
        control={null}
      />
      <FactRow
        label="Steps"
        value={String(stepCount)}
        kind="text"
        control={null}
      />
      <FactRow
        label="Cables"
        value={String(cableCount)}
        kind="text"
        control={null}
      />
      <FactRow label="Trial" value={trialLabel} kind="text" control={null} />
    </>
  )
}

function FlowgraphNodeCard({
  nodeId,
  node,
  placements,
  binding,
  selectedOutput,
  busy,
  onNavigate,
  onSelectOutput,
  onConnectToInput,
  onRemoveNode,
}: {
  nodeId: string
  node: FlowgraphNode
  placements?: FlowgraphPlacements
  binding?: FlowgraphBinding
  selectedOutput: SelectedOutput | null
  busy: boolean
  onNavigate: (keys: string[]) => void
  onSelectOutput: (nodeId: string, port: string) => void
  onConnectToInput: (nodeId: string, port: string) => void
  onRemoveNode: (nodeId: string) => void
}) {
  const compositeKey = node.step?.compositeFlowgraphKey
  const kindLabel = compositeKey
    ? 'composite'
    : node.step
      ? 'step'
      : node.typeId

  return (
    <div className="border-foreground/10 bg-background-secondary/40 flex flex-col gap-2 rounded-md border p-3 text-xs">
      <div className="flex items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-2">
          <span className="font-mono font-semibold">{nodeId}</span>
          <span className="bg-foreground/8 text-metadata rounded px-1.5 py-0.5">
            {kindLabel}
          </span>
          {node.step?.keyed ? (
            <span className="bg-accent/15 text-accent text-metadata rounded px-1.5 py-0.5">
              keyed
            </span>
          ) : null}
        </div>
        <button
          type="button"
          disabled={busy}
          aria-label={`Remove node ${nodeId}`}
          onClick={() => onRemoveNode(nodeId)}
          className="text-muted-foreground hover:text-destructive p-1"
        >
          <LuTrash2 className="size-3.5" />
        </button>
      </div>

      <NodeMetaRows
        node={node}
        placements={placements}
        binding={binding}
        onNavigate={onNavigate}
      />
      <NodePortBar
        nodeId={nodeId}
        node={node}
        selectedOutput={selectedOutput}
        busy={busy}
        onSelectOutput={onSelectOutput}
        onConnectToInput={onConnectToInput}
      />
    </div>
  )
}

function NodeMetaRows({
  node,
  placements,
  binding,
  onNavigate,
}: {
  node: FlowgraphNode
  placements?: FlowgraphPlacements
  binding?: FlowgraphBinding
  onNavigate: (keys: string[]) => void
}) {
  const compositeKey = node.step?.compositeFlowgraphKey
  const objectKey = node.objectKey
  const placementCopies = placements?.copies ?? []
  return (
    <>
      {compositeKey ? (
        <div className="flex items-center gap-1.5">
          <span className="text-muted-foreground">subgraph:</span>
          <button
            type="button"
            onClick={() => onNavigate([compositeKey])}
            className="text-accent font-mono hover:underline"
          >
            {compositeKey}
          </button>
        </div>
      ) : null}
      {objectKey ? (
        <div className="flex items-center gap-1.5">
          <span className="text-muted-foreground">
            {node.reads ? 'reads:' : 'binds:'}
          </span>
          <button
            type="button"
            onClick={() => onNavigate([objectKey])}
            className="text-accent font-mono hover:underline"
          >
            {objectKey}
          </button>
          {binding ? (
            <span className={bindingToneClass(binding.state)}>
              {formatBindingState(binding.state)}
            </span>
          ) : null}
        </div>
      ) : null}
      {placementCopies.length > 0 ? (
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="text-muted-foreground">placed:</span>
          {placementCopies.map((p) => {
            const pKey = p.objectKey ?? ''
            return (
              <button
                key={`${p.kind ?? 0}-${pKey}`}
                type="button"
                onClick={() => pKey && onNavigate([pKey])}
                className="border-foreground/15 hover:border-accent text-metadata rounded border px-1.5 py-0.5 font-mono"
              >
                {formatPlacementKind(p.kind)}:{pKey}
              </button>
            )
          })}
        </div>
      ) : null}
      {node.requirements ? (
        <div className="text-muted-foreground">
          requires: replicas={node.requirements.replicas || 1}
          {node.requirements.runtimeBackend
            ? ` backend=${node.requirements.runtimeBackend}`
            : ''}
        </div>
      ) : null}
    </>
  )
}

function NodePortBar({
  nodeId,
  node,
  selectedOutput,
  busy,
  onSelectOutput,
  onConnectToInput,
}: {
  nodeId: string
  node: FlowgraphNode
  selectedOutput: SelectedOutput | null
  busy: boolean
  onSelectOutput: (nodeId: string, port: string) => void
  onConnectToInput: (nodeId: string, port: string) => void
}) {
  const ports = node.ports ?? []
  if (ports.length === 0) return null
  const inputPorts = ports.filter(
    (p) => p.direction === FlowgraphPortDirection.INPUT,
  )
  const outputPorts = ports.filter(
    (p) => p.direction === FlowgraphPortDirection.OUTPUT,
  )

  return (
    <div className="flex flex-wrap items-center gap-2 pt-1">
      {inputPorts.map((port) => {
        const portName = port.name ?? ''
        const canConnect =
          selectedOutput !== null && selectedOutput.nodeId !== nodeId
        return (
          <button
            key={`in-${portName}`}
            type="button"
            disabled={!canConnect || busy}
            onClick={() => onConnectToInput(nodeId, portName)}
            className={
              canConnect
                ? 'border-accent bg-accent/15 text-accent text-metadata rounded border px-2 py-0.5 font-mono font-medium'
                : 'border-foreground/15 text-muted-foreground text-metadata rounded border px-2 py-0.5 font-mono'
            }
          >
            in:{portName}
          </button>
        )
      })}
      {outputPorts.map((port) => {
        const portName = port.name ?? ''
        const active =
          selectedOutput?.nodeId === nodeId && selectedOutput?.port === portName
        return (
          <button
            key={`out-${portName}`}
            type="button"
            disabled={busy}
            onClick={() => onSelectOutput(nodeId, portName)}
            className={
              active
                ? 'border-accent bg-accent text-accent-foreground text-metadata flex items-center gap-1 rounded border px-2 py-0.5 font-mono font-medium'
                : 'border-foreground/20 hover:border-accent text-metadata flex items-center gap-1 rounded border px-2 py-0.5 font-mono'
            }
          >
            <LuLink2 className="size-3" />
            out:{portName}
          </button>
        )
      })}
    </div>
  )
}

function CableRow({
  connectionId,
  connection,
  busy,
  onDisconnect,
}: {
  connectionId: string
  connection: FlowgraphConnection
  busy: boolean
  onDisconnect: (connectionId: string) => void
}) {
  return (
    <li className="flex items-center justify-between gap-2 px-3 py-1.5 text-xs">
      <div className="flex min-w-0 items-center gap-2 font-mono">
        <span>
          {connection.outputNode}.{connection.outputPort}
        </span>
        <span className="text-muted-foreground">-&gt;</span>
        <span>
          {connection.inputNode}.{connection.inputPort}
        </span>
      </div>
      <button
        type="button"
        disabled={busy}
        aria-label={`Disconnect ${connectionId}`}
        onClick={() => onDisconnect(connectionId)}
        className="text-muted-foreground hover:text-destructive text-metadata flex items-center gap-1"
      >
        <LuUnlink className="size-3" />
        Disconnect
      </button>
    </li>
  )
}

function countNodes(nodes: Record<string, FlowgraphNode>) {
  let standingCount = 0
  let stepCount = 0
  for (const node of Object.values(nodes)) {
    if (node.step) stepCount++
    else standingCount++
  }
  return { standingCount, stepCount }
}

function formatBindingState(state: FlowgraphBindingState | undefined): string {
  switch (state) {
    case FlowgraphBindingState.BOUND:
      return 'BOUND'
    case FlowgraphBindingState.UNAVAILABLE:
      return 'UNAVAILABLE'
    case FlowgraphBindingState.UNREGISTERED:
      return 'UNREGISTERED'
    default:
      return 'UNBOUND'
  }
}

function bindingToneClass(state: FlowgraphBindingState | undefined): string {
  switch (state) {
    case FlowgraphBindingState.BOUND:
      return 'text-success font-medium'
    case FlowgraphBindingState.UNAVAILABLE:
      return 'text-destructive font-medium'
    default:
      return 'text-muted-foreground'
  }
}

function formatPlacementKind(kind: FlowgraphPlacementKind | undefined): string {
  switch (kind) {
    case FlowgraphPlacementKind.DEVICE:
      return 'device'
    case FlowgraphPlacementKind.ACTOR:
      return 'actor'
    case FlowgraphPlacementKind.ACTOR_TEMPLATE:
      return 'template'
    default:
      return 'placed'
  }
}

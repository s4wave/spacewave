import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import {
  FlowgraphValueState,
  type NodeTrackEvent,
  type WatchFlowgraphValueResponse,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import { formatBytes } from '@s4wave/web/transform/format-bytes.js'

import { Section } from './FlowgraphSection.js'
import type { GraphCable } from './flowgraphGraph.js'

// CableValues follows what crosses a graph's cables. A stream that a slow
// viewer does not read skips values and never delays the producer.
export interface CableValues {
  watchValue: (
    runKey: string,
    connectionId: string,
    signal: AbortSignal,
  ) => AsyncIterable<WatchFlowgraphValueResponse>
  watchTrack: (
    nodeId: string,
    port: string,
    signal: AbortSignal,
  ) => AsyncIterable<NodeTrackEvent>
}

// Followed is the newest value of a stream, or why the stream ended.
type Followed<T> =
  | { kind: 'loading' }
  | { kind: 'value'; value: T }
  | { kind: 'failed'; message: string }

// useNewest follows a stream of values while mounted, reopening it when deps
// change. A live track may stay silent, so no first value is ever overdue.
function useNewest<T>(
  values: CableValues,
  open: (values: CableValues, signal: AbortSignal) => AsyncIterable<T>,
  deps: string[],
): Followed<T> {
  const parent: Resource<CableValues> = {
    value: values,
    loading: false,
    error: null,
    retry: () => {},
  }
  const newest = useStreamingResource(parent, open, deps, {
    firstValueTimeout: 0,
  })
  if (newest.error) return { kind: 'failed', message: newest.error.message }
  if (newest.value === null) return { kind: 'loading' }
  return { kind: 'value', value: newest.value }
}

/**
 * CableValue shows the newest value crossing a cable: a Step's output or event
 * in the shown run, or the latest unit of a live track. A stream port has no
 * value that can be read without taking it, so its cable shows none.
 */
export function CableValue({
  cable,
  runKey,
  values,
  onNavigate,
}: {
  cable: GraphCable
  runKey: string | null
  values: CableValues | null
  onNavigate: (keys: string[]) => void
}) {
  if (!values) return null
  if (cable.typeId.startsWith('track/')) {
    return <TrackValue key={cable.id} cable={cable} values={values} />
  }
  if (cable.typeId !== 'activation' || !runKey) return null
  return (
    <RunValue
      key={`${runKey}\n${cable.id}`}
      runKey={runKey}
      cableId={cable.id}
      values={values}
      onNavigate={onNavigate}
    />
  )
}

// VALUE_STATE_LABEL says where a value on a cable is.
const VALUE_STATE_LABEL: Record<FlowgraphValueState, string> = {
  [FlowgraphValueState.NONE]: 'Nothing on this cable now',
  [FlowgraphValueState.WAITING]: 'Waiting at the input',
  [FlowgraphValueState.IN_USE]: 'In use by the running Step',
  [FlowgraphValueState.CONSUMED]: 'Consumed',
}

// RunValue is the newest value a run carries on a cable.
function RunValue({
  runKey,
  cableId,
  values,
  onNavigate,
}: {
  runKey: string
  cableId: string
  values: CableValues
  onNavigate: (keys: string[]) => void
}) {
  const followed = useNewest(
    values,
    (v, signal) => v.watchValue(runKey, cableId, signal),
    [runKey, cableId],
  )
  if (followed.kind !== 'value') return <Unread followed={followed} />
  const { state, key, objectKey, data, size, preview } = followed.value
  return (
    <Section title="Value">
      <span className="text-foreground-alt">
        {VALUE_STATE_LABEL[state ?? FlowgraphValueState.NONE]}
        {key ? `, key ${key}` : ''}
      </span>
      {objectKey ? (
        <button
          type="button"
          onClick={() => onNavigate([objectKey])}
          className="focus-ring text-foreground-alt hover:text-link-hover w-fit rounded-sm font-mono break-all hover:underline"
        >
          {objectKey}
        </button>
      ) : null}
      {data ? (
        <>
          <span className="text-muted-foreground tabular-nums">
            {formatBytes(Number(size ?? 0n))}
          </span>
          <ValuePreview preview={preview} />
        </>
      ) : null}
    </Section>
  )
}

// ValuePreview shows the start of a text value. Bytes that are not text show
// nothing, since their size already says they are there.
function ValuePreview({ preview }: { preview?: Uint8Array }) {
  if (!preview?.length || preview.includes(0)) return null
  return (
    <pre
      aria-label="Value preview"
      className="bg-background-canvas text-foreground-alt max-h-40 overflow-auto rounded p-2 font-mono break-all whitespace-pre-wrap"
    >
      {new TextDecoder().decode(preview)}
    </pre>
  )
}

// TrackValue is the newest unit of a live track, or why none arrives.
function TrackValue({
  cable,
  values,
}: {
  cable: GraphCable
  values: CableValues
}) {
  const { nodeId, port } = cable.from
  const followed = useNewest(
    values,
    (v, signal) => v.watchTrack(nodeId, port, signal),
    [nodeId, port],
  )
  if (followed.kind !== 'value') return <Unread followed={followed} />
  return (
    <Section title="Value">
      <span className="text-foreground-alt tabular-nums">
        {trackText(followed.value)}
      </span>
    </Section>
  )
}

// trackText describes the newest event of a track.
function trackText(event: NodeTrackEvent): string {
  switch (event.state?.case) {
    case 'unit':
      return `Live, ${formatBytes(event.state.value.frame?.data?.length ?? 0)} in the newest unit`
    case 'opened':
      return 'Opened, waiting for the first unit'
    case 'ended':
      return event.state.value.error
        ? `Ended: ${event.state.value.error}`
        : 'Ended'
    case 'device':
      return 'Waiting for the Device'
    default:
      return 'Waiting for the track'
  }
}

// Unread is a value that is loading or cannot be read.
function Unread({
  followed,
}: {
  followed: { kind: 'loading' } | { kind: 'failed'; message: string }
}) {
  return (
    <Section title="Value">
      {followed.kind === 'failed' ? (
        <p role="alert" className="text-error-text">
          Could not read the value: {followed.message}
        </p>
      ) : (
        <span className="text-muted-foreground">Loading</span>
      )}
    </Section>
  )
}

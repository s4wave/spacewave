import type { ClientResourceRef } from '@aptre/bldr-sdk/resource/client.js'
import { Resource } from '@aptre/bldr-sdk/resource/resource.js'
import { Client, openRpcStream } from 'starpc'

import type { IWorldState } from '../world/world-state.js'
import {
  CreateFlowgraphOp,
  type FlowgraphCaptureDecision,
  type FlowgraphEffectDecision,
  type FlowgraphPauseMode,
  type FlowgraphRun,
  type FlowgraphRunList,
  type FlowgraphRunPause,
  type FlowgraphSnapshot,
  type GetFlowgraphCatalogResponse,
  type ListFlowgraphChangesResponse,
  type ListFlowgraphPreparedRevisionsResponse,
  type NodeTrackEvent,
  type PrepareFlowgraphRevisionRequest,
  type PrepareFlowgraphRevisionResponse,
  type PreviewFlowgraphRuleOnRecordingRequest,
  type PreviewFlowgraphRuleOnRecordingResponse,
  type PreviewFlowgraphRunResumeResponse,
  type RestoreFlowgraphRevisionResponse,
  type UpdateFlowgraphRequest,
  type WithdrawFlowgraphPreparedRevisionResponse,
  type WatchFlowgraphValueResponse,
} from './flowgraph.pb.js'
import { FlowgraphResourceServiceClient } from './flowgraph_srpc.pb.js'
import { CreateFlowgraphOpTypeID } from './flowgraph_typeid.pb.js'
import { applyRunsChange } from './run-list.js'
import { StaleRevisionError } from './stale-revision-error.js'

/** createFlowgraph creates the body and type edge in the supplied transaction. */
export async function createFlowgraph(
  world: IWorldState,
  request: CreateFlowgraphOp,
  abortSignal?: AbortSignal,
): Promise<void> {
  await world.applyWorldOp(
    CreateFlowgraphOpTypeID,
    CreateFlowgraphOp.toBinary(request),
    '',
    abortSignal,
  )
}

/** FlowgraphHandle reads, watches, and edits one graph through its Resource. */
export class FlowgraphHandle extends Resource {
  private readonly service: FlowgraphResourceServiceClient

  /** constructor retains the supplied Resource reference until release. */
  constructor(resourceRef: ClientResourceRef) {
    super(resourceRef)
    this.service = new FlowgraphResourceServiceClient(resourceRef.client)
  }

  /**
   * openNodePort calls a placed node's port through the granting Session.
   * When deviceKey is supplied, routes to that specific placed Device copy.
   */
  openNodePort(nodeID: string, port: string, deviceKey?: string): Client {
    const route = formatNodePortRoute(nodeID, port, deviceKey)
    return new Client(() =>
      openRpcStream(route, this.service.OpenNodePort.bind(this.service), true),
    )
  }

  /**
   * watchNodeTrack follows the track a placed node serves on a track output
   * port, as the granting Session sees it: its Device's reachability, the
   * track opening, each unit, and its end. Call it again after the node's
   * placement changes.
   */
  watchNodeTrack(
    nodeID: string,
    port: string,
    abortSignal?: AbortSignal,
  ): AsyncIterable<NodeTrackEvent> {
    return this.service.WatchNodeTrack({ nodeId: nodeID, port }, abortSignal)
  }

  /** get reads the graph and its placement edges at one observed revision. */
  async get(abortSignal?: AbortSignal): Promise<FlowgraphSnapshot> {
    const response = await this.service.GetFlowgraph({}, abortSignal)
    if (!response.snapshot)
      throw new Error('Flowgraph read returned no snapshot')
    return response.snapshot
  }

  /**
   * update commits one authored change and returns its committed revision. It
   * throws StaleRevisionError when the request names an expected revision the
   * graph has moved past.
   */
  async update(
    request: UpdateFlowgraphRequest,
    abortSignal?: AbortSignal,
  ): Promise<FlowgraphSnapshot> {
    const response = await this.service.UpdateFlowgraph(request, abortSignal)
    if (!response.snapshot)
      throw new Error('Flowgraph edit returned no snapshot')
    if (response.stale) {
      throw new StaleRevisionError(
        request.expectedRevision ?? 0n,
        response.snapshot,
      )
    }
    return response.snapshot
  }

  /**
   * listChanges reads up to limit revisions from the World changelog, newest
   * first. A Space without the changelog reports changelogDisabled.
   */
  async listChanges(
    limit = 0,
    abortSignal?: AbortSignal,
  ): Promise<ListFlowgraphChangesResponse> {
    return this.service.ListFlowgraphChanges({ limit }, abortSignal)
  }

  /**
   * restoreRevision restores an earlier changelog revision as a new committed
   * revision without rewriting history or repeating run effects. Throws
   * StaleRevisionError when expectedRevision no longer matches.
   */
  async restoreRevision(
    targetSeqno: bigint,
    expectedRevision = 0n,
    abortSignal?: AbortSignal,
  ): Promise<RestoreFlowgraphRevisionResponse> {
    const response = await this.service.RestoreFlowgraphRevision(
      { targetSeqno, expectedRevision },
      abortSignal,
    )
    if (response.stale && response.snapshot) {
      throw new StaleRevisionError(expectedRevision, response.snapshot)
    }
    return response
  }

  /** watch pushes committed graph changes until canceled or released. */
  async *watch(abortSignal?: AbortSignal): AsyncIterable<FlowgraphSnapshot> {
    const stream = this.service.WatchFlowgraph({}, abortSignal)
    for await (const response of stream) {
      if (response.snapshot) yield response.snapshot
    }
  }

  /**
   * watchRuns follows the graph's newest runs, at most limit of them (zero
   * means 50), newest first. It yields the whole list after each change.
   * Runs started before the run index existed are not listed.
   */
  async *watchRuns(
    limit = 0,
    abortSignal?: AbortSignal,
  ): AsyncIterable<FlowgraphRunList> {
    const stream = this.service.WatchFlowgraphRuns({ limit }, abortSignal)
    let list: FlowgraphRunList | null = null
    for await (const change of stream) {
      list = applyRunsChange(list, change)
      yield list
    }
  }

  /** watchRun follows one run of this graph after each committed change. */
  async *watchRun(
    runKey: string,
    abortSignal?: AbortSignal,
  ): AsyncIterable<FlowgraphRun> {
    const stream = this.service.WatchFlowgraphRun({ runKey }, abortSignal)
    for await (const response of stream) {
      if (response.run) yield response.run
    }
  }

  /** getCatalog lists the nodes and presets this graph may add. */
  async getCatalog(
    abortSignal?: AbortSignal,
  ): Promise<GetFlowgraphCatalogResponse> {
    return this.service.GetFlowgraphCatalog({}, abortSignal)
  }

  /**
   * watchValue follows the newest value a run of this graph carries on one
   * connection. A slow reader skips values and never delays the run.
   */
  watchValue(
    runKey: string,
    connectionId: string,
    abortSignal?: AbortSignal,
  ): AsyncIterable<WatchFlowgraphValueResponse> {
    return this.service.WatchFlowgraphValue(
      { runKey, connectionId },
      abortSignal,
    )
  }

  /**
   * pauseRun pauses a running or paused run at a safe point, letting running
   * Steps finish or canceling them immediately.
   */
  async pauseRun(
    runKey: string,
    options?: {
      mode?: FlowgraphPauseMode
      reason?: string
    },
    abortSignal?: AbortSignal,
  ): Promise<FlowgraphRunPause | undefined> {
    const response = await this.service.PauseFlowgraphRun(
      {
        runKey,
        mode: options?.mode,
        reason: options?.reason,
      },
      abortSignal,
    )
    return response.pause
  }

  /**
   * cancelRun ends a running or paused run of this graph. A standing or
   * complete run is refused.
   */
  async cancelRun(runKey: string, abortSignal?: AbortSignal): Promise<void> {
    await this.service.CancelFlowgraphRun({ runKey }, abortSignal)
  }

  /**
   * previewResumeRun compares a run's pinned revision with the graph's current
   * revision and lists the Steps that would rerun, be reused, be dropped, or
   * stay held without changing the run.
   */
  async previewResumeRun(
    runKey: string,
    options?: {
      effectDecisions?: Record<string, FlowgraphEffectDecision>
      extraVisits?: Record<string, number>
      captureDecisions?: Record<string, FlowgraphCaptureDecision>
      targetRevision?: bigint
      preparedRevisionId?: string
    },
    abortSignal?: AbortSignal,
  ): Promise<PreviewFlowgraphRunResumeResponse> {
    return this.service.PreviewFlowgraphRunResume(
      {
        runKey,
        effectDecisions: options?.effectDecisions,
        extraVisits: options?.extraVisits,
        captureDecisions: options?.captureDecisions,
        targetRevision: options?.targetRevision,
        preparedRevisionId: options?.preparedRevisionId,
      },
      abortSignal,
    )
  }

  /**
   * resumeRun continues a paused run, or a running one's paused branches, on
   * the graph's current revision or an explicitly reviewed revision.
   */
  async resumeRun(
    runKey: string,
    abortSignal?: AbortSignal,
    options?: {
      effectDecisions?: Record<string, FlowgraphEffectDecision>
      extraVisits?: Record<string, number>
      captureDecisions?: Record<string, FlowgraphCaptureDecision>
      targetRevision?: bigint
      preparedRevisionId?: string
      selectionId?: string
    },
  ): Promise<void> {
    await this.service.ResumeFlowgraphRun(
      {
        runKey,
        effectDecisions: options?.effectDecisions,
        extraVisits: options?.extraVisits,
        captureDecisions: options?.captureDecisions,
        targetRevision: options?.targetRevision,
        preparedRevisionId: options?.preparedRevisionId,
        selectionId: options?.selectionId,
      },
      abortSignal,
    )
  }

  /**
   * prepareRevision stages a validated candidate graph revision without
   * changing the live Flowgraph or active running selection.
   */
  async prepareRevision(
    request: PrepareFlowgraphRevisionRequest,
    abortSignal?: AbortSignal,
  ): Promise<PrepareFlowgraphRevisionResponse> {
    const response = await this.service.PrepareFlowgraphRevision(
      request,
      abortSignal,
    )
    if (response.stale && response.current) {
      throw new StaleRevisionError(
        request.edit?.expectedRevision ?? 0n,
        response.current,
      )
    }
    return response
  }

  /** listPreparedRevisions lists staged candidate revisions and active revision. */
  async listPreparedRevisions(
    includeWithdrawn = false,
    abortSignal?: AbortSignal,
  ): Promise<ListFlowgraphPreparedRevisionsResponse> {
    return this.service.ListFlowgraphPreparedRevisions(
      { includeWithdrawn },
      abortSignal,
    )
  }

  /** withdrawPreparedRevision marks a pending prepared revision unavailable. */
  async withdrawPreparedRevision(
    preparedId: string,
    abortSignal?: AbortSignal,
  ): Promise<WithdrawFlowgraphPreparedRevisionResponse> {
    return this.service.WithdrawFlowgraphPreparedRevision(
      { preparedId },
      abortSignal,
    )
  }

  /**
   * previewRuleOnRecording replays a recording against the live graph and a
   * candidate revision, listing old and new actions while sending none.
   */
  async previewRuleOnRecording(
    request: PreviewFlowgraphRuleOnRecordingRequest,
    abortSignal?: AbortSignal,
  ): Promise<PreviewFlowgraphRuleOnRecordingResponse> {
    return this.service.PreviewFlowgraphRuleOnRecording(request, abortSignal)
  }
}

function hasControlByte(value: string): boolean {
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i)
    if (code < 0x20 || code === 0x7f) {
      return true
    }
  }
  return false
}

function formatNodePortRoute(
  nodeID: string,
  port: string,
  deviceKey?: string,
): string {
  if (hasControlByte(nodeID) || hasControlByte(port)) {
    throw new Error('node and port must not contain control characters')
  }
  if (
    !nodeID ||
    !port ||
    nodeID === '.' ||
    nodeID === '..' ||
    port === '.' ||
    port === '..' ||
    nodeID.trim() !== nodeID ||
    port.trim() !== port ||
    nodeID.includes('/') ||
    port.includes('/')
  ) {
    throw new Error('node and port must be nonempty path segments')
  }
  if (deviceKey === undefined) {
    return `${nodeID}/${port}`
  }
  if (hasControlByte(deviceKey)) {
    throw new Error('target Device key must not contain control characters')
  }
  if (!deviceKey || deviceKey.trim() !== deviceKey) {
    throw new Error('target Device key must be nonempty and trimmed')
  }
  return `${nodeID}/${port}/${deviceKey}`
}

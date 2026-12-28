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
  type NodeTrackEvent,
  type PreviewFlowgraphRunResumeResponse,
  type RestoreFlowgraphRevisionResponse,
  type UpdateFlowgraphRequest,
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

  /** openNodePort calls a placed node's port through the granting Session. */
  openNodePort(nodeID: string, port: string): Client {
    return new Client(() =>
      openRpcStream(
        `${nodeID}/${port}`,
        this.service.OpenNodePort.bind(this.service),
        true,
      ),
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
    },
    abortSignal?: AbortSignal,
  ): Promise<PreviewFlowgraphRunResumeResponse> {
    return this.service.PreviewFlowgraphRunResume(
      {
        runKey,
        effectDecisions: options?.effectDecisions,
        extraVisits: options?.extraVisits,
        captureDecisions: options?.captureDecisions,
      },
      abortSignal,
    )
  }

  /**
   * resumeRun continues a paused run, or a running one's paused branches, on
   * the graph's current revision. It also moves a standing run onto that
   * revision.
   */
  async resumeRun(
    runKey: string,
    abortSignal?: AbortSignal,
    options?: {
      effectDecisions?: Record<string, FlowgraphEffectDecision>
      extraVisits?: Record<string, number>
      captureDecisions?: Record<string, FlowgraphCaptureDecision>
    },
  ): Promise<void> {
    await this.service.ResumeFlowgraphRun(
      {
        runKey,
        effectDecisions: options?.effectDecisions,
        extraVisits: options?.extraVisits,
        captureDecisions: options?.captureDecisions,
      },
      abortSignal,
    )
  }
}

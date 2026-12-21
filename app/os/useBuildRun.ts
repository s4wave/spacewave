import { useEffect, useReducer, useRef, useState, type Dispatch } from 'react'

import { useResource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import {
  OperationPhase,
  RunPhase,
  type BuildOperation,
  type BuildRunSnapshot,
} from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'
import type { OSBuildService } from '@go/github.com/s4wave/spacewave/os/build/service/service_srpc.pb.js'
import { useStateAtomValue } from '@s4wave/web/state/persist-store.js'

import {
  buildPhase,
  buildRunReducer,
  initialBuildRun,
  refOf,
  runEnded,
  snapshotFromOperation,
  type BuildPhase,
  type BuildRunEvent,
  type BuildRunModel,
  type RunRef,
} from './build-run.js'

/** BuildRunSession is the build run an OS Editor shows and its controls. */
export interface BuildRunSession {
  model: BuildRunModel
  phase: BuildPhase
  dispatch: Dispatch<BuildRunEvent>
  // missing says why no OS build service is reachable, once known.
  missing?: string
  savedRevision: bigint
  // rewatch reopens a watch that stopped reconnecting, set only then.
  rewatch?: () => void
}

/**
 * useBuildRun follows the build run of one saved OS Config. It remembers the
 * run shown in the tab's state so a reopened editor watches it again, lists
 * this OS Config's runs once when none is remembered, watches the run shown
 * through WatchBuildRun, and sends each press the model holds. Runs live
 * in the memory of the host that ran them, so each host keeps its own
 * remembered run and another host starts the model over. Cost per editor:
 * one ListBuildRuns call when no run is remembered and one watch stream per
 * run shown; presses send one RPC each.
 */
export function useBuildRun(
  service: OSBuildService | null,
  workspaceKey: string,
  savedRevision: bigint,
  hostKey: string,
): BuildRunSession {
  const [model, dispatch] = useReducer(buildRunReducer, initialBuildRun)
  const [host, setHost] = useState(hostKey)
  if (host !== hostKey) {
    setHost(hostKey)
    dispatch({ type: 'hostChanged' })
  }

  // Restore the run this tab showed on this host, once its stored ref loads.
  const stored = useStateAtomValue<RunRef | null>(
    null,
    `osBuildRun:${workspaceKey}:${hostKey}`,
    null,
  )
  const storedId = stored.value?.runId || stored.value?.operationKey || ''
  if (storedId && !model.ref) dispatch({ type: 'restored', ref: stored.value! })

  // With no run remembered, show the newest run of this OS Config.
  const wantList = !!service && !stored.loading && !storedId
  const listed = useResource(
    async (signal) => {
      if (!service || !wantList) return null
      const resp = await service.ListBuildRuns({ workspaceKey }, signal)
      dispatch({ type: 'listed', runs: resp.runs ?? [] })
      return resp
    },
    [service, workspaceKey, wantList],
  )

  const watch = useRunWatch(service, model.ref, dispatch)
  useOperationWatch(service, model, dispatch, stored.setValue)
  const serviceRef = useRef(service)
  useEffect(() => {
    serviceRef.current = service
  }, [service])
  useDroppedPresses(service, model, dispatch)
  useRequestRun(serviceRef, model, dispatch, stored.setValue)
  useOutputRun(serviceRef, model, dispatch)

  return {
    model,
    phase: buildPhase(model, savedRevision),
    dispatch,
    missing: missingService(service, listed.error),
    savedRevision,
    rewatch: watch.error ? watch.retry : undefined,
  }
}

// missingService says why Build is unavailable: no linked OS host, or a host
// that does not serve the OS build service.
function missingService(
  service: OSBuildService | null,
  err: Error | null | undefined,
): string | undefined {
  if (!service) return 'Builds run on the OS host. Connect one above.'
  if (err && /unimplemented|not implemented|unknown service/i.test(err.message))
    return 'This host does not run the OS build service yet. Your saved OS Config is kept for it.'
  return undefined
}

// useRunWatch watches the run shown. The service ends the stream after a
// terminal phase; a stream that ends before one counts as lost, so the hook
// reconnects instead of showing a live phase nobody watches. A watch that
// fails before its first snapshot stops, and its retry reopens it.
function useRunWatch(
  service: OSBuildService | null,
  ref: RunRef | undefined,
  dispatch: Dispatch<BuildRunEvent>,
) {
  const serviceRes = useResource(async () => service, [service])
  const runId = ref?.runId ?? ''
  const childSpaceId = ref?.childSpaceId ?? ''
  const jobKey = ref?.jobKey ?? ''
  return useStreamingResource(
    serviceRes,
    async function* (svc, signal) {
      if (!svc || !runId) return
      try {
        const stream = svc.WatchBuildRun(
          { runId, childSpaceId, jobKey },
          signal,
        )
        let last: BuildRunSnapshot | undefined
        for await (const snapshot of stream) {
          last = snapshot
          dispatch({ type: 'snapshot', snapshot })
          yield snapshot
        }
        if (!signal.aborted && !runEnded(last))
          throw new Error(
            'the build service closed the watch before the run ended',
          )
      } catch (err) {
        if (!signal.aborted)
          dispatch({ type: 'watchLost', message: errorText(err) })
        throw err
      }
    },
    [runId, childSpaceId],
    { reconnect: true },
  )
}

// disconnected is why a press failed when its service went away first.
const disconnected =
  'The build service disconnected before it answered. The run shows its phase again once the service is back.'

// useDroppedPresses fails each press in flight when the service goes away,
// such as across a daemon restart: no answer will come, and the watch
// reconnects to show what the press did. A press is never sent again on its
// own; the person presses again on the service that came back.
function useDroppedPresses(
  service: OSBuildService | null,
  model: BuildRunModel,
  dispatch: Dispatch<BuildRunEvent>,
) {
  const req = model.request
  const reqSeq = req.kind === 'none' ? 0 : req.seq
  const filesSeq = model.files.kind === 'reading' ? model.files.seq : 0
  const p = model.promotion
  const promoteSeq = p.kind === 'promoting' ? p.seq : 0
  useEffect(() => {
    if (service) return
    const message = disconnected
    if (reqSeq) dispatch({ type: 'requestFailed', seq: reqSeq, message })
    if (filesSeq) dispatch({ type: 'filesFailed', seq: filesSeq, message })
    if (promoteSeq)
      dispatch({ type: 'promoteFailed', seq: promoteSeq, message })
  }, [service, reqSeq, filesSeq, promoteSeq, dispatch])
}

// useOperationWatch resumes watching a remembered BuildOperation after a tab
// reload when planning or starting was still in flight (before a runId exists
// or while the run is still PLANNED). Once the run enters RUNNING or terminal,
// WatchBuildRun owns all updates.
function useOperationWatch(
  service: OSBuildService | null,
  model: BuildRunModel,
  dispatch: Dispatch<BuildRunEvent>,
  remember: (ref: RunRef) => void,
) {
  const serviceRes = useResource(async () => service, [service])
  const operationKey = model.ref?.operationKey ?? ''
  const needWatch =
    !!operationKey &&
    model.request.kind === 'none' &&
    (!model.ref?.runId ||
      !model.run ||
      model.run.phase === RunPhase.PLANNED ||
      model.opPhase === OperationPhase.PLANNING ||
      model.opPhase === OperationPhase.SUBMITTING)
  useStreamingResource(
    serviceRes,
    async function* (svc, signal) {
      if (!svc || !needWatch || typeof svc.WatchBuildOperation !== 'function')
        return
      const stream = svc.WatchBuildOperation({ operationKey }, signal)
      for await (const op of stream) {
        dispatch({ type: 'operationUpdated', operationKey, operation: op })
        if (!signal.aborted && op.runId) {
          remember({
            runId: op.runId,
            childSpaceId: op.childSpaceId ?? '',
            jobKey: op.jobKey ?? '',
            operationKey,
          })
        }
        yield op
        if (
          op.phase !== OperationPhase.PLANNING &&
          op.phase !== OperationPhase.SUBMITTING &&
          op.phase !== OperationPhase.PLANNED
        ) {
          return
        }
      }
    },
    [operationKey, needWatch],
    { reconnect: true },
  )
}

// makeClientToken generates a unique idempotency or command token per press.
function makeClientToken(prefix: string): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function')
    return `${prefix}-${crypto.randomUUID()}`
  return `${prefix}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`
}

// waitOperation watches a durable BuildOperation until pred returns true or the
// watch ends. Closing the tab aborts only the watch stream, never the host job.
async function waitOperation(
  service: OSBuildService,
  operationKey: string,
  signal: AbortSignal,
  onUpdate: (op: BuildOperation) => void,
  pred: (op: BuildOperation) => boolean,
): Promise<BuildOperation> {
  let last: BuildOperation | undefined
  const stream = service.WatchBuildOperation({ operationKey }, signal)
  for await (const op of stream) {
    last = op
    onUpdate(op)
    if (pred(op)) return op
  }
  if (last && pred(last)) return last
  throw new Error(
    'the build service closed the operation watch before it settled',
  )
}

// useRequestRun sends the plan, start or cancel press the model holds, once,
// on the service there when the press starts: a new service object for the
// same Space never sends it again. Plan and Start use durable World
// SubmitPlanBuild/SubmitStartBuild without binding the submit RPC to the tab
// AbortSignal so closing a tab never aborts an accepted build on the host.
function useRequestRun(
  serviceRef: { readonly current: OSBuildService | null },
  model: BuildRunModel,
  dispatch: Dispatch<BuildRunEvent>,
  remember: (ref: RunRef) => void,
) {
  const req = model.request
  const seq = req.kind === 'none' ? 0 : req.seq
  const currentRef = model.ref
  useResource(
    async (signal) => {
      const service = serviceRef.current
      if (req.kind === 'none') return null
      if (!service) {
        dispatch({
          type: 'requestFailed',
          seq,
          message: 'No OS host is connected.',
        })
        return null
      }
      try {
        switch (req.kind) {
          case 'planning': {
            if (
              typeof service.SubmitPlanBuild === 'function' &&
              typeof service.WatchBuildOperation === 'function'
            ) {
              const sub = await service.SubmitPlanBuild({
                plan: req.request,
                idempotencyKey: makeClientToken('plan'),
              })
              const opKey = sub.operationKey ?? ''
              if (!opKey)
                throw new Error('the build service sent no operation key')
              const initialOp = sub.operation
              remember({
                runId: initialOp?.runId ?? '',
                childSpaceId: initialOp?.childSpaceId ?? '',
                jobKey: initialOp?.jobKey ?? '',
                operationKey: opKey,
              })
              if (initialOp)
                dispatch({
                  type: 'operationUpdated',
                  operationKey: opKey,
                  operation: initialOp,
                })
              const settledOp =
                initialOp &&
                initialOp.phase !== OperationPhase.PLANNING &&
                initialOp.phase !== OperationPhase.UNKNOWN
                  ? initialOp
                  : await waitOperation(
                      service,
                      opKey,
                      signal,
                      (op) =>
                        dispatch({
                          type: 'operationUpdated',
                          operationKey: opKey,
                          operation: op,
                        }),
                      (op) =>
                        op.phase !== OperationPhase.PLANNING &&
                        op.phase !== OperationPhase.UNKNOWN,
                    )
              if (
                settledOp.phase === OperationPhase.FAILED ||
                settledOp.phase === OperationPhase.ACCESS_DENIED ||
                settledOp.phase === OperationPhase.CANCELED ||
                settledOp.phase === OperationPhase.STALE
              ) {
                throw new Error(
                  settledOp.failureReason || 'build planning failed',
                )
              }
              if (!settledOp.runId)
                throw new Error('the build service sent no run')
              const snap = snapshotFromOperation(settledOp)
              dispatch({ type: 'planned', seq, snapshot: snap })
              if (!signal.aborted) remember(refOf(snap, opKey))
              break
            }
            const resp = await service.PlanBuild(req.request, signal)
            if (!resp.snapshot?.runId)
              throw new Error('the build service sent no run')
            dispatch({ type: 'planned', seq, snapshot: resp.snapshot })
            if (!signal.aborted) remember(refOf(resp.snapshot))
            break
          }
          case 'starting': {
            if (
              typeof service.SubmitStartBuild === 'function' &&
              typeof service.WatchBuildOperation === 'function'
            ) {
              const sub = await service.SubmitStartBuild({
                operationKey: currentRef?.operationKey || undefined,
                runId: req.runId,
                planDigest: req.planDigest,
                expectedWorkspaceRevision: req.expectedRevision,
                commandId: makeClientToken('start'),
              })
              const opKey = sub.operationKey || currentRef?.operationKey || ''
              const initialOp = sub.operation
              if (opKey) {
                remember({
                  runId: initialOp?.runId || req.runId,
                  childSpaceId:
                    initialOp?.childSpaceId || currentRef?.childSpaceId || '',
                  jobKey: initialOp?.jobKey || currentRef?.jobKey || '',
                  operationKey: opKey,
                })
              }
              if (opKey && initialOp)
                dispatch({
                  type: 'operationUpdated',
                  operationKey: opKey,
                  operation: initialOp,
                })
              const settledOp =
                !opKey ||
                (initialOp &&
                  initialOp.phase !== OperationPhase.SUBMITTING &&
                  initialOp.phase !== OperationPhase.PLANNED &&
                  initialOp.phase !== OperationPhase.UNKNOWN)
                  ? initialOp
                  : await waitOperation(
                      service,
                      opKey,
                      signal,
                      (op) =>
                        dispatch({
                          type: 'operationUpdated',
                          operationKey: opKey,
                          operation: op,
                        }),
                      (op) =>
                        op.phase !== OperationPhase.SUBMITTING &&
                        op.phase !== OperationPhase.PLANNED &&
                        op.phase !== OperationPhase.UNKNOWN,
                    )
              if (settledOp) {
                const snap = snapshotFromOperation(settledOp)
                dispatch({ type: 'started', seq, snapshot: snap })
                if (!signal.aborted && snap.runId)
                  remember(refOf(snap, opKey || undefined))
              } else {
                dispatch({ type: 'started', seq })
              }
              break
            }
            const resp = await service.StartBuild(
              {
                runId: req.runId,
                planDigest: req.planDigest,
                expectedWorkspaceRevision: req.expectedRevision,
              },
              signal,
            )
            dispatch({ type: 'started', seq, snapshot: resp.snapshot })
            if (!signal.aborted && resp.snapshot?.runId)
              remember(refOf(resp.snapshot))
            break
          }
          case 'canceling':
            await service.CancelBuildRun(
              {
                runId: req.ref.runId,
                childSpaceId: req.ref.childSpaceId || undefined,
                reason: 'Canceled in the OS Editor',
              },
              signal,
            )
            dispatch({ type: 'canceled', seq })
            break
        }
      } catch (err) {
        if (!signal.aborted)
          dispatch({ type: 'requestFailed', seq, message: errorText(err) })
      }
      return null
    },
    [seq],
  )
}

// useOutputRun reads the verified output tree's files and promotes the tree
// when the model asks, sending each once like useRequestRun.
function useOutputRun(
  serviceRef: { readonly current: OSBuildService | null },
  model: BuildRunModel,
  dispatch: Dispatch<BuildRunEvent>,
) {
  const runId = model.ref?.runId ?? ''
  const childSpaceId = model.ref?.childSpaceId ?? ''

  // Read the shown output tree's verified file list. An empty name asks the
  // service for the run's primary tree, whose name the plan owns.
  const files = model.files
  const filesSeq = files.kind === 'reading' ? files.seq : 0
  const filesArtifact = files.kind === 'reading' ? files.artifact : ''
  useResource(
    async (signal) => {
      const service = serviceRef.current
      if (!filesSeq || !service) return null
      try {
        const resp = await service.InspectArtifactTree(
          {
            runId,
            childSpaceId,
            artifactName: filesArtifact || undefined,
          },
          signal,
        )
        if (!resp.manifest) throw new Error('the build service sent no files')
        dispatch({
          type: 'filesRead',
          seq: filesSeq,
          manifest: resp.manifest,
          verified: resp.verified ?? false,
        })
      } catch (err) {
        if (!signal.aborted)
          dispatch({
            type: 'filesFailed',
            seq: filesSeq,
            message: errorText(err),
          })
      }
      return null
    },
    [filesSeq],
  )

  // Copy the verified tree into this Space at the granted key.
  const p = model.promotion
  const promoteSeq = p.kind === 'promoting' ? p.seq : 0
  useResource(
    async (signal) => {
      const service = serviceRef.current
      if (p.kind !== 'promoting' || !service) return null
      try {
        const resp = await service.PromoteArtifact(
          {
            runId: p.ref.runId,
            childSpaceId: p.ref.childSpaceId || undefined,
            artifactName: p.artifact || undefined,
            targetObjectKey: p.target,
          },
          signal,
        )
        dispatch({ type: 'promoted', seq: promoteSeq, snapshot: resp.snapshot })
      } catch (err) {
        if (!signal.aborted)
          dispatch({
            type: 'promoteFailed',
            seq: promoteSeq,
            message: errorText(err),
          })
      }
      return null
    },
    [promoteSeq],
  )
}

// errorText states a thrown error for a person.
function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

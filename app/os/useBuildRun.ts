import { useEffect, useReducer, useRef, useState, type Dispatch } from 'react'

import { useResource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import type { BuildRunSnapshot } from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'
import type { OSBuildService } from '@go/github.com/s4wave/spacewave/os/build/service/service_srpc.pb.js'
import { useStateAtomValue } from '@s4wave/web/state/persist-store.js'

import {
  buildPhase,
  buildRunReducer,
  initialBuildRun,
  refOf,
  runEnded,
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
  const storedId = stored.value?.runId ?? ''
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

// useRequestRun sends the plan, start or cancel press the model holds, once,
// on the service there when the press starts: a new service object for the
// same Space never sends it again. A newer press aborts an older one, and
// the model drops its answer. A planned or started run is remembered, so a
// reload reconnects to it.
function useRequestRun(
  serviceRef: { readonly current: OSBuildService | null },
  model: BuildRunModel,
  dispatch: Dispatch<BuildRunEvent>,
  remember: (ref: RunRef) => void,
) {
  const req = model.request
  const seq = req.kind === 'none' ? 0 : req.seq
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
            const resp = await service.PlanBuild(req.request, signal)
            if (!resp.snapshot?.runId)
              throw new Error('the build service sent no run')
            dispatch({ type: 'planned', seq, snapshot: resp.snapshot })
            if (!signal.aborted) remember(refOf(resp.snapshot))
            break
          }
          case 'starting': {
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

import { useEffect, useReducer, useRef, type Dispatch } from 'react'

import { useResource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import type {
  BuildRunRecord,
  BuildRunSnapshot,
} from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'
import type { OSBuildService } from '@go/github.com/s4wave/spacewave/os/build/service/service_srpc.pb.js'

import {
  buildRunReducer,
  runEnded,
  type BuildRunEvent,
  type BuildRunModel,
} from './build-run.js'
import { recordModel } from './build-run-record.js'

/** RecordRun is the run a build run viewer follows and its controls. */
export interface RecordRun {
  model: BuildRunModel
  dispatch: Dispatch<BuildRunEvent>
  // rewatch reopens a watch that stopped reconnecting, set only then.
  rewatch?: () => void
}

/**
 * useRecordRun follows the run one BuildRunRecord names through the parent
 * Space's OS build service. The model starts from the record's facts, so
 * the run shows before the service answers; WatchBuildRun then reports its
 * phase, and the parent's service reconnects to a run it no longer holds
 * from this record. Cancel and the file list send one RPC each. Cost: one
 * watch stream per open viewer; no list call, since the record names the
 * run.
 */
export function useRecordRun(
  service: OSBuildService | null,
  rec: BuildRunRecord,
): RecordRun {
  const [model, dispatch] = useReducer(buildRunReducer, rec, recordModel)
  const watch = useWatch(service, model, dispatch)
  const serviceRef = useRef(service)
  useEffect(() => {
    serviceRef.current = service
  }, [service])
  useDropped(service, model, dispatch)
  useCancel(serviceRef, model, dispatch)
  useFiles(serviceRef, model, dispatch)
  return {
    model,
    dispatch,
    rewatch: watch.error ? watch.retry : undefined,
  }
}

// useWatch watches the run until a terminal snapshot. A stream that ends
// before one counts as lost and reconnects; one that fails before its first
// snapshot stops, and its retry reopens it.
function useWatch(
  service: OSBuildService | null,
  model: BuildRunModel,
  dispatch: Dispatch<BuildRunEvent>,
) {
  const serviceRes = useResource(async () => service, [service])
  const runId = model.ref?.runId ?? ''
  const childSpaceId = model.ref?.childSpaceId ?? ''
  const jobKey = model.ref?.jobKey ?? ''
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

// useDropped fails each press in flight when the parent Space goes away;
// the person presses again once it is back.
function useDropped(
  service: OSBuildService | null,
  model: BuildRunModel,
  dispatch: Dispatch<BuildRunEvent>,
) {
  const req = model.request
  const reqSeq = req.kind === 'none' ? 0 : req.seq
  const filesSeq = model.files.kind === 'reading' ? model.files.seq : 0
  useEffect(() => {
    if (service) return
    const message = disconnected
    if (reqSeq) dispatch({ type: 'requestFailed', seq: reqSeq, message })
    if (filesSeq) dispatch({ type: 'filesFailed', seq: filesSeq, message })
  }, [service, reqSeq, filesSeq, dispatch])
}

// useCancel sends the cancel press once, on the service there when it
// starts. The service checks the person is a writer of the parent Space.
function useCancel(
  serviceRef: { readonly current: OSBuildService | null },
  model: BuildRunModel,
  dispatch: Dispatch<BuildRunEvent>,
) {
  const req = model.request
  const seq = req.kind === 'canceling' ? req.seq : 0
  useResource(
    async (signal) => {
      const service = serviceRef.current
      if (req.kind !== 'canceling') return null
      if (!service) {
        dispatch({ type: 'requestFailed', seq, message: disconnected })
        return null
      }
      try {
        await service.CancelBuildRun(
          {
            runId: req.ref.runId,
            childSpaceId: req.ref.childSpaceId || undefined,
            reason: 'Canceled in the build run viewer',
          },
          signal,
        )
        dispatch({ type: 'canceled', seq })
      } catch (err) {
        if (!signal.aborted)
          dispatch({ type: 'requestFailed', seq, message: errorText(err) })
      }
      return null
    },
    [seq],
  )
}

// useFiles reads the shown output tree's verified file list once per press;
// an empty name asks the service for the run's primary tree.
function useFiles(
  serviceRef: { readonly current: OSBuildService | null },
  model: BuildRunModel,
  dispatch: Dispatch<BuildRunEvent>,
) {
  const runId = model.ref?.runId ?? ''
  const childSpaceId = model.ref?.childSpaceId ?? ''
  const seq = model.files.kind === 'reading' ? model.files.seq : 0
  const artifact = model.files.kind === 'reading' ? model.files.artifact : ''
  useResource(
    async (signal) => {
      const service = serviceRef.current
      if (!seq || !service) return null
      try {
        const resp = await service.InspectArtifactTree(
          { runId, childSpaceId, artifactName: artifact || undefined },
          signal,
        )
        if (!resp.manifest) throw new Error('the build service sent no files')
        dispatch({
          type: 'filesRead',
          seq,
          manifest: resp.manifest,
          verified: resp.verified ?? false,
        })
      } catch (err) {
        if (!signal.aborted)
          dispatch({ type: 'filesFailed', seq, message: errorText(err) })
      }
      return null
    },
    [seq],
  )
}

// errorText states a thrown error for a person.
function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

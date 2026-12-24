import { useEffect, type Dispatch } from 'react'

import { useResource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import type { BuildRunSnapshot } from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'
import type { OSBuildService } from '@go/github.com/s4wave/spacewave/os/build/service/service_srpc.pb.js'

import {
  runEnded,
  type BuildRunEvent,
  type BuildRunModel,
  type RunRef,
} from './build-run.js'

// useRunWatch watches the run shown. The service ends the stream after a
// terminal phase; a stream that ends before one counts as lost, so the hook
// reconnects instead of showing a live phase nobody watches. A watch that
// fails before its first snapshot stops, and its retry reopens it.
export function useRunWatch(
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
export const disconnected =
  'The build service disconnected before it answered. The run shows its phase again once the service is back.'

// useDroppedPresses fails each press in flight when the service goes away,
// such as across a daemon restart: no answer will come, and the watch
// reconnects to show what the press did. A press is never sent again on its
// own; the person presses again on the service that came back.
export function useDroppedPresses(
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

// useRunFiles reads the shown output tree's verified file list once per press.
// An empty name asks the service for the run's primary tree, whose name the
// plan owns.
export function useRunFiles(
  serviceRef: { readonly current: OSBuildService | null },
  model: BuildRunModel,
  dispatch: Dispatch<BuildRunEvent>,
) {
  const runId = model.ref?.runId ?? ''
  const childSpaceId = model.ref?.childSpaceId ?? ''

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
}

// errorText states a thrown error for a person.
export function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

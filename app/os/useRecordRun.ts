import { useEffect, useReducer, useRef, type Dispatch } from 'react'

import { useResource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { BuildRunRecord } from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'
import type { OSBuildService } from '@go/github.com/s4wave/spacewave/os/build/service/service_srpc.pb.js'

import {
  buildRunReducer,
  type BuildRunEvent,
  type BuildRunModel,
} from './build-run.js'
import { recordModel } from './build-run-record.js'
import {
  disconnected,
  errorText,
  useDroppedPresses,
  useRunFiles,
  useRunWatch,
} from './useRunService.js'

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
  const watch = useRunWatch(service, model.ref, dispatch)
  const serviceRef = useRef(service)
  useEffect(() => {
    serviceRef.current = service
  }, [service])
  useDroppedPresses(service, model, dispatch)
  useCancel(serviceRef, model, dispatch)
  useRunFiles(serviceRef, model, dispatch)
  return {
    model,
    dispatch,
    rewatch: watch.error ? watch.retry : undefined,
  }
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

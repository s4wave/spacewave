import { useEffect, useReducer, useRef, useState, type Dispatch } from 'react'

import {
  useResource,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import type { InspectWorkspaceSourcesResponse } from '@go/github.com/s4wave/spacewave/os/sources/service/service.pb.js'
import type { OSSourcesService } from '@go/github.com/s4wave/spacewave/os/sources/service/service_srpc.pb.js'

import type { SourceProblem } from './source-ref.js'
import {
  initialSources,
  providerProblem,
  sourcesReducer,
  type SourcesEvent,
  type SourcesModel,
} from './sources-model.js'

// noService is why a preview waits when this Space serves no sources service.
const noService: SourceProblem = {
  kind: 'unavailable',
  text: 'No Space is connected, so the providers cannot change.',
}

/** SourcesInspect is the sources service's view of the saved OS Config. */
export type SourcesInspect =
  | { state: 'off' }
  | { state: 'missing' }
  | { state: 'loading' }
  | { state: 'failed'; problem: SourceProblem; retry?: () => void }
  | { state: 'loaded'; value: InspectWorkspaceSourcesResponse }

/** SystemSourcesSession is a Spacewave OS Config's provider selection. */
export interface SystemSourcesSession {
  inspect: SourcesInspect
  model: SourcesModel
  dispatch: Dispatch<SourcesEvent>
}

/**
 * useSystemSources follows the provider selection of a Spacewave OS Config
 * through the OS sources service. It inspects the saved selection once per
 * saved revision, which the World's watch of the OS Config moves, so it
 * never polls: one InspectWorkspaceSources per save. It previews the open
 * change once per proposal and saves it once per Apply press, fenced on the
 * saved revision it was previewed for. enabled is false for a SkiffOS or
 * standalone Buildroot project, which has no provider slots and sends no RPC.
 */
export function useSystemSources(
  service: OSSourcesService | null,
  workspaceKey: string,
  savedRevision: bigint,
  enabled: boolean,
): SystemSourcesSession {
  const [model, dispatch] = useReducer(sourcesReducer, initialSources)
  useEffect(() => {
    dispatch({ type: 'saved', revision: savedRevision })
  }, [savedRevision])

  const res = useResource(
    async (signal) => {
      if (!enabled || !service) return null
      return service.InspectWorkspaceSources({ workspaceKey }, signal)
    },
    [service, workspaceKey, savedRevision, enabled],
  )
  // Keep showing the last answer while a save's re-read runs, so an open
  // change and its preview stay in place.
  const [last, setLast] = useState<InspectWorkspaceSourcesResponse | null>(null)
  if (res.value && res.value !== last) setLast(res.value)

  const change = model.change
  const previewSeq = change?.step.kind === 'previewing' ? change.seq : 0
  useResource(
    async (signal) => {
      if (!change || !previewSeq) return null
      if (!service) {
        dispatch({
          type: 'previewFailed',
          seq: previewSeq,
          problem: noService,
        })
        return null
      }
      try {
        const preview = await service.PreviewProviderChange(
          {
            workspaceKey,
            expectedWorkspaceRevision: change.revision,
            slot: change.slot,
            candidate: change.candidate,
            includeBaselineComparison: true,
          },
          signal,
        )
        if (!signal.aborted)
          dispatch({ type: 'previewed', seq: previewSeq, preview })
      } catch (err) {
        if (signal.aborted) return null
        // A newer saved revision restarts the preview fenced on it.
        await readBack(service, workspaceKey, signal, dispatch)
        if (!signal.aborted)
          dispatch({
            type: 'previewFailed',
            seq: previewSeq,
            problem: providerProblem(err),
          })
      }
      return null
    },
    [service, workspaceKey, previewSeq],
  )

  // Apply sends one ApplyProviderSelection per press, on the service there
  // when it starts. The service is read through a ref, so a new service
  // object for the same Space never sends the save again.
  const serviceRef = useRef(service)
  useEffect(() => {
    serviceRef.current = service
  }, [service])
  const applySeq = change?.step.kind === 'applying' ? change.seq : 0
  // A save whose service is gone has no answer to wait for: it fails, and
  // its fence decides whether a later Apply may land.
  useEffect(() => {
    if (applySeq && !service)
      dispatch({ type: 'applyFailed', seq: applySeq, problem: noService })
  }, [applySeq, service])
  useResource(
    async (signal) => {
      const service = serviceRef.current
      if (!change || !applySeq || !service) return null
      try {
        const response = await service.ApplyProviderSelection(
          {
            workspaceKey,
            expectedWorkspaceRevision: change.revision,
            slot: change.slot,
            selection: change.candidate,
            restorePreservedDraft: change.restore,
          },
          signal,
        )
        if (!signal.aborted)
          dispatch({ type: 'applied', seq: applySeq, response })
      } catch (err) {
        if (signal.aborted) return null
        // A newer saved revision makes the refusal stale by number.
        await readBack(serviceRef.current, workspaceKey, signal, dispatch)
        if (!signal.aborted)
          dispatch({
            type: 'applyFailed',
            seq: applySeq,
            problem: providerProblem(err),
          })
      }
      return null
    },
    [workspaceKey, applySeq],
  )

  return {
    inspect: inspectState(enabled, service, res, last),
    model,
    dispatch,
  }
}

// readBack reports the saved revision after a refused preview or save.
// Errors cross the RPC as text, so the revision number, not the refusal's
// words, says whether the World moved past the change's fence. One
// InspectWorkspaceSources per refusal; a failed read reports nothing.
async function readBack(
  service: OSSourcesService | null,
  workspaceKey: string,
  signal: AbortSignal,
  dispatch: Dispatch<SourcesEvent>,
) {
  if (!service) return
  try {
    const now = await service.InspectWorkspaceSources({ workspaceKey }, signal)
    if (!signal.aborted)
      dispatch({ type: 'saved', revision: now.workspaceRevision ?? 0n })
  } catch {
    // The refusal's kind decides instead; see providerProblem.
  }
}

// inspectState reads the inspect resource as what Setup shows.
function inspectState(
  enabled: boolean,
  service: OSSourcesService | null,
  res: Resource<InspectWorkspaceSourcesResponse | null>,
  last: InspectWorkspaceSourcesResponse | null,
): SourcesInspect {
  if (!enabled) return { state: 'off' }
  if (!service) return { state: 'missing' }
  if (res.error)
    return {
      state: 'failed',
      problem: providerProblem(res.error),
      retry: res.retry,
    }
  const value = res.value ?? last
  if (!value) return { state: 'loading' }
  return { state: 'loaded', value }
}

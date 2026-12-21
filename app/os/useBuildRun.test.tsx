import { render, waitFor } from '@testing-library/react'
import { pushable, type Pushable } from 'it-pushable'
import { act } from 'react'
import { describe, expect, it } from 'vitest'

import {
  BuildMode,
  OperationPhase,
  RunPhase,
  type BuildOperation,
  type BuildRunSnapshot,
  type CancelBuildRunRequest,
  type SubmitPlanBuildRequest,
  type SubmitStartBuildRequest,
  type WatchBuildOperationRequest,
  type WatchBuildRunRequest,
} from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'
import type { OSBuildService } from '@go/github.com/s4wave/spacewave/os/build/service/service_srpc.pb.js'
import {
  atom,
  StateNamespaceContext,
  type StateNamespace,
} from '@s4wave/web/state/persist-store.js'

import { useBuildRun, type BuildRunSession } from './useBuildRun.js'

interface FakeDurableService {
  svc: OSBuildService
  calls: {
    submitPlans: { req: SubmitPlanBuildRequest; signal?: AbortSignal }[]
    submitStarts: { req: SubmitStartBuildRequest; signal?: AbortSignal }[]
    watchOps: WatchBuildOperationRequest[]
    watchRuns: WatchBuildRunRequest[]
    cancels: CancelBuildRunRequest[]
    lists: number
  }
  opStreams: Pushable<BuildOperation>[]
  runStreams: Pushable<BuildRunSnapshot>[]
  setListRuns: (runs: BuildRunSnapshot[]) => void
}

function makeFakeDurableService(
  initialRuns: BuildRunSnapshot[] = [],
): FakeDurableService {
  let listRuns = initialRuns
  const calls: FakeDurableService['calls'] = {
    submitPlans: [],
    submitStarts: [],
    watchOps: [],
    watchRuns: [],
    cancels: [],
    lists: 0,
  }
  const opStreams: Pushable<BuildOperation>[] = []
  const runStreams: Pushable<BuildRunSnapshot>[] = []
  let opSeq = 0

  const svc = {
    ListBuildRuns: async () => {
      calls.lists++
      return { runs: listRuns }
    },
    SubmitPlanBuild: async (
      req: SubmitPlanBuildRequest,
      signal?: AbortSignal,
    ) => {
      calls.submitPlans.push({ req, signal })
      opSeq++
      const opKey = `os/build/operation/op-${opSeq}`
      return {
        operationKey: opKey,
        operation: {
          operationId: `op-${opSeq}`,
          workspaceKey: req.plan?.workspaceKey ?? '',
          workspaceRevision: req.plan?.expectedWorkspaceRevision ?? 1n,
          mode: req.plan?.mode ?? BuildMode.GRAPH,
          phase: OperationPhase.PLANNING,
        },
      }
    },
    SubmitStartBuild: async (
      req: SubmitStartBuildRequest,
      signal?: AbortSignal,
    ) => {
      calls.submitStarts.push({ req, signal })
      const opKey = req.operationKey || 'os/build/operation/op-1'
      return {
        operationKey: opKey,
        operation: {
          operationId: opKey.replace('os/build/operation/', ''),
          runId: req.runId ?? 'run-1',
          childSpaceId: 'child-1',
          jobKey: 'job-1',
          planDigest: req.planDigest ?? 'digest-1',
          workspaceRevision: req.expectedWorkspaceRevision ?? 1n,
          phase: OperationPhase.SUBMITTING,
        },
      }
    },
    WatchBuildOperation: (
      req: WatchBuildOperationRequest,
      signal?: AbortSignal,
    ) => {
      calls.watchOps.push(req)
      const stream = pushable<BuildOperation>({ objectMode: true })
      signal?.addEventListener('abort', () => stream.end())
      opStreams.push(stream)
      return stream
    },
    WatchBuildRun: (req: WatchBuildRunRequest, signal?: AbortSignal) => {
      calls.watchRuns.push(req)
      const stream = pushable<BuildRunSnapshot>({ objectMode: true })
      signal?.addEventListener('abort', () => stream.end())
      runStreams.push(stream)
      return stream
    },
    CancelBuildRun: async (req: CancelBuildRunRequest) => {
      calls.cancels.push(req)
      return {}
    },
  }

  return {
    svc: svc as unknown as OSBuildService,
    calls,
    opStreams,
    runStreams,
    setListRuns: (runs) => {
      listRuns = runs
    },
  }
}

function Harness({
  service,
  onSession,
}: {
  service: OSBuildService | null
  onSession: (s: BuildRunSession) => void
}) {
  const session = useBuildRun(service, 'os/workspace/demo', 1n, 'device/lab')
  onSession(session)
  return null
}

describe('useBuildRun durable submit and reconnect', () => {
  it('survives tab close during Starting build and rediscovers the same run on reopen', async () => {
    const fake = makeFakeDurableService()
    const state: StateNamespace = { namespace: [], stateAtom: atom({}) }
    let latest!: BuildRunSession

    const view = render(
      <StateNamespaceContext.Provider value={state}>
        <Harness service={fake.svc} onSession={(s) => (latest = s)} />
      </StateNamespaceContext.Provider>,
    )

    // Plan via durable SubmitPlanBuild + WatchBuildOperation.
    act(() => {
      latest.dispatch({
        type: 'planRequested',
        request: {
          workspaceKey: 'os/workspace/demo',
          expectedWorkspaceRevision: 1n,
          mode: BuildMode.GRAPH,
          deviceKey: 'device/lab',
        },
      })
    })
    await waitFor(() => expect(fake.calls.submitPlans).toHaveLength(1))
    expect(fake.calls.submitPlans[0].signal).toBeUndefined()
    await waitFor(() => expect(fake.opStreams).toHaveLength(1))

    // Complete planning so the run enters PLANNED.
    act(() => {
      fake.opStreams[0].push({
        operationId: 'op-1',
        runId: 'run-1',
        childSpaceId: 'child-1',
        jobKey: 'job-1',
        planDigest: 'digest-1',
        workspaceRevision: 1n,
        phase: OperationPhase.PLANNED,
      })
    })
    await waitFor(() => expect(latest.phase).toBe('planned'))
    await waitFor(() => expect(fake.runStreams).toHaveLength(1))
    act(() => {
      fake.runStreams[0].push({
        runId: 'run-1',
        childSpaceId: 'child-1',
        jobKey: 'job-1',
        planDigest: 'digest-1',
        workspaceRevision: 1n,
        phase: RunPhase.PLANNED,
      })
    })

    // Click Start build: enters Starting build via SubmitStartBuild (not bound to tab signal).
    act(() => {
      latest.dispatch({ type: 'startRequested', savedRevision: 1n })
    })
    await waitFor(() => expect(fake.calls.submitStarts).toHaveLength(1))
    expect(fake.calls.submitStarts[0].signal).toBeUndefined()
    expect(latest.phase).toBe('starting')

    // Close the tab (unmount) while still in Starting build.
    view.unmount()
    expect(fake.calls.cancels).toHaveLength(0)

    // Reopen the tab with the same persisted state atom: rediscovers run-1 without double-submitting.
    const reopened = render(
      <StateNamespaceContext.Provider value={state}>
        <Harness service={fake.svc} onSession={(s) => (latest = s)} />
      </StateNamespaceContext.Provider>,
    )
    await waitFor(() =>
      expect(
        fake.calls.watchRuns.filter((w) => w.runId === 'run-1').length,
      ).toBeGreaterThanOrEqual(2),
    )
    const activeRunStream = fake.runStreams[fake.runStreams.length - 1]
    act(() => {
      activeRunStream.push({
        runId: 'run-1',
        childSpaceId: 'child-1',
        jobKey: 'job-1',
        planDigest: 'digest-1',
        workspaceRevision: 1n,
        phase: RunPhase.RUNNING,
      })
    })
    await waitFor(() => expect(latest.phase).toBe('running'))
    expect(latest.model.ref?.runId).toBe('run-1')
    expect(fake.calls.submitStarts).toHaveLength(1)

    // Explicit cancel still calls CancelBuildRun and transitions cleanly to canceled.
    act(() => {
      latest.dispatch({ type: 'cancelRequested' })
    })
    await waitFor(() => expect(fake.calls.cancels).toHaveLength(1))
    expect(fake.calls.cancels[0].runId).toBe('run-1')
    act(() => {
      activeRunStream.push({
        runId: 'run-1',
        childSpaceId: 'child-1',
        jobKey: 'job-1',
        planDigest: 'digest-1',
        workspaceRevision: 1n,
        phase: RunPhase.CANCELED,
        failureReason: 'Canceled in the OS Editor',
      })
    })
    await waitFor(() => expect(latest.phase).toBe('canceled'))
    reopened.unmount()
  })

  it('survives tab close during Planning build and rediscovers the planned run via operationKey', async () => {
    const fake = makeFakeDurableService()
    const state: StateNamespace = { namespace: [], stateAtom: atom({}) }
    let latest!: BuildRunSession

    const view = render(
      <StateNamespaceContext.Provider value={state}>
        <Harness service={fake.svc} onSession={(s) => (latest = s)} />
      </StateNamespaceContext.Provider>,
    )

    act(() => {
      latest.dispatch({
        type: 'planRequested',
        request: {
          workspaceKey: 'os/workspace/demo',
          expectedWorkspaceRevision: 1n,
          mode: BuildMode.GRAPH,
          deviceKey: 'device/lab',
        },
      })
    })
    await waitFor(() => expect(fake.calls.submitPlans).toHaveLength(1))
    await waitFor(() => expect(fake.opStreams).toHaveLength(1))

    // Unmount while planning is still in flight (no runId yet, only operationKey persisted).
    view.unmount()

    // Reopen tab: resumes WatchBuildOperation by operationKey and discovers run-2 without re-planning.
    const reopened = render(
      <StateNamespaceContext.Provider value={state}>
        <Harness service={fake.svc} onSession={(s) => (latest = s)} />
      </StateNamespaceContext.Provider>,
    )
    await waitFor(() => expect(fake.opStreams.length).toBeGreaterThanOrEqual(2))
    const resumedOpStream = fake.opStreams[fake.opStreams.length - 1]
    act(() => {
      resumedOpStream.push({
        operationId: 'op-1',
        runId: 'run-2',
        childSpaceId: 'child-2',
        jobKey: 'job-2',
        planDigest: 'digest-2',
        workspaceRevision: 1n,
        phase: OperationPhase.PLANNED,
      })
    })
    await waitFor(() => expect(latest.phase).toBe('planned'))
    expect(latest.model.ref?.runId).toBe('run-2')
    expect(fake.calls.submitPlans).toHaveLength(1)
    reopened.unmount()
  })

  it('surfaces start failure cleanly from WatchBuildOperation', async () => {
    const fake = makeFakeDurableService([
      {
        runId: 'run-3',
        childSpaceId: 'child-3',
        jobKey: 'job-3',
        planDigest: 'digest-3',
        workspaceRevision: 1n,
        phase: RunPhase.PLANNED,
      },
    ])
    const state: StateNamespace = { namespace: [], stateAtom: atom({}) }
    let latest!: BuildRunSession

    const view = render(
      <StateNamespaceContext.Provider value={state}>
        <Harness service={fake.svc} onSession={(s) => (latest = s)} />
      </StateNamespaceContext.Provider>,
    )
    await waitFor(() => expect(latest.phase).toBe('planned'))

    act(() => {
      latest.dispatch({ type: 'startRequested', savedRevision: 1n })
    })
    await waitFor(() => expect(fake.calls.submitStarts).toHaveLength(1))
    await waitFor(() => expect(fake.opStreams).toHaveLength(1))

    act(() => {
      fake.opStreams[0].push({
        operationId: 'op-1',
        runId: 'run-3',
        childSpaceId: 'child-3',
        jobKey: 'job-3',
        planDigest: 'digest-3',
        workspaceRevision: 1n,
        phase: OperationPhase.FAILED,
        failureReason: 'worker denied sandbox consent',
      })
    })
    await waitFor(() => expect(latest.phase).toBe('failed'))
    expect(latest.model.run?.failureReason).toBe(
      'worker denied sandbox consent',
    )
    view.unmount()
  })
})

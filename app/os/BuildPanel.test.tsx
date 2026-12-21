import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { cleanup } from '@testing-library/react'

import {
  BuildMode,
  type BuildRunSnapshot,
  RunPhase,
  type WatchBuildTaskLogsRequest,
  type WatchBuildTaskLogsResponse,
} from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'

import { BuildPanel, type BuildPanelProps } from './BuildPanel.js'
import { initialBuildRun, stepCounts, progressText } from './build-run.js'
import {
  initialStepLog,
  maxLines,
  stepLogReducer,
  type TaskLogSource,
} from './step-log.js'

afterEach(cleanup)

const none = () => {}

// panel renders a writer's Build view of run in phase.
function panel(
  run: BuildRunSnapshot,
  phase: BuildPanelProps['phase'],
  extra: Partial<BuildPanelProps> = {},
) {
  return render(
    <BuildPanel
      model={{ ...initialBuildRun, run }}
      phase={phase}
      presses={new Set(['cancel'])}
      artifacts={[]}
      writer={true}
      savedRevision={1n}
      host="skiffos-thumper"
      hostKey="device/thumper"
      mode={BuildMode.GRAPH}
      onMode={none}
      onPlan={none}
      onStart={none}
      onCancel={none}
      onFiles={none}
      onArtifact={none}
      onPromote={none}
      onOpen={none}
      {...extra}
    />,
  )
}

const running: BuildRunSnapshot = {
  runId: 'run-1',
  childSpaceId: 'child-1',
  deviceKey: 'device/thumper',
  workspaceRevision: 1n,
  tasks: [
    { name: 'pkg-a', state: 'TaskState_PENDING' },
    { name: 'pkg-b', state: 'TaskState_RUNNING' },
    { name: 'pkg-c', complete: true },
    { name: 'pkg-d', complete: true, cachedFromTask: 'old' },
  ],
}

describe('BuildPanel', () => {
  it('formats raw TaskState_ protobuf enum strings cleanly', () => {
    panel(running, 'running')
    expect(screen.queryByText(/TaskState_/)).toBeNull()
    const all = screen.getByText('All steps (4)').closest('details')!
    expect(within(all).getByText('Waiting')).toBeTruthy()
    expect(within(all).getByText('Running')).toBeTruthy()
    expect(within(all).getByText('Done')).toBeTruthy()
    expect(within(all).getByText('Reused')).toBeTruthy()
  })

  it('names the host, counts steps and hides planning while it builds', () => {
    panel(running, 'running')
    expect(screen.getByText('Building on skiffos-thumper.')).toBeTruthy()
    const bar = screen.getByRole('progressbar', { name: 'Build steps done' })
    expect(bar.getAttribute('aria-valuenow')).toBe('2')
    expect(bar.getAttribute('aria-valuemax')).toBe('4')
    expect(
      screen.getByText(/2 of 4 steps done \(1 reused\), 1 running/),
    ).toBeTruthy()
    expect(screen.queryByRole('region', { name: 'Plan a build' })).toBeNull()
    const now = screen.getByRole('region', { name: 'Steps now' })
    expect(within(now).getByText('pkg-b')).toBeTruthy()
    expect(within(now).queryByText('pkg-a')).toBeNull()
    // The raw Device key shows only inside the folded run details.
    const details = screen.getByText('Run details').closest('details')!
    expect(details.open).toBe(false)
    expect(details.textContent).toContain('device/thumper')
  })

  it('never names a run on another Device after the chosen host', () => {
    panel({ ...running, deviceKey: 'device/other' }, 'running')
    expect(screen.getByText('Building on another Device.')).toBeTruthy()
  })

  it('offers planning again below an ended run', () => {
    panel(
      {
        ...running,
        phase: RunPhase.CANCELED,
        outcome: { case: 'canceled', value: { reason: 'canceled' } },
      },
      'canceled',
      { presses: new Set(['plan']) },
    )
    expect(screen.getByText('Canceled.')).toBeTruthy()
    // A step the run left running reads Stopped, never Running.
    expect(screen.queryByText('Running')).toBeNull()
    expect(screen.getAllByText('Stopped').length).toBeGreaterThan(0)
    const run = screen.getByRole('region', { name: 'Build run' })
    const plan = screen.getByRole('region', { name: 'Plan a build' })
    expect(
      run.compareDocumentPosition(plan) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()
  })

  it('keeps a cancel reason that says more', () => {
    panel(
      {
        ...running,
        outcome: { case: 'canceled', value: { reason: 'disk full' } },
      },
      'canceled',
    )
    expect(screen.getByText('Canceled: disk full.')).toBeTruthy()
  })

  it('does not repeat a reason that already says canceled', () => {
    panel(
      {
        ...running,
        outcome: {
          case: 'canceled',
          value: { reason: 'Canceled in the OS Editor' },
        },
      },
      'canceled',
    )
    expect(screen.getByText('Canceled in the OS Editor.')).toBeTruthy()
  })

  it('follows a running step log from the build service', async () => {
    const asked: WatchBuildTaskLogsRequest[] = []
    const logs: TaskLogSource = {
      WatchBuildTaskLogs: (req) => {
        asked.push(req)
        return (async function* () {
          yield {
            taskName: 'pkg-b',
            lines: [
              { seq: 1n, text: 'make all' },
              { seq: 2n, text: 'CC main.o' },
            ],
            nextSeq: 2n,
          } as WatchBuildTaskLogsResponse
        })()
      },
    }
    panel(running, 'running', { logs })
    const now = screen.getByRole('region', { name: 'Steps now' })
    await act(async () => {
      fireEvent.click(
        within(now).getByRole('button', { name: 'Show live log' }),
      )
    })
    const pre = await screen.findByLabelText('Log of pkg-b')
    expect(pre.textContent).toBe('make all\nCC main.o')
    expect(asked[0]).toMatchObject({
      runId: 'run-1',
      childSpaceId: 'child-1',
      taskName: 'pkg-b',
      afterSeq: 0n,
      follow: true,
    })
    expect(await screen.findByText('The step ended.')).toBeTruthy()
  })
})

describe('step counts', () => {
  it('words done, reused, running and failed steps', () => {
    const c = stepCounts([
      { name: 'a', complete: true },
      { name: 'b', failed: true },
      { name: 'c', state: 'TaskState_RUNNING' },
    ])
    expect(progressText(c)).toBe('1 of 3 steps done, 1 running, 1 failed')
  })
})

describe('stepLogReducer', () => {
  it('keeps order, skips repeats and caps the lines kept', () => {
    const lines = Array.from({ length: maxLines + 5 }, (_, i) => ({
      seq: BigInt(i + 1),
      text: String(i + 1),
    }))
    let s = stepLogReducer(initialStepLog, {
      type: 'frame',
      frame: { lines, nextSeq: BigInt(lines.length) },
    })
    expect(s.lines.length).toBe(maxLines)
    expect(s.dropped).toBe(5)
    expect(s.lines[0].text).toBe('6')
    s = stepLogReducer(s, {
      type: 'frame',
      frame: { lines: [lines[lines.length - 1]], nextSeq: 3n },
    })
    expect(s.lines.length).toBe(maxLines)
    expect(s.nextSeq).toBe(BigInt(lines.length))
    s = stepLogReducer(s, { type: 'failed', message: 'gone' })
    s = stepLogReducer(s, { type: 'retry' })
    expect(s.phase).toBe('opening')
    expect(s.attempt).toBe(1)
  })
})

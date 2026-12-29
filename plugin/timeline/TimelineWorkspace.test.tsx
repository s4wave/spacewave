import { Profiler } from 'react'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'

import { OutputReportStatus } from '@s4wave/sdk/timeline/runner/runner.pb.js'

import { FakeFrames } from './fake-frames.js'
import { FakeTimelineRunService } from './fake-run-service.js'
import { sampleTimeline } from './sample-timeline.js'
import { TimelineWorkspace } from './TimelineWorkspace.js'

// flush settles microtasks so WatchRunState and RPC replies update React.
async function flush() {
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0))
  })
}

// mount renders the workspace watching a FakeTimelineRunService on fake frames.
function mount(
  timeline = sampleTimeline(),
  options: {
    service?: FakeTimelineRunService
    holderId?: string
    holderName?: string
    scenePane?: React.ReactNode
  } = {},
) {
  const service = options.service ?? new FakeTimelineRunService(timeline)
  const frames = new FakeFrames()
  const commits = { count: 0 }
  const view = render(
    <Profiler id="timeline" onRender={() => commits.count++}>
      <TimelineWorkspace
        timeline={timeline}
        runClient={service}
        holderId={options.holderId ?? 'op/ana'}
        holderName={options.holderName ?? 'Ana'}
        frames={frames}
        scenePane={options.scenePane}
      />
    </Profiler>,
  )
  const advance = (ms: number) => act(() => frames.advance(ms))
  return { ...view, service, frames, commits, advance }
}

// presses returns the transport buttons' labels, in bar order.
function presses() {
  const bar = screen.getByRole('status').parentElement!
  return [...bar.querySelectorAll('button')]
    .map((button) => button.textContent)
    .filter(
      (label) =>
        ![
          'Loop',
          'Beats',
          'Scene',
          'Console',
          'Request control',
          'Release control',
        ].includes(label ?? ''),
    )
}

// press clicks the transport button named label and flushes service replies.
async function press(label: string) {
  fireEvent.click(screen.getByRole('button', { name: label }))
  await flush()
}

// timecode returns the SMPTE readout.
function timecode() {
  return screen.getByLabelText('Timecode').textContent
}

// playhead returns the playhead's position along the lanes.
function playhead(container: HTMLElement) {
  const line = container.querySelector('[data-playhead]')!
  return (line.parentElement as HTMLElement).style.getPropertyValue(
    '--playhead',
  )
}

describe('TimelineWorkspace', () => {
  it('draws each track lane with its clips, segments, and gates', async () => {
    const { container } = mount()
    await flush()
    for (const name of [
      'Score',
      'Drone A',
      'Drone B',
      'Lights',
      'Stage cues',
    ]) {
      expect(screen.getAllByText(name).length).toBeGreaterThan(0)
    }
    expect(
      [...container.querySelectorAll('[data-lane]')].map((l) =>
        l.getAttribute('data-lane'),
      ),
    ).toEqual(['audio', 'spatial', 'spatial', 'control', 'signal'])
    expect(container.querySelectorAll('[data-clip]')).toHaveLength(4)
    expect(screen.getByText('intensity · DMX 1.12')).toBeTruthy()
    expect(screen.getByText('Audio')).toBeTruthy()
    expect(screen.getByText('Spatial 3D · muted')).toBeTruthy()
    expect(screen.getByText('Cues')).toBeTruthy()
    expect(container.querySelectorAll('[data-segment]')).toHaveLength(3)
    expect(screen.getByLabelText('Gate: Cue dancers')).toBeTruthy()
    expect(screen.getByLabelText('Gate: Press GO')).toBeTruthy()
    expect(screen.getByText('00:00:10:00')).toBeTruthy()
  })

  it('requires control lease and shows only the presses the run state allows', async () => {
    mount()
    await flush()
    expect(screen.getByRole('status').textContent).toBe('Stopped')
    expect(screen.getByLabelText('Control lease').textContent).toBe(
      'No controller',
    )
    expect(
      (screen.getByRole('button', { name: 'Arm' }) as HTMLButtonElement)
        .disabled,
    ).toBe(true)

    // Request control, then walk Arm -> Disarm -> Simulate.
    await press('Request control')
    expect(screen.getByLabelText('Control lease').textContent).toBe(
      'You hold control',
    )
    expect(presses()).toEqual(['Simulate', 'Arm'])

    await press('Arm')
    expect(screen.getByRole('status').textContent).toBe('Armed')
    expect(presses()).toEqual(['Play', 'Disarm', 'E-stop'])

    await press('Disarm')
    expect(presses()).toEqual(['Simulate', 'Arm'])

    await press('Simulate')
    expect(screen.getByRole('status').textContent).toBe('Simulating')
    expect(presses()).toEqual(['Hold', 'Stop'])
  })

  it('shows the holder to a second viewer and refuses control request', async () => {
    const timeline = sampleTimeline()
    const service = new FakeTimelineRunService(timeline)
    await service.AcquireControl({ holderId: 'op/ana', holderName: 'Ana' })

    mount(timeline, { service, holderId: 'op/ben', holderName: 'Ben' })
    await flush()

    expect(screen.getByLabelText('Control lease').textContent).toBe(
      'Control held by Ana',
    )
    expect(
      (screen.getByRole('button', { name: 'Arm' }) as HTMLButtonElement)
        .disabled,
    ).toBe(true)

    await press('Request control')
    expect(screen.getByRole('alert').textContent).toBe('control is held by Ana')
  })

  it('shows lost lease and unknown outputs until outputs report', async () => {
    const timeline = sampleTimeline()
    const service = new FakeTimelineRunService(timeline, {
      defaultTtlMs: 5_000,
    })
    mount(timeline, { service })
    await flush()

    await press('Request control')
    await press('Arm')
    await press('Play')
    expect(screen.getByRole('status').textContent).toBe('Playing live')

    // Expire lease: run stops and unknown outputs appear.
    await act(async () => {
      service.advanceTime(6_000)
    })
    await flush()
    expect(screen.getByRole('status').textContent).toBe(
      'Stopped: outputs unknown',
    )
    expect(screen.getByLabelText('Control lease').textContent).toBe(
      'Control lease lost (Ana)',
    )
    expect(screen.getByLabelText('Output status').textContent).toContain(
      'Outputs unknown:',
    )

    // Re-acquiring control still disables Arm until every output reports.
    await press('Request control')
    expect(
      (screen.getByRole('button', { name: 'Arm' }) as HTMLButtonElement)
        .disabled,
    ).toBe(true)

    for (const out of service.snapshot().outputs ?? []) {
      await service.ReportOutput({
        outputId: out.outputId,
        status: OutputReportStatus.STOPPED,
      })
    }
    await flush()
    expect(screen.getByRole('status').textContent).toBe('Stopped')
    expect(
      (screen.getByRole('button', { name: 'Arm' }) as HTMLButtonElement)
        .disabled,
    ).toBe(false)
  })

  it('moves the playhead each frame without rendering', async () => {
    const { container, commits, advance } = mount()
    await flush()
    await press('Request control')
    await press('Arm')
    await press('Play')
    const settled = commits.count

    advance(0)
    advance(1000)
    advance(1000)
    expect(timecode()).toBe('00:00:02:00')
    expect(playhead(container)).not.toBe('0%')
    expect(commits.count).toBe(settled)
  })
})

describe('TimelineWorkspace stop/rearm readiness flow', () => {
  it('shows stopped and unknown outputs and offers Check readiness before rearming', async () => {
    const timeline = sampleTimeline()
    let lightsReady = false
    const service = new FakeTimelineRunService(timeline, {
      outputSinks: {
        'trk/drone': {
          onStop: () => ({ confirmed: true }),
          onCheckReadiness: () => ({ confirmed: true }),
        },
        'trk/lights': {
          onStop: () => ({ confirmed: false }),
          onCheckReadiness: () => ({ confirmed: lightsReady }),
        },
      },
    })
    mount(timeline, { service })
    await flush()

    await press('Request control')
    await press('Arm')
    await press('Play')
    await press('Stop')

    expect(screen.getByLabelText('Output status').textContent).toBe(
      'Outputs unknown: Lights (stopped: Drone A)',
    )
    expect(
      (screen.getByRole('button', { name: 'Arm' }) as HTMLButtonElement)
        .disabled,
    ).toBe(true)

    lightsReady = true
    await press('Check readiness')
    expect(screen.getByRole('status').textContent).toBe('Stopped')
    expect(
      (screen.getByRole('button', { name: 'Arm' }) as HTMLButtonElement)
        .disabled,
    ).toBe(false)
  })
})

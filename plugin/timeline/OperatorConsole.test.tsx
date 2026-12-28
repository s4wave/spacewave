import { Profiler } from 'react'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { OutputReportStatus } from '@s4wave/sdk/timeline/runner/runner.pb.js'
import type { Timeline } from '@s4wave/sdk/timeline/timeline.pb.js'

import { FakeFrames } from './fake-frames.js'
import { FakeTimelineRunService } from './fake-run-service.js'
import { PRIMARY_SETTLE_MS } from './operator-console-constants.js'
import { sampleTimeline } from './sample-timeline.js'
import { TimelineWorkspace } from './TimelineWorkspace.js'

// flush settles microtasks so WatchRunState and RPC replies update React.
async function flush() {
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0))
  })
}

// mount renders the workspace over a FakeTimelineRunService and switches it to
// the Operator Console.
function mount(
  timeline: Timeline = sampleTimeline(),
  options: {
    service?: FakeTimelineRunService
    holderId?: string
    holderName?: string
  } = {},
) {
  const service = options.service ?? new FakeTimelineRunService(timeline)
  const frames = new FakeFrames()
  const commits = { count: 0 }
  const view = render(
    <Profiler id="console" onRender={() => commits.count++}>
      <TimelineWorkspace
        timeline={timeline}
        runClient={service}
        holderId={options.holderId ?? 'op/ana'}
        holderName={options.holderName ?? 'Ana'}
        frames={frames}
      />
    </Profiler>,
  )

  fireEvent.click(screen.getByRole('button', { name: 'Console' }))
  const advance = (ms: number) => act(() => frames.advance(ms))
  const settle = () => advance(PRIMARY_SETTLE_MS)
  return { ...view, service, frames, commits, advance, settle }
}

// banner returns the state banner.
function banner() {
  return screen.getByRole('status')
}

// title returns the banner's headline.
function title() {
  return banner().firstElementChild?.textContent
}

// tap presses the console button named label and flushes service replies.
async function tap(label: string) {
  fireEvent.click(screen.getByRole('button', { name: label }))
  await flush()
}

// button returns the console button named label.
function button(label: string) {
  return screen.getByRole('button', { name: label }) as HTMLButtonElement
}

// text returns the text of the element labelled label.
function text(label: string) {
  return screen.getByLabelText(label).textContent
}

// expectEstop checks E-STOP is on screen and enabled exactly when live.
function expectEstop(live: boolean) {
  expect(button('E-STOP').disabled).toBe(!live)
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('OperatorConsole', () => {
  it('walks STANDBY, READY, GO, HOLD, GO, ESTOP, and Clear via service', async () => {
    const { service, settle } = mount()
    await flush()
    expect(title()).toBe('STANDBY')
    expect(banner().getAttribute('data-tone')).toBe('idle')
    expect(text('Timecode')).toBe('00:00:00:00')
    expect(text('Current segment')).toBe('Intro')
    expect(text('Next gate')).toBe('Cue dancers')
    expect(text('Time to next gate')).toBe('00:00:04:00')
    expectEstop(false)

    // Acquire control, arm, and call GO.
    await tap('Request control')
    await tap('ARM')
    expect(title()).toBe('READY')
    expect(button('Disarm')).toBeTruthy()
    expectEstop(true)
    settle()

    await tap('GO')
    expect(title()).toBe('RUNNING')
    expect(banner().getAttribute('data-tone')).toBe('live')

    // Service reaches the first WAIT_OPERATOR gate at 4s.
    await act(async () => {
      service.advanceTime(4_500)
    })
    await flush()
    expect(title()).toBe('HOLDING AT GATE')
    expect(text('Timecode')).toBe('00:00:04:00')
    expect(text('Current segment')).toBe('Dancers')
    expect(text('Next gate')).toBe('Press GO')
    expectEstop(true)
    settle()

    // RELEASE GATE resumes live playback, then E-STOP latches and clears.
    await tap('RELEASE GATE')
    expect(title()).toBe('RUNNING')
    settle()

    await tap('E-STOP')
    expect(title()).toBe('E-STOP LATCHED')
    expectEstop(false)

    await tap('Clear E-STOP')
    await tap('Confirm clear')
    expect(title()).toBe('STANDBY')
  })

  it('allows a second viewer to trigger E-STOP while keeping ARM/GO blocked', async () => {
    const timeline = sampleTimeline()
    const service = new FakeTimelineRunService(timeline)
    const acq = await service.AcquireControl({
      holderId: 'op/ana',
      holderName: 'Ana',
    })
    const leaseId = acq.snapshot?.lease?.leaseId ?? ''
    await service.SendCommand({
      holderId: 'op/ana',
      leaseId,
      command: 2,
    })

    mount(timeline, { service, holderId: 'op/ben', holderName: 'Ben' })
    await flush()

    expect(title()).toBe('READY')
    expect(text('Control lease')).toBe('Control held by Ana')
    expect(button('GO').disabled).toBe(true)
    expectEstop(true)

    await tap('E-STOP')
    expect(title()).toBe('E-STOP LATCHED')
  })

  it('shows unknown outputs on lease loss until outputs report', async () => {
    const timeline = sampleTimeline()
    const service = new FakeTimelineRunService(timeline, {
      defaultTtlMs: 3_000,
    })
    mount(timeline, { service })
    await flush()

    await tap('Request control')
    await tap('ARM')
    await act(async () => {
      service.advanceTime(4_000)
    })
    await flush()

    expect(title()).toBe('STANDBY')
    expect(banner().getAttribute('data-tone')).toBe('fault')
    expect(text('Output status')).toContain('Outputs unknown:')
    expect(button('ARM').disabled).toBe(true)

    await tap('Request control')
    for (const out of service.snapshot().outputs ?? []) {
      await service.ReportOutput({
        outputId: out.outputId,
        status: OutputReportStatus.STOPPED,
      })
    }
    await flush()
    expect(button('ARM').disabled).toBe(false)
  })
})

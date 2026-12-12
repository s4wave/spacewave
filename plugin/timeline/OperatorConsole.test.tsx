import { Profiler } from 'react'
import { act, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { Timeline } from '@s4wave/sdk/timeline/timeline.pb.js'

import { FakeFrames } from './fake-frames.js'
import { PRIMARY_SETTLE_MS } from './operator-console-constants.js'
import { sampleTimeline } from './sample-timeline.js'
import { TimelineWorkspace } from './TimelineWorkspace.js'

// mount renders the workspace over a Timeline on fake frames, switches it to
// the Operator Console, and counts the React commits under it.
function mount(timeline: Timeline = sampleTimeline()) {
  // Render the editor and count its commits.
  const frames = new FakeFrames()
  const commits = { count: 0 }
  const view = render(
    <Profiler id="console" onRender={() => commits.count++}>
      <TimelineWorkspace timeline={timeline} frames={frames} />
    </Profiler>,
  )

  // Switch to the console and hand back the frame controls.
  fireEvent.click(screen.getByRole('button', { name: 'Console' }))
  const advance = (ms: number) => act(() => frames.advance(ms))
  const settle = () => advance(PRIMARY_SETTLE_MS)
  return { ...view, frames, commits, advance, settle }
}

// banner returns the state banner.
function banner() {
  return screen.getByRole('status')
}

// title returns the banner's headline.
function title() {
  return banner().firstElementChild?.textContent
}

// tap presses the console button named label.
function tap(label: string) {
  fireEvent.click(screen.getByRole('button', { name: label }))
}

// button returns the console button named label.
function button(label: string) {
  return screen.getByRole('button', { name: label }) as HTMLButtonElement
}

// text returns the text of the element labelled label.
function text(label: string) {
  return screen.getByLabelText(label).textContent
}

// expectEstop checks the E-STOP is on screen and enabled exactly when live.
function expectEstop(live: boolean) {
  expect(button('E-STOP').disabled).toBe(!live)
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('OperatorConsole', () => {
  it('walks STANDBY, READY, GO, HOLD, GO, ESTOP, and Clear', () => {
    // STANDBY offers ARM, with the first gate on the cue card.
    const { advance, settle } = mount()
    expect(title()).toBe('STANDBY')
    expect(banner().getAttribute('data-tone')).toBe('idle')
    expect(text('Timecode')).toBe('00:00:00:00')
    expect(text('Current segment')).toBe('Intro')
    expect(text('Next gate')).toBe('Cue dancers')
    expect(text('Time to next gate')).toBe('00:00:04:00')
    expectEstop(false)

    // ARM loads the bounds and READY offers GO.
    tap('ARM')
    expect(title()).toBe('READY')
    expect(button('Disarm')).toBeTruthy()
    expectEstop(true)
    settle()

    // GO runs the show until it holds at the first operator gate.
    tap('GO')
    expect(title()).toBe('RUNNING')
    expect(banner().getAttribute('data-tone')).toBe('live')
    advance(0)
    advance(4500)
    expect(title()).toBe('HOLDING AT GATE')
    expect(text('Timecode')).toBe('00:00:04:00')
    expect(screen.getByText('Cue dancers', { selector: 'span' })).toBeTruthy()
    expect(text('Current segment')).toBe('Dancers')
    expect(text('Next gate')).toBe('Press GO')
    expect(text('Time to next gate')).toBe('00:00:06:00')
    expectEstop(true)
    settle()

    // RELEASE GATE hands the show back to the clock.
    tap('RELEASE GATE')
    expect(title()).toBe('RUNNING')
    advance(0)
    advance(1000)
    expect(text('Timecode')).toBe('00:00:05:00')

    // HOLD stops it at an operator gate where the playhead is.
    tap('HOLD')
    expect(title()).toBe('HOLDING AT GATE')
    expect(screen.getByText('Operator hold')).toBeTruthy()
    advance(800)
    expect(text('Timecode')).toBe('00:00:05:00')

    // GO again, then E-STOP latches without any settle time.
    tap('RELEASE GATE')
    expect(title()).toBe('RUNNING')
    advance(0)
    tap('E-STOP')
    expect(title()).toBe('E-STOP LATCHED')
    expect(banner().getAttribute('aria-live')).toBe('assertive')
    expect(screen.getByText('E-stop pressed')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'GO' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'RELEASE GATE' })).toBeNull()
    expectEstop(false)

    // Clearing takes a confirmation and returns to STANDBY, never to GO.
    tap('Clear E-STOP')
    expect(screen.getByRole('dialog')).toBeTruthy()
    tap('Confirm clear')
    expect(title()).toBe('STANDBY')
    expect(text('Timecode')).toBe('00:00:00:00')
    expect(button('ARM').disabled).toBe(false)
  })

  it('keeps E-STOP latched when the clear is cancelled', () => {
    // Latch an E-stop from READY.
    mount()
    tap('ARM')
    tap('E-STOP')
    expect(title()).toBe('E-STOP LATCHED')

    // Cancelling the confirmation leaves the latch and offers Clear again.
    tap('Clear E-STOP')
    tap('Cancel')
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(title()).toBe('E-STOP LATCHED')
    expect(button('Clear E-STOP')).toBeTruthy()
  })

  it('ignores a primary tap that lands as its action changes', () => {
    // A double tap on GO does not also press HOLD.
    const { advance } = mount()
    tap('ARM')
    advance(PRIMARY_SETTLE_MS - 1)
    tap('GO')
    expect(title()).toBe('READY')
    advance(1)
    tap('GO')
    expect(title()).toBe('RUNNING')
    tap('HOLD')
    expect(title()).toBe('RUNNING')

    // A tap landing as the run reaches a gate does not release it.
    advance(0)
    advance(4500)
    expect(title()).toBe('HOLDING AT GATE')
    tap('RELEASE GATE')
    expect(title()).toBe('HOLDING AT GATE')
    advance(PRIMARY_SETTLE_MS)
    tap('RELEASE GATE')
    expect(title()).toBe('RUNNING')

    // E-STOP never waits for the settle time.
    tap('E-STOP')
    expect(title()).toBe('E-STOP LATCHED')
  })

  it('moves the timecode and cue card each frame without rendering', () => {
    // Start a live run and let its first frame settle.
    const { commits, advance, settle } = mount()
    tap('ARM')
    settle()
    tap('GO')
    advance(0)
    const settled = commits.count

    // Fifty frames move the readouts through refs alone.
    for (let i = 0; i < 50; i++) advance(20)
    expect(commits.count).toBe(settled)
    expect(text('Timecode')).toBe('00:00:01:00')
    expect(text('Current segment')).toBe('Intro')
    expect(text('Time to next gate')).toBe('00:00:03:00')
  })

  it('rehearses a gate in SIMULATE with the E-STOP disarmed', () => {
    // SIMULATE runs the clock without arming hardware.
    const { advance, settle } = mount()
    tap('Simulate')
    expect(title()).toBe('SIMULATE')
    expect(banner().getAttribute('data-tone')).toBe('preview')
    expectEstop(false)
    expect(button('E-STOP').title).toBe('No hardware armed')

    // The rehearsal waits at the gate until released.
    advance(0)
    advance(4500)
    expect(title()).toBe('SIMULATE')
    expect(screen.getByText('Rehearsal waiting: Cue dancers')).toBeTruthy()
    settle()
    tap('RELEASE GATE')
    expect(screen.getByText('Rehearsal, hardware disarmed')).toBeTruthy()

    // Stop ends the rehearsal in STANDBY.
    tap('Stop')
    expect(title()).toBe('STANDBY')
  })

  it('refuses to arm a Timeline without bounds or content', () => {
    // A Timeline without safety bounds can rehearse but not arm.
    const { unmount } = mount(sampleTimeline(false))
    expect(button('ARM').disabled).toBe(true)
    expect(
      screen.getAllByText('Set safety bounds before arming').length,
    ).toBeGreaterThan(0)
    expect(button('Simulate').disabled).toBe(false)
    unmount()

    // An empty Timeline takes no run at all and shows no gates.
    mount({ name: 'Empty', timebase: { fpsNum: 30, fpsDen: 1 } })
    expect(button('ARM').disabled).toBe(true)
    expect(button('Simulate').disabled).toBe(true)
    expect(text('Current segment')).toBe('No segments')
    expect(text('Next gate')).toBe('End of show')
    expect(text('Time to next gate')).toBe('00:00:00:00')
    expectEstop(false)
  })

  it('works from the keyboard with large touch targets', async () => {
    // Every console control is a named button with a touch-sized target.
    mount()
    const user = userEvent.setup()
    for (const label of ['ARM', 'E-STOP']) {
      expect(button(label).className).toContain('touch-manipulation')
    }
    expect(button('ARM').className).toContain('h-24')
    expect(button('E-STOP').className).toContain('h-20')
    expect(banner().getAttribute('aria-live')).toBe('polite')

    // Tab reaches ARM and Enter presses it.
    button('ARM').focus()
    await user.keyboard('{Enter}')
    expect(title()).toBe('READY')

    // Tab from the primary reaches E-STOP, and Space latches it.
    await user.tab()
    expect(document.activeElement?.textContent).toBe('Disarm')
    await user.tab()
    expect(document.activeElement?.textContent).toBe('E-STOP')
    await user.keyboard(' ')
    expect(title()).toBe('E-STOP LATCHED')
  })

  it('switches between the editor and the console over one run', () => {
    // Arm in the console, then the editor's transport shows the same run.
    mount()
    tap('ARM')
    tap('Editor')
    expect(screen.queryByLabelText('Operator console')).toBeNull()
    expect(screen.getByRole('status').textContent).toBe('Armed')

    // Back in the console the run is still READY.
    tap('Console')
    expect(title()).toBe('READY')
  })

  it('opens on the console on a phone-width screen', () => {
    // Report a phone-width viewport to the media query.
    vi.spyOn(window, 'matchMedia').mockImplementation(
      (query: string) =>
        ({
          matches: query.includes('max-width'),
          media: query,
          addEventListener: () => {},
          removeEventListener: () => {},
        }) as unknown as MediaQueryList,
    )

    // The workspace opens on the console without a switch.
    render(<TimelineWorkspace timeline={sampleTimeline()} />)
    expect(screen.getByLabelText('Operator console')).toBeTruthy()
    expect(title()).toBe('STANDBY')
  })
})

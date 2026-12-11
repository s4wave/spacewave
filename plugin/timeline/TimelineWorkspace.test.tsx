import { Profiler } from 'react'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'

import { FakeFrames } from './fake-frames.js'
import { sampleTimeline } from './sample-timeline.js'
import { TimelineWorkspace } from './TimelineWorkspace.js'

// mount renders the workspace over a Timeline on fake frames, counting the
// React commits under it.
function mount(timeline = sampleTimeline(), scenePane?: React.ReactNode) {
  const frames = new FakeFrames()
  const commits = { count: 0 }
  const view = render(
    <Profiler id="timeline" onRender={() => commits.count++}>
      <TimelineWorkspace
        timeline={timeline}
        frames={frames}
        scenePane={scenePane}
      />
    </Profiler>,
  )
  const advance = (ms: number) => act(() => frames.advance(ms))
  return { ...view, frames, commits, advance }
}

// presses returns the transport buttons' labels, in bar order.
function presses() {
  const bar = screen.getByRole('status').parentElement!
  return [...bar.querySelectorAll('button')]
    .map((button) => button.textContent)
    .filter((label) => !['Beats', 'Scene', 'Console'].includes(label ?? ''))
}

// press clicks the transport button named label.
function press(label: string) {
  fireEvent.click(screen.getByRole('button', { name: label }))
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
  it('draws each track lane with its clips, segments, and gates', () => {
    const { container } = mount()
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

  it('shows only the presses the run state allows', () => {
    mount()
    expect(screen.getByRole('status').textContent).toBe('Stopped')
    expect(presses()).toEqual(['Simulate', 'Arm'])

    press('Arm')
    expect(screen.getByRole('status').textContent).toBe('Armed')
    expect(presses()).toEqual(['Play', 'Disarm', 'E-stop'])

    press('Disarm')
    expect(presses()).toEqual(['Simulate', 'Arm'])

    press('Simulate')
    expect(screen.getByRole('status').textContent).toBe('Simulating')
    expect(presses()).toEqual(['Hold', 'Stop'])
  })

  it('moves the playhead each frame without rendering', () => {
    const { container, commits, advance } = mount()
    press('Arm')
    press('Play')
    advance(0)
    const settled = commits.count

    for (let i = 0; i < 50; i++) advance(20)
    expect(commits.count).toBe(settled)
    expect(timecode()).toBe('00:00:01:00')
    expect(playhead(container)).toMatch(/^8\.33/)
  })

  it('holds at a gate until GO, then plays on', () => {
    const { advance } = mount()
    press('Arm')
    press('Play')
    advance(0)
    advance(4500)
    expect(screen.getByRole('status').textContent).toBe('Holding: Cue dancers')
    expect(screen.getByRole('status').getAttribute('data-tone')).toBe('wait')
    expect(presses()).toEqual(['GO', 'Stop', 'E-stop'])
    expect(timecode()).toBe('00:00:04:00')

    advance(2000)
    expect(timecode()).toBe('00:00:04:00')

    press('GO')
    expect(screen.getByRole('status').textContent).toBe('Playing live')
    advance(0)
    advance(1000)
    expect(timecode()).toBe('00:00:05:00')
  })

  it('rehearses a gate in Simulate', () => {
    const { advance } = mount()
    press('Simulate')
    advance(0)
    advance(4500)
    expect(screen.getByRole('status').textContent).toBe(
      'Simulating: Cue dancers',
    )
    expect(presses()).toEqual(['GO', 'Stop'])
    press('GO')
    expect(screen.getByRole('status').textContent).toBe('Simulating')
  })

  it('latches E-stop until cleared', () => {
    const { advance } = mount()
    press('Arm')
    press('Play')
    advance(0)
    advance(1000)
    press('E-stop')
    expect(screen.getByRole('status').textContent).toBe('E-stop latched')
    expect(screen.getByRole('status').getAttribute('data-tone')).toBe('fault')
    expect(presses()).toEqual(['Clear E-stop'])
    expect(screen.getByText('E-stop pressed')).toBeTruthy()
    advance(1000)
    expect(timecode()).toBe('00:00:01:00')

    press('Clear E-stop')
    expect(screen.getByRole('status').textContent).toBe('Stopped')
    expect(timecode()).toBe('00:00:00:00')
  })

  it('disables Arm without safety bounds and both runs when empty', () => {
    const { unmount } = mount(sampleTimeline(false))
    const arm = screen.getByRole('button', { name: 'Arm' })
    expect((arm as HTMLButtonElement).disabled).toBe(true)
    expect(screen.getByText('Set safety bounds before arming')).toBeTruthy()
    expect(
      (screen.getByRole('button', { name: 'Simulate' }) as HTMLButtonElement)
        .disabled,
    ).toBe(false)
    unmount()

    mount({ name: 'Empty', timebase: { fpsNum: 30, fpsDen: 1 } })
    for (const label of ['Simulate', 'Arm']) {
      const button = screen.getByRole('button', { name: label })
      expect((button as HTMLButtonElement).disabled).toBe(true)
    }
    expect(screen.getByText('This Timeline has no tracks.')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Beats' })).toBeNull()
  })

  it('toggles the beat grid', () => {
    const { container } = mount()
    expect(container.querySelectorAll('[data-beat]')).toHaveLength(3)
    fireEvent.click(screen.getByRole('button', { name: 'Beats' }))
    expect(container.querySelectorAll('[data-beat]')).toHaveLength(0)
  })

  it('splits in the Scene preview when one is offered', () => {
    const { unmount } = mount(sampleTimeline(), <p>Scene here</p>)
    expect(screen.queryByText('Scene here')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Scene' }))
    expect(screen.getByLabelText('Scene preview').textContent).toBe(
      'Scene here',
    )
    unmount()

    mount()
    expect(screen.queryByRole('button', { name: 'Scene' })).toBeNull()
  })
})

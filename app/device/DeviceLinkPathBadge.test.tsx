import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { DeviceLinkPathClass } from '@s4wave/sdk/device/device.pb.js'

import { DeviceLinkPathBadge } from './DeviceLinkPathBadge.js'

// badgeTone reads the tone the rendered badge uses.
function badgeTone(container: HTMLElement): string | null {
  return (
    container
      .querySelector('[data-link-path]')
      ?.getAttribute('data-link-path') ?? null
  )
}

describe('DeviceLinkPathBadge', () => {
  afterEach(() => {
    cleanup()
  })

  it('follows a Device from Offline through Local network and Direct nearby to Cloud', () => {
    // Offline: no live link, changes stay queued locally.
    const { container, rerender } = render(
      <DeviceLinkPathBadge linkPath={DeviceLinkPathClass.OFFLINE} />,
    )
    expect(screen.getByText('Offline')).toBeDefined()
    expect(badgeTone(container)).toBe('idle')

    // Local network: the Device joins over shared Wi-Fi.
    rerender(<DeviceLinkPathBadge linkPath={DeviceLinkPathClass.LAN} />)
    expect(screen.getByText('Local network')).toBeDefined()
    expect(badgeTone(container)).toBe('lan')

    // Direct nearby: in radio range, the direct link wins.
    rerender(
      <DeviceLinkPathBadge linkPath={DeviceLinkPathClass.DIRECT_NEARBY} />,
    )
    expect(screen.getByLabelText('Link: Direct nearby')).toBeDefined()
    expect(badgeTone(container)).toBe('direct')

    // Cloud: walking away while online falls back to the cloud path.
    rerender(<DeviceLinkPathBadge linkPath={DeviceLinkPathClass.CLOUD} />)
    expect(screen.getByText('Cloud')).toBeDefined()
    expect(badgeTone(container)).toBe('away')
    expect(screen.queryByText('Direct nearby')).toBeNull()
  })

  it('walks the away transitions of NearbyLink.tla', () => {
    // LeaveRangeOffline, GainInternet, LoseInternet, EnterRange in turn.
    const steps: Array<[DeviceLinkPathClass, string]> = [
      [DeviceLinkPathClass.DIRECT_NEARBY, 'Direct nearby'],
      [DeviceLinkPathClass.OFFLINE, 'Offline'],
      [DeviceLinkPathClass.CLOUD, 'Cloud'],
      [DeviceLinkPathClass.OFFLINE, 'Offline'],
      [DeviceLinkPathClass.DIRECT_NEARBY, 'Direct nearby'],
    ]
    const { rerender } = render(<DeviceLinkPathBadge linkPath={steps[0][0]} />)
    for (const [linkPath, label] of steps) {
      rerender(<DeviceLinkPathBadge linkPath={linkPath} />)
      expect(screen.getByLabelText(`Link: ${label}`)).toBeDefined()
    }
  })

  it('claims no path while the class is unknown', () => {
    const { container, rerender } = render(
      <DeviceLinkPathBadge linkPath={undefined} />,
    )
    expect(container.textContent).toBe('')
    rerender(<DeviceLinkPathBadge linkPath={DeviceLinkPathClass.UNKNOWN} />)
    expect(container.textContent).toBe('')
  })
})

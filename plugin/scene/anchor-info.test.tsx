// @vitest-environment happy-dom
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import {
  GeodeticAnchor,
  GeodeticAnchorSource,
} from '@s4wave/sdk/scene/scene.pb.js'

import { AnchorReadout } from './AnchorReadout.js'
import { describeAnchor } from './anchor-info.js'

afterEach(() => {
  cleanup()
})

describe('anchor-info and AnchorReadout', () => {
  it('shows recorded accuracy and measured source when zoomed out', () => {
    const anchor = GeodeticAnchor.create({
      latitude: 37.7749,
      longitude: -122.4194,
      height: 10,
      heading: 30,
      accuracyMeters: 0.25,
      source: GeodeticAnchorSource.MEASURED,
    })
    render(<AnchorReadout anchor={anchor} />)
    expect(screen.getByTestId('anchor-accuracy').textContent).toBe('±0.25 m')
    expect(screen.getByTestId('anchor-source').textContent).toBe('Measured')
  })

  it('shows typed source and formats kilometer accuracy cleanly', () => {
    const anchor = GeodeticAnchor.create({
      latitude: 37.7749,
      longitude: -122.4194,
      height: 10,
      heading: 30,
      accuracyMeters: 1500,
      source: GeodeticAnchorSource.TYPED,
    })
    render(<AnchorReadout anchor={anchor} />)
    expect(screen.getByTestId('anchor-accuracy').textContent).toBe('±1.5 km')
    expect(screen.getByTestId('anchor-source').textContent).toBe('Typed in')
  })

  it('reads an old anchor encoded without accuracy or source as unknown', () => {
    const legacyBytes = GeodeticAnchor.toBinary({
      latitude: 37.7749,
      longitude: -122.4194,
      height: 10,
      heading: 30,
    })
    const decoded = GeodeticAnchor.fromBinary(legacyBytes)
    const summary = describeAnchor(decoded)
    expect(summary.accuracyKnown).toBe(false)
    expect(summary.accuracyLabel).toBe('Unknown')
    expect(summary.source).toBe(GeodeticAnchorSource.UNKNOWN)
    expect(summary.sourceLabel).toBe('Unknown')

    render(<AnchorReadout anchor={decoded} />)
    expect(screen.getByTestId('anchor-accuracy').textContent).toBe('Unknown')
    expect(screen.getByTestId('anchor-source').textContent).toBe('Unknown')
  })
})

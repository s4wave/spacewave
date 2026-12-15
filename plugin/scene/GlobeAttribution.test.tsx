import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { GlobeAttribution } from './GlobeAttribution.js'

describe('GlobeAttribution', () => {
  afterEach(cleanup)

  it('labels the logo Google Maps within the policy size and shows the credits', () => {
    render(
      <GlobeAttribution
        attributions={[
          { type: 'image', value: '/google-maps-logo.svg' },
          { type: 'string', value: 'Google; Landsat / Copernicus' },
        ]}
        onHeight={() => {}}
      />,
    )
    const logo = screen.getByAltText('Google Maps')
    expect(logo.getAttribute('src')).toBe('/google-maps-logo.svg')
    expect(logo.className).toContain('h-4.5')
    expect(logo.className).toContain('mt-2.5')
    expect(logo.className).toContain('mx-2.5')
    expect(logo.className).toContain('mb-1.25')
    expect(screen.getByText('Google; Landsat / Copernicus')).toBeTruthy()
  })

  it('reports 0 once it is gone', () => {
    const onHeight = vi.fn()
    const view = render(
      <GlobeAttribution attributions={[]} onHeight={onHeight} />,
    )
    view.unmount()
    expect(onHeight).toHaveBeenLastCalledWith(0)
  })
})

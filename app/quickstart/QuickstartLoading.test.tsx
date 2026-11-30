import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'

import { setExperimentalFeaturesEnabled } from '@s4wave/app/experimental-features.js'

import { StaticProvider } from '@s4wave/app/prerender/StaticContext.js'
import { browserStartupPhaseRail } from '@s4wave/app/loading/status/browser-startup-model.js'
import { RouterProvider } from '@s4wave/web/router/router.js'

import { QuickstartLoading } from './QuickstartLoading.js'

function renderQuickstartLoading(path = '/quickstart/drive') {
  return render(
    <RouterProvider path={path} onNavigate={() => {}}>
      <StaticProvider>
        <QuickstartLoading isDev={false} />
      </StaticProvider>
    </RouterProvider>,
  )
}

describe('QuickstartLoading', () => {
  afterEach(() => {
    globalThis.__swBootStatus = undefined
    setExperimentalFeaturesEnabled(false)
    vi.unstubAllGlobals()
    cleanup()
  })

  it('renders the projected browser startup phase', () => {
    globalThis.__swBootStatus = {
      phase: 'wasm',
      detail: 'Preparing runtime...',
      state: 'loading',
    }

    renderQuickstartLoading()

    expect(
      screen.getByText('Connect').parentElement?.getAttribute('aria-current'),
    ).toBeTruthy()
    expect(screen.queryByText('7%')).toBeNull()
    expect(screen.queryByRole('progressbar')).toBeNull()
    expect(
      screen.getByRole('heading', { name: 'Preparing your Drive' }),
    ).toBeTruthy()
    expect(screen.getByLabelText('Startup phases')).toBeTruthy()
    for (const phase of browserStartupPhaseRail) {
      expect(screen.getAllByText(phase.label).length).toBeGreaterThan(0)
    }
  })

  it('renders the default startup projection before boot progress arrives', () => {
    renderQuickstartLoading()

    expect(
      screen.getByText('Prepare').parentElement?.getAttribute('aria-current'),
    ).toBeTruthy()
  })

  it('treats unavailable quickstart ids as not-available public routes', () => {
    renderQuickstartLoading('/quickstart/cdn')

    expect(
      screen.getByRole('heading', { name: 'Quickstart not available' }),
    ).toBeTruthy()
    expect(
      screen.getByText(
        'The "cdn" quickstart is not part of the current public Spacewave catalog. Choose an available quickstart from the home page.',
      ),
    ).toBeTruthy()
    const backLink = screen.getByRole('link', { name: 'Back to home' })
    expect(backLink.getAttribute('href')).toBe('/')
  })

  it('offers experimental features for an experimental quickstart, then forwards to the app', () => {
    const replace = vi.fn()
    vi.stubGlobal('location', { ...window.location, replace })
    renderQuickstartLoading('/quickstart/v86')

    expect(
      screen.getByRole('heading', { name: 'This quickstart is experimental' }),
    ).toBeTruthy()
    expect(replace).not.toHaveBeenCalled()

    act(() => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Turn on experimental features' }),
      )
    })

    expect(replace).toHaveBeenCalledWith('/#/quickstart/v86')
    expect(
      screen.getByRole('heading', { name: 'Preparing your workspace' }),
    ).toBeTruthy()
  })
})

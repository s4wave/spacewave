import React from 'react'
import { act, cleanup, render } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { createLiveViewComponent } from './view-loader.js'
import { WebViewErrorBoundary } from './web-view-error-boundary.js'
import {
  loadWebViewScriptModule,
  WebViewRootAssetLoadError,
} from './web-view-module-loader.js'

vi.mock('./web-view-module-loader.js', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  loadWebViewScriptModule: vi.fn(),
}))

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

it('loads a view again after its plugin was briefly unavailable', async () => {
  vi.useFakeTimers()
  vi.spyOn(console, 'error').mockImplementation(() => {})
  vi.spyOn(console, 'log').mockImplementation(() => {})

  // Fail the first load as a plugin that restarts does.
  const scriptPath = '/b/pa/spacewave-notes/v/NotebookViewer.mjs'
  const load = vi.mocked(loadWebViewScriptModule)
  load.mockRejectedValueOnce(
    new WebViewRootAssetLoadError({
      scriptPath,
      status: 500,
      ok: false,
      classification: 'unavailable',
    }),
  )
  load.mockResolvedValue({ default: () => 'the notebook' })

  // The boundary shows the failure and counts down to a retry. React leaves a
  // view that loads during act alone until the act ends, so await each one.
  const View = createLiveViewComponent(scriptPath)
  const mount = () =>
    act(async () =>
      render(
        React.createElement(
          WebViewErrorBoundary,
          {},
          React.createElement(View),
        ),
      ),
    )
  const first = await mount()
  expect(first.container.textContent).toContain('Failed to load plugin asset')

  // The retry loads the module, and a later mount reuses it.
  await act(() => vi.advanceTimersByTimeAsync(1000))
  await act(() => vi.advanceTimersByTimeAsync(1000))
  expect(first.container.textContent).toBe('the notebook')
  const loads = load.mock.calls.length
  const second = await mount()
  expect(second.container.textContent).toBe('the notebook')
  expect(load).toHaveBeenCalledTimes(loads)
})

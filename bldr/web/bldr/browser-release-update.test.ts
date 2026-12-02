import { afterEach, describe, expect, it, vi } from 'vitest'

import {
  initBrowserReleaseUpdates,
  reloadStaleReleaseDocument,
} from './browser-release-update.js'

describe('browser release lifecycle sync probes', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  it('does not install an automatic reload handler for release promotion', () => {
    const addEventListener = vi.fn()
    vi.stubGlobal('navigator', { serviceWorker: { addEventListener } })
    vi.spyOn(document, 'addEventListener').mockImplementation(() => {})
    vi.spyOn(window, 'addEventListener').mockImplementation(() => {})
    initBrowserReleaseUpdates()
    expect(addEventListener).not.toHaveBeenCalled()
  })

  it('posts bldrSyncManifest when the page becomes visible, focused, or online', () => {
    const postMessage = vi.fn()
    vi.stubGlobal('navigator', {
      serviceWorker: {
        addEventListener: vi.fn(),
        controller: {
          postMessage,
        },
      },
    })
    Object.defineProperty(document, 'visibilityState', {
      configurable: true,
      value: 'visible',
    })

    initBrowserReleaseUpdates()
    document.dispatchEvent(new Event('visibilitychange'))
    window.dispatchEvent(new Event('focus'))
    window.dispatchEvent(new Event('online'))

    expect(postMessage).toHaveBeenCalledTimes(3)
    expect(postMessage).toHaveBeenNthCalledWith(1, {
      bldrSyncManifest: true,
    })
    expect(postMessage).toHaveBeenNthCalledWith(2, {
      bldrSyncManifest: true,
    })
    expect(postMessage).toHaveBeenNthCalledWith(3, {
      bldrSyncManifest: true,
    })
  })
})

describe('stale release document recovery', () => {
  const newEntrypoint = 'http://localhost/entrypoint/newer/entrypoint.mjs'

  function setImportMap(dir: string) {
    document.head.innerHTML = ''
    const script = document.createElement('script')
    script.type = 'importmap'
    script.textContent = JSON.stringify({
      imports: {
        '@aptre/bldr': `/entrypoint/${dir}/pkgs/@aptre/bldr/index.mjs`,
      },
    })
    document.head.append(script)
  }

  // stubBrowser installs a controlling registration and a location whose
  // reload is observable.
  function stubBrowser() {
    const unregister = vi.fn(async () => true)
    const serviceWorker = {
      getRegistration: vi.fn(async () => ({ unregister })),
    }
    const reload = vi.fn()
    vi.stubGlobal('navigator', { serviceWorker })
    vi.stubGlobal('location', { href: 'http://localhost/', reload })
    return { unregister, reload }
  }

  afterEach(() => {
    vi.unstubAllGlobals()
    sessionStorage.clear()
    document.head.innerHTML = ''
  })

  it('boots a document whose import map names its entrypoint', async () => {
    const { unregister, reload } = stubBrowser()
    setImportMap('newer')
    await expect(reloadStaleReleaseDocument(newEntrypoint)).resolves.toBe(false)
    expect(unregister).not.toHaveBeenCalled()
    expect(reload).not.toHaveBeenCalled()
  })

  it('reloads a document from another release once past its worker', async () => {
    const { unregister, reload } = stubBrowser()
    setImportMap('older')
    await expect(reloadStaleReleaseDocument(newEntrypoint)).resolves.toBe(true)
    expect(unregister).toHaveBeenCalledTimes(1)
    expect(reload).toHaveBeenCalledTimes(1)

    // The same stale document after the recovery reload boots instead of looping.
    await expect(reloadStaleReleaseDocument(newEntrypoint)).resolves.toBe(false)
    expect(reload).toHaveBeenCalledTimes(1)
  })
})

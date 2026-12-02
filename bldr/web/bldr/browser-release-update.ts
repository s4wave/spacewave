import { isEntrypointDocument } from './browser-release-state.js'

// BrowserReleaseSyncRequestMessage asks the SW to refresh the release manifest.
export interface BrowserReleaseSyncRequestMessage {
  bldrSyncManifest: true
}

// postBrowserReleaseSyncRequest asks the controlling ServiceWorker to sync.
export function postBrowserReleaseSyncRequest(): void {
  navigator.serviceWorker.controller?.postMessage({
    bldrSyncManifest: true,
  } satisfies BrowserReleaseSyncRequestMessage)
}

declare global {
  var __swGenerationId: string | undefined
}

// initBrowserReleaseUpdates refreshes the offline cache without interrupting active tabs.
export function initBrowserReleaseUpdates(): void {
  if (!('serviceWorker' in navigator)) {
    return
  }

  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') {
      postBrowserReleaseSyncRequest()
    }
  })
  window.addEventListener('focus', () => {
    postBrowserReleaseSyncRequest()
  })
  window.addEventListener('online', () => {
    postBrowserReleaseSyncRequest()
  })
}

// staleDocumentReloadKey records, per tab, the entrypoint that already reloaded
// a stale document once, so a document that stays stale cannot loop.
const staleDocumentReloadKey = 'bldr-stale-document-reload'

// reloadStaleReleaseDocument reloads a document built for another release
// than the running entrypoint. The document's import maps bind the shared
// packages, so under a stale document this entrypoint and its plugins link
// against another release's packages. A service worker that staged route
// documents through the HTTP cache can store the previous release's document
// in the next release's generation and serve it on every reload, and its
// successor cannot activate while it still serves this page's downloads. The
// page unregisters the controlling registration, so the reload skips it and
// revalidates the document from the network, and reloads once per tab and
// entrypoint. The reloaded document registers its release's service worker,
// which repairs the cached document when it next serves it. Returns true when
// it started a reload; the caller must not boot.
export async function reloadStaleReleaseDocument(
  entrypointURL: string,
): Promise<boolean> {
  const entrypoint = new URL(entrypointURL, location.href).pathname
  const importMaps = Array.from(
    document.querySelectorAll('script[type="importmap"]'),
    (script) => script.textContent ?? '',
  ).join('\n')
  if (isEntrypointDocument(entrypoint, importMaps)) {
    sessionStorage.removeItem(staleDocumentReloadKey)
    return false
  }
  if (sessionStorage.getItem(staleDocumentReloadKey) === entrypoint) {
    console.warn(
      'browser release: document still names another release than %s',
      entrypoint,
    )
    return false
  }
  sessionStorage.setItem(staleDocumentReloadKey, entrypoint)
  if ('serviceWorker' in navigator) {
    try {
      const registration = await navigator.serviceWorker.getRegistration()
      await registration?.unregister()
    } catch (err) {
      console.warn('browser release: service worker unregister failed', err)
    }
  }
  location.reload()
  return true
}

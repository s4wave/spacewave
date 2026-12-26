import React, { Suspense } from 'react'
import { createRoot, hydrateRoot, type Root } from 'react-dom/client'
import {
  BldrRoot,
  IBldrRootProps,
  WebViewErrorBoundary,
} from '@aptre/bldr-react'
import { isDesktop, WebDocument as BldrWebDocument } from '@aptre/bldr'
import type { WebDocumentOptions } from '@aptre/bldr'

import { initBootReportCollector } from '../boot/collector.js'
import {
  initBrowserReleaseUpdates,
  reloadStaleReleaseDocument,
} from '../bldr/browser-release-update.js'
import { markStartupBoundary } from '../bldr/startup-marks.js'
import { setAppPath } from './app-path.js'
import { FrontendStartup } from './FrontendStartup.js'
import {
  bindBrowserBootStatusToStartupMarks,
  writeBrowserBootStatus,
} from './boot-status.js'

declare global {
  var __swDeferBoot: boolean | undefined
  var __swBoot: ((hash: string) => void) | undefined
  var __swReady: Promise<void> | undefined
  var __swBootStatus:
    | {
        phase: string
        detail: string
        state: 'loading' | 'error'
        progress?: number
      }
    | undefined
  var __swPrerenderRoot: Root | undefined
  var __swPrerenderContainer: HTMLElement | undefined
  var __swReadyResolve: (() => void) | undefined
}

const webDocumentOpts: WebDocumentOptions = {}

// BLDR_BROWSER_ICE_SERVERS is injected from the trusted dist configuration.
declare const BLDR_BROWSER_ICE_SERVERS: RTCIceServer[] | undefined
if (
  typeof BLDR_BROWSER_ICE_SERVERS !== 'undefined' &&
  Array.isArray(BLDR_BROWSER_ICE_SERVERS)
) {
  webDocumentOpts.browserIceServers = BLDR_BROWSER_ICE_SERVERS
}

// BLDR_BROWSER_ICE_SERVERS_ENDPOINT is the optional trusted same-origin
// endpoint that returns short-lived ICE credentials. Injected from the trusted
// dist configuration and never from worker code.
declare const BLDR_BROWSER_ICE_SERVERS_ENDPOINT: string | undefined
if (
  typeof BLDR_BROWSER_ICE_SERVERS_ENDPOINT === 'string' &&
  BLDR_BROWSER_ICE_SERVERS_ENDPOINT
) {
  webDocumentOpts.browserIceServersEndpoint = BLDR_BROWSER_ICE_SERVERS_ENDPOINT
}

// Extract webDocumentId from URL query parameters (for Electron)
const urlParams = new URLSearchParams(window.location.search)
const webDocumentId = urlParams.get('webDocumentId')
if (webDocumentId) {
  webDocumentOpts.webDocumentId = webDocumentId
}

// BLDR_RUNTIME_JS is an injected variable with the path to the runtime.js.
declare const BLDR_RUNTIME_JS: string | undefined
if (typeof BLDR_RUNTIME_JS === 'string') {
  webDocumentOpts.runtimeWorkerPath = BLDR_RUNTIME_JS
}

// BLDR_SW_JS is an injected variable with the path to the sw.mjs.
declare const BLDR_SW_JS: string | undefined
// BLDR_SHW_JS is an injected variable with the path to the shw.mjs.
// This worker wraps plugin modules with Bldr runtime lifecycle params.
declare const BLDR_SHW_JS: string | undefined
if (typeof BLDR_SW_JS === 'string') {
  webDocumentOpts.serviceWorkerPath = BLDR_SW_JS
}

if (typeof BLDR_SHW_JS === 'string') {
  webDocumentOpts.sharedWorkerPath = BLDR_SHW_JS
}

// BLDR_OPFS_WORKER_JS is an injected variable with the path to the OPFS worker.
declare const BLDR_OPFS_WORKER_JS: string | undefined
if (typeof BLDR_OPFS_WORKER_JS === 'string') {
  webDocumentOpts.opfsWorkerPath = BLDR_OPFS_WORKER_JS
}

// BLDR_FORCE_DEDICATED_WORKERS is an injected variable that forces dedicated
// workers when true and allows SharedWorker mode when false.
declare const BLDR_FORCE_DEDICATED_WORKERS: boolean | undefined
if (typeof BLDR_FORCE_DEDICATED_WORKERS === 'boolean') {
  webDocumentOpts.forceDedicatedWorkers = BLDR_FORCE_DEDICATED_WORKERS
}

// BLDR_FORCE_MESSAGEPORT_WORKER_COMMS is injected for runtimes that need the
// conservative MessagePort worker transport.
declare const BLDR_FORCE_MESSAGEPORT_WORKER_COMMS: boolean | undefined
if (
  typeof BLDR_FORCE_MESSAGEPORT_WORKER_COMMS === 'boolean' &&
  BLDR_FORCE_MESSAGEPORT_WORKER_COMMS
) {
  webDocumentOpts.forceMessagePortWorkerComms = true
}

const bldrRootProps: IBldrRootProps = { webDocumentOpts }

if (!isDesktop) {
  // A document built for another release reloads before anything mounts. Its
  // reload replaces this page, so evaluation stops here.
  if (await reloadStaleReleaseDocument(import.meta.url)) {
    await new Promise<never>(() => {})
  }
  initBrowserReleaseUpdates()
}
bindBrowserBootStatusToStartupMarks()
markStartupBoundary('shell.entrypoint-loaded', { source: 'browser' })

// Install the BootReport collector exactly once per document at bootstrap.
// The entrypoint id maps the public route to the validator's entrypoint
// vocabulary, and webview.revealed is the declared usable boundary. The
// collector is observation only: it never reorders, retries, or gates
// startup or pairing work.
try {
  const pathSegment = window.location.pathname.split('/').filter(Boolean).at(0)
  const entrypointContractIds = [
    'canvas',
    'computers',
    'drive',
    'forge',
    'space',
  ] as const
  const entrypointId =
    entrypointContractIds.find((id) => id === pathSegment) ?? 'space'
  initBootReportCollector({ entrypointId, usableMark: 'webview.revealed' })
} catch (cause) {
  console.warn('bootreport: collector install failed', cause)
}

type StartupModule = {
  default: React.LazyExoticComponent<React.ComponentType>
}

function setBrowserBootStatus(
  phase: string,
  detail: string,
  state: 'loading' | 'error' = 'loading',
  progress?: number,
) {
  writeBrowserBootStatus({ phase, detail, state, progress })
}

const INITIAL_LOADING_CSS = `
.sw-initial-shell{display:flex;align-items:center;justify-content:center;min-height:100%;width:100%;background:#0a0a0a;color:#fafafa;font-family:ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
.sw-initial-card{display:flex;flex-direction:column;align-items:center;gap:1rem;text-align:center}
.sw-initial-logo{display:flex;height:5rem;width:5rem;align-items:center;justify-content:center;border-radius:1rem;background:color-mix(in srgb,#4f8cff 10%,transparent);box-shadow:0 0 42px color-mix(in srgb,#4f8cff 22%,transparent)}
.sw-initial-logo-mark{display:flex;height:2.75rem;width:2.75rem;align-items:center;justify-content:center;border-radius:0.75rem;background:#4f8cff;color:#fff;font-weight:700;letter-spacing:-0.04em}
.sw-initial-title{margin:0;font-size:1.5rem;font-weight:600;letter-spacing:-0.01em;line-height:1.2}
.sw-initial-spinner{height:0.875rem;width:0.875rem;border-radius:9999px;border:2px solid color-mix(in srgb,#4f8cff 25%,transparent);border-top-color:#4f8cff;animation:sw-initial-spin 0.7s linear infinite}
@keyframes sw-initial-spin{to{transform:rotate(360deg)}}
@media (prefers-reduced-motion:reduce){.sw-initial-spinner{animation:none}}
`.trim()

function InitialLoadingFrame() {
  return (
    <div
      className="sw-initial-shell"
      role="status"
      aria-label="Loading Spacewave"
    >
      <style>{INITIAL_LOADING_CSS}</style>
      <div className="sw-initial-card">
        <div className="sw-initial-logo" aria-hidden="true">
          <div className="sw-initial-logo-mark">S</div>
        </div>
        <h1 className="sw-initial-title">Spacewave</h1>
        <div className="sw-initial-spinner" aria-hidden="true" />
      </div>
    </div>
  )
}

// BLDR_STARTUP_JS is build-injected per bundle with the startup component
// module specifier, so it is not known at author time.
declare const BLDR_STARTUP_JS: string | undefined
if (globalThis.__bldrFrontendStartup || typeof BLDR_STARTUP_JS === 'string') {
  const StartupComponent = React.lazy(
    async () => (await import(BLDR_STARTUP_JS!)) as StartupModule,
  )
  const BldrWebStartupContainer: React.FC = () => (
    <WebViewErrorBoundary>
      <Suspense fallback={<InitialLoadingFrame />}>
        {globalThis.__bldrFrontendStartup ? (
          <FrontendStartup fallback={<InitialLoadingFrame />} />
        ) : (
          <StartupComponent />
        )}
      </Suspense>
    </WebViewErrorBoundary>
  )

  bldrRootProps.disableRootWebView = true
  bldrRootProps.children = <BldrWebStartupContainer />
}

function resolveBootReady(label: string) {
  // Publish readiness once and release the document's waiting bootstrap.
  markStartupBoundary(label, { source: 'browser' })
  const resolve = globalThis.__swReadyResolve
  if (!resolve) {
    return
  }
  globalThis.__swReadyResolve = undefined
  resolve()
}

function resolveImmediateBootReady() {
  globalThis.__swDeferBoot = undefined
  setBrowserBootStatus('ready', 'Application ready.')
  resolveBootReady('shell.immediate-boot-ready')
  globalThis.__swReady = undefined
}

function waitForWebRuntime(webDocument: BldrWebDocument): Promise<boolean> {
  markStartupBoundary('runtime.wait-start', { source: 'browser' })
  setBrowserBootStatus('runtime', 'Connecting runtime...')
  return webDocument
    .waitConn()
    .then(() => {
      markStartupBoundary('runtime.wait-ready', { source: 'browser' })
      setBrowserBootStatus('ready', 'Application ready.')
      resolveBootReady('shell.deferred-boot-ready')
      return true
    })
    .catch((err: unknown) => {
      const detail = err instanceof Error ? err.message : String(err)
      setBrowserBootStatus('runtime-error', detail, 'error')
      console.error('entrypoint: failed to connect runtime', err)
      return false
    })
}

// initialize react and Bldr
const container = document.getElementById('bldr-root')
const deferBoot =
  !!container?.hasAttribute('data-prerendered') && !!globalThis.__swDeferBoot
markStartupBoundary('shell.container-resolved', {
  source: 'browser',
  deferred: deferBoot,
  prerendered: !!container?.hasAttribute('data-prerendered'),
})

if (container && deferBoot) {
  const webDocument = new BldrWebDocument(webDocumentOpts)
  let root: Root | null = null
  let runtimeReady = false
  let pendingBoot = false
  let bootedRootRendered = false
  const renderBootedRoot = () => {
    // Admit one render for the latest deferred navigation.
    if (bootedRootRendered) {
      return
    }
    bootedRootRendered = true
    pendingBoot = false
    container.removeAttribute('data-prerendered')

    // Reuse the prerendered root when it belongs to this container.
    if (
      globalThis.__swPrerenderRoot &&
      globalThis.__swPrerenderContainer === container
    ) {
      globalThis.__swPrerenderRoot.render(
        <BldrRoot {...bldrRootProps} webDocument={webDocument} />,
      )
      globalThis.__swPrerenderRoot = undefined
      globalThis.__swPrerenderContainer = undefined
      return
    }

    // Release a prerendered root that belongs to a different container.
    globalThis.__swPrerenderRoot?.unmount()
    globalThis.__swPrerenderRoot = undefined
    globalThis.__swPrerenderContainer = undefined

    // Mount the document's runtime root after the connection becomes ready.
    if (!root) {
      root = createRoot(container)
    }
    root.render(<BldrRoot {...bldrRootProps} webDocument={webDocument} />)
  }

  const runtimeReadyPromise = waitForWebRuntime(webDocument).then((ready) => {
    runtimeReady = ready
    if (runtimeReady && pendingBoot) {
      renderBootedRoot()
    }
  })

  globalThis.__swBoot = (hash: string) => {
    // Remember the requested route until the runtime can render it.
    markStartupBoundary('shell.boot-requested', { source: 'browser' })
    setBrowserBootStatus('app', 'Opening application...')
    setAppPath(hash)
    pendingBoot = true
    if (runtimeReady) {
      renderBootedRoot()
      return
    }
    void runtimeReadyPromise
  }
} else if (container?.hasAttribute('data-prerendered')) {
  container.removeAttribute('data-prerendered')
  hydrateRoot(container, <BldrRoot {...bldrRootProps} />)
  resolveImmediateBootReady()
} else {
  const root = createRoot(container!)
  root.render(<BldrRoot {...bldrRootProps} />)
  resolveImmediateBootReady()
}

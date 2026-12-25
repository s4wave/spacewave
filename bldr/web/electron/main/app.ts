import os from 'os'
import path from 'path'
import http, {
  type IncomingMessage,
  type Server,
  type ServerResponse,
} from 'http'
import electron, {
  dialog,
  ipcMain,
  nativeTheme,
  session,
  shell,
} from 'electron'
import {
  Client as SRPCClient,
  OpenStreamCtr,
  StreamConn,
  buildRpcStreamOpenStream,
} from 'starpc'
import type { Message } from '@aptre/protobuf-es-lite'

import { DesktopControlServiceClient } from '../../../desktop/control/control_srpc.pb.js'
import {
  ApplyUpdateRequest,
  ApplyUpdateResponse,
  UpdateTarget,
} from '../../../desktop/update/update.pb.js'
import { connectUnixResourceClient } from '../../../sdk/resource/unix-client.js'
import { WebRuntime } from '../../bldr/web-runtime.js'
import { ServiceWorkerFetchTracker } from '../../bldr/service-worker-fetch-tracker.js'
import {
  CreateWebDocumentRequest,
  CreateWebDocumentResponse,
  RemoveWebDocumentRequest,
  RemoveWebDocumentResponse,
  WebRuntimeClientInit,
} from '../../runtime/runtime.pb.js'
import { WebRuntimeHostClient } from '../../runtime/runtime_srpc.pb.js'
import { WebDocumentHostClient } from '../../document/document_srpc.pb.js'
import type {
  DesktopRuntimeState,
  OpenOrFocusMainWindowRequest,
} from '../desktop-runtime/desktop-runtime.pb.js'
import { ServiceWorkerHostClient } from '../../runtime/sw/sw_srpc.pb.js'
import { proxyFetch } from '../../fetch/fetch.js'
import {
  buildPipeName,
  connectToPipe,
} from '@go/github.com/aperturerobotics/util/pipesock/pipesock.js'
import {
  DesktopPresencePolicy,
  ExternalLinks,
  type ElectronInit,
} from '../../plugin/electron/electron.pb.js'

import { APP_SCHEME, appRequestHandler } from './protocol.js'
import { messagePortMainToMessagePort } from './ipc.js'
import {
  buildDesktopCLIInstallDetector,
  buildDesktopCLIInstallProbe,
  buildManagedCLIReleaseResolver,
  readManagedCLIReleaseBinary,
} from './desktop-cli-install-node.js'
import { DesktopRuntimeResource } from './desktop-runtime.js'
import {
  buildDesktopTrayEntriesFromRuntimeState,
  desktopRuntimeCLISettingsRoute,
  iconStateForRuntimeHealth,
} from './desktop-tray-runtime-projection.js'
import { DesktopTrayController } from './desktop-tray.js'
import { buildApplicationMenuTemplate } from './app-menu.js'
import {
  installedAppVersion,
  startAppBundleUpdate,
  startLauncherUpdate,
} from './app-update.js'

// isMac reports whether the app runs on macOS.
export const isMac = os.platform() === 'darwin'

// isWindows reports whether the app runs on Windows.
const isWindows = os.platform() === 'win32'

// isLinux reports whether the app runs on Linux.
const isLinux = os.platform() === 'linux'
// BLDR_DEBUG is set if this is a debug build.
declare const BLDR_DEBUG: boolean | undefined

// isDebug reports whether this is a debug build.
export const isDebug = BLDR_DEBUG ?? false
const proxyFetchHeaderTimeoutMs = 30_000
const logRendererEvents =
  isDebug && process.env.BLDR_ELECTRON_LOG_RENDERER === '1'
const e2eControlPortEnv = 'BLDR_ELECTRON_E2E_CONTROL_PORT'
const desktopDaemonSocketEnv = 'SPACEWAVE_DESKTOP_DAEMON_SOCKET_PATH'
const runtimeDownloadPathPattern =
  /^\/p\/[^/]+\/(?:export|export-batch|fs)(?:\/|$)/
// externalLinkSchemes are the URL schemes a link may open outside the app: web
// pages, email and phone calls.
const externalLinkSchemes: ReadonlySet<string> = new Set([
  'http:',
  'https:',
  'mailto:',
  'tel:',
])
// windowTitleOverride uses BLDR_ELECTRON_WINDOW_TITLE to override the OS
// window title for this instance so external tooling driving multiple
// concurrent app windows can tell them apart. The override also pins the title
// against renderer document.title updates.
const windowTitleOverride = process.env.BLDR_ELECTRON_WINDOW_TITLE || ''
// windowSizeOverride uses BLDR_ELECTRON_WINDOW_SIZE ("1600x1000") to override
// the initial window size, e.g. for QA tooling that needs app width left over
// after docked devtools.
const windowSizeOverride = (() => {
  const match = /^(\d{3,5})x(\d{3,5})$/.exec(
    process.env.BLDR_ELECTRON_WINDOW_SIZE || '',
  )
  return match
    ? { width: Number(match[1]), height: Number(match[2]) }
    : undefined
})()

// BldrElectronApp manages the main process for an Electron app.
export class BldrElectronApp {
  // app contains the reference to the bldr electron app.
  public readonly app: Electron.App
  // webRuntime is the web runtime instance.
  public readonly webRuntime: WebRuntime
  // webRuntimeHostOpenStreamCtr contains the OpenStreamFn for the WebRuntimeHost.
  // WebRuntimeHost is the Go runtime that is managing the Bldr Electron
  // instance.
  public readonly webRuntimeHostOpenStreamCtr: OpenStreamCtr
  // webRuntimeHostClient contacts the Go WebRuntimeHost via the runtime socket.
  public readonly webRuntimeHostClient: SRPCClient
  // webRuntimeHostServiceClient is the RPC wrapper for webRuntimeHostClient.
  public readonly webRuntimeHostServiceClient: WebRuntimeHostClient
  // serviceWorkerHostClient contacts the ServiceWorkerHost via the webRuntime.
  public readonly serviceWorkerHostClient: SRPCClient
  // serviceWorkerHostServiceClient is the ServiceWorkerHost RPC wrapper for
  // serviceWorkerHostClient.
  public readonly serviceWorkerHostServiceClient: ServiceWorkerHostClient
  // electronInit contains initialization config from the Go runtime.
  private readonly electronInit: ElectronInit
  // desktopRuntimeResource exposes Electron main desktop-shell lifecycle.
  public readonly desktopRuntimeResource: DesktopRuntimeResource
  // desktopTrayController owns the process-lifetime native status icon.
  private desktopTrayController?: DesktopTrayController
  // e2eControlServer exposes test-only desktop runtime controls on loopback.
  private e2eControlServer?: Server

  // browserWindows contains the list of created browser windows.
  private browserWindows: Record<string, electron.BrowserWindow> = {}
  // installedApp is the app bundle whose launch last opened this desktop.
  private installedApp = ''
  private routeWindowCounter = 0
  // fetchTracker aborts proxied fetches when their owning WebDocument closes.
  private readonly fetchTracker = new ServiceWorkerFetchTracker()

  // distPath is the path to the electron app dist files.
  public get distPath() {
    return this.app.getAppPath()
  }

  constructor(
    app: Electron.App,
    webRuntimeID: string,
    electronInit: ElectronInit,
  ) {
    this.app = app
    this.electronInit = electronInit

    // openStreamCtr will contain the runtime open stream func.
    this.webRuntimeHostOpenStreamCtr = new OpenStreamCtr(undefined)
    this.webRuntimeHostClient = new SRPCClient(
      this.webRuntimeHostOpenStreamCtr.openStreamFunc,
    )
    this.webRuntimeHostServiceClient = new WebRuntimeHostClient(
      this.webRuntimeHostClient,
    )

    this.webRuntime = new WebRuntime(
      webRuntimeID,
      this.webRuntimeHostOpenStreamCtr.openStreamFunc,
      this.createWebDocument.bind(this),
      this.removeWebDocument.bind(this),
    )

    // swHostClient contacts the ServiceWorkerHost via the webRuntime.
    this.serviceWorkerHostClient = new SRPCClient(() =>
      this.webRuntime.openServiceWorkerHostStream(webRuntimeID),
    )

    // swHost is the RPC client for the ServiceWorkerHost.
    this.serviceWorkerHostServiceClient = new ServiceWorkerHostClient(
      this.serviceWorkerHostClient,
    )

    const cliInstallProbe = buildDesktopCLIInstallProbe()
    const cliReleaseResolver = buildManagedCLIReleaseResolver(
      this.electronInit.managedCliRelease,
    )
    this.desktopRuntimeResource = new DesktopRuntimeResource({
      openOrFocusMainWindow: this.openOrFocusMainWindow.bind(this),
      quitDesktopRuntime: this.quitDesktopRuntime.bind(this),
      desktopCLIInstall: {
        detectCLIInstallState: buildDesktopCLIInstallDetector(
          cliReleaseResolver,
          cliInstallProbe,
        ),
        openCLISettings: () =>
          this.openOrFocusMainWindow({
            route:
              desktopRuntimeCLISettingsRoute(
                this.desktopRuntimeResource.getState(),
              ) || '/',
          }),
        readReleaseBinary: readManagedCLIReleaseBinary(cliReleaseResolver),
        probe: cliInstallProbe,
      },
    })
    this.webRuntime.registerServerExtension(
      this.desktopRuntimeResource.resourceServer,
    )
    void this.desktopRuntimeResource.desktopCLIInstallResource.recheck()
  }

  // init initializes the app.
  public init() {
    const app = this.app
    const init = this.electronInit

    app.on('ready', this.onAppReady.bind(this))

    if (init.appName) {
      app.setName(init.appName)
    }

    if (init.appId) {
      if (isWindows) {
        app.setAppUserModelId(init.appId)
      } else if (
        isLinux &&
        typeof (app as { setDesktopName?: (name: string) => void }).setDesktopName === 'function'
      ) {
        ;(app as { setDesktopName: (name: string) => void }).setDesktopName(
          init.appId,
        )
      }
    }

    if (init.themeSource) {
      nativeTheme.themeSource = init.themeSource as 'dark' | 'light' | 'system'
    }

    if (app.requestSingleInstanceLock && !app.requestSingleInstanceLock()) {
      app.quit()
      return
    }

    app.on('second-instance', () => {
      void this.desktopRuntimeResource.OpenOrFocusMainWindow({})
    })
    app.on('activate', () => {
      void this.desktopRuntimeResource.OpenOrFocusMainWindow({})
    })
    app.on('before-quit', () => {
      this.desktopTrayController?.dispose()
      this.desktopRuntimeResource.setQuitting(true)
    })
    app.on('window-all-closed', this.onWindowAllClosed.bind(this))
  }

  // serviceWorkerFetch sends a request as if sent from the ServiceWorker.
  public serviceWorkerFetch(
    req: GlobalRequest,
    clientId?: string,
  ): Promise<GlobalResponse> {
    if (!clientId) {
      return proxyFetch(
        this.serviceWorkerHostServiceClient,
        req,
        'electron-main',
        {
          headerTimeoutMs: proxyFetchHeaderTimeoutMs,
        },
      )
    }

    const trackedFetch = this.fetchTracker.trackFetch(clientId)
    return proxyFetch(this.serviceWorkerHostServiceClient, req, clientId, {
      abortSignal: trackedFetch.abortController.signal,
      headerTimeoutMs: proxyFetchHeaderTimeoutMs,
      onComplete: trackedFetch.release,
    }).catch((err) => {
      trackedFetch.release()
      throw err
    })
  }

  // onAppReady handles when the app becomes ready.
  private onAppReady() {
    // Menu roles keep native click behavior, but renderer keydown handling owns
    // every in-app shortcut. Registering Electron accelerators here would let
    // the main process steal configurable keybindings before KeyDispatcher sees
    // them.
    electron.Menu.setApplicationMenu(
      electron.Menu.buildFromTemplate(
        buildApplicationMenuTemplate({
          appName: this.app.getName(),
          isDebug,
          isMac,
          quitDesktopRuntime: () => {
            void this.desktopRuntimeResource.QuitDesktopRuntime({})
          },
        }),
      ),
    )

    // init the app protocol for fetching index.html and .js.map files
    electron.protocol.handle(APP_SCHEME, (req) =>
      appRequestHandler(this.serviceWorkerFetch.bind(this), req),
    )

    // setup the IPC socket to the WebRuntimeHost
    this.setupWebRuntimeHostSocket()
    // setup the web runtime client port
    this.setupWebRuntimeClientPort()
    // Set up the native filesystem picker ipc.
    this.setupNativeDirectoryPicker()
    // setup native downloads before renderer windows can navigate to export URLs
    this.setupDesktopDownloads()
    // Set up the renderer desktop runtime lifecycle ipc.
    this.setupDesktopRuntimeIpc()
    // setup installed-app replacement under this Electron process's custody
    this.setupAppUpdateIpc()
    // Set up the test-only control surface for windowless Electron e2e
    // assertions.
    this.setupE2EControlServer()

    if (this.hasTrayBackgroundPresence()) {
      this.desktopTrayController = new DesktopTrayController({
        init: this.electronInit,
        resource: this.desktopRuntimeResource,
      })
      this.desktopTrayController.init()
    }

    // create the first window
    this.createWebDocument({ id: 'electron-init' })
  }

  private onWindowAllClosed() {
    if (this.hasTrayBackgroundPresence()) {
      return
    }
    this.app.quit()
  }

  private setupNativeDirectoryPicker() {
    ipcMain.handle('BLDR_ELECTRON_OPEN_DIRECTORY', async () => {
      const result = await dialog.showOpenDialog({
        properties: ['openDirectory', 'showHiddenFiles'],
      })
      if (result.canceled || result.filePaths.length === 0) {
        return null
      }
      return result.filePaths[0] ?? null
    })
  }

  private setupDesktopRuntimeIpc() {
    ipcMain.handle('BLDR_ELECTRON_QUIT_DESKTOP_RUNTIME', async () => {
      await this.desktopRuntimeResource.QuitDesktopRuntime({})
    })
  }

  /** setupAppUpdateIpc obtains the verified artifact through Electron's own host route. */
  private setupAppUpdateIpc() {
    // An empty version means the installed app is unknown.
    ipcMain.handle('BLDR_ELECTRON_INSTALLED_APP_VERSION', async () => {
      if (!(isMac || isWindows) || !this.installedApp) {
        return ''
      }
      return installedAppVersion(this.installedApp)
    })
    ipcMain.handle(
      'BLDR_ELECTRON_APPLY_APP_UPDATE',
      async (event, webViewId: string) => {
        if (!isMac && !isWindows && !isLinux) {
          throw new Error(
            'installed app updates are only supported on macOS, Windows, and Linux',
          )
        }
        const documentId = Object.entries(this.browserWindows).find(
          ([, win]) => win.webContents === event.sender,
        )?.[0]
        if (!documentId || !webViewId) {
          throw new Error('app update requires an active desktop view')
        }

        // Request the app target through the same daemon plugin route as its watch.
        const documentHost = new WebDocumentHostClient(
          new SRPCClient(() =>
            this.webRuntime.openWebDocumentHostStream(documentId),
          ),
        )
        const launcher = new SRPCClient(
          buildRpcStreamOpenStream(
            webViewId,
            documentHost.WebViewRpc.bind(documentHost),
          ),
        )
        const reply = await launcher.request(
          'plugin/spacewave-launcher/spacewave.launcher.Launcher',
          'ApplyUpdate',
          ApplyUpdateRequest.toBinary({ target: UpdateTarget.APP }),
        )
        const update = ApplyUpdateResponse.fromBinary(reply)
        if (isWindows || isLinux) {
          await startLauncherUpdate(
            update.stagedPath ?? '',
            this.installedApp,
            process.pid,
          )
        } else {
          await startAppBundleUpdate(
            update.stagedPath ?? '',
            this.installedApp,
            this.app.getPath('userData'),
            process.pid,
          )
        }
        this.app.quit()
      },
    )
  }

  private setupDesktopDownloads() {
    session.defaultSession.on('will-download', (_event, item) => {
      item.setSaveDialogOptions({
        title: 'Save Download',
        defaultPath: item.getFilename(),
        buttonLabel: 'Save',
      })
    })
  }

  private setupE2EControlServer() {
    const portRaw = process.env[e2eControlPortEnv]?.trim()
    if (!portRaw || this.e2eControlServer) {
      return
    }
    const port = Number(portRaw)
    if (!Number.isInteger(port) || port < 1 || port > 65535) {
      console.error(`${e2eControlPortEnv} must be a TCP port, got ${portRaw}`)
      return
    }

    this.e2eControlServer = http.createServer((req, res) => {
      void this.handleE2EControlRequest(req, res)
    })
    this.e2eControlServer.on('error', (err) => {
      console.error('electron e2e control server failed', err)
    })
    this.e2eControlServer.listen(port, '127.0.0.1')
    this.e2eControlServer.unref()
  }

  private async handleE2EControlRequest(
    req: IncomingMessage,
    res: ServerResponse,
  ) {
    try {
      const url = new URL(req.url ?? '/', 'http://127.0.0.1')
      if (req.method === 'GET' && url.pathname === '/desktop-state') {
        sendE2EJSON(res, 200, this.desktopRuntimeResource.getState())
        return
      }
      if (req.method === 'POST' && url.pathname === '/desktop-state') {
        const state = await readE2EJSON<DesktopRuntimeState>(req)
        await this.desktopRuntimeResource.SetDesktopState({ state })
        this.desktopRuntimeResource.desktopTrayResource.replaceStateForE2E({
          entries: buildDesktopTrayEntriesFromRuntimeState(state),
          iconState: iconStateForRuntimeHealth(state.health),
          statusText: state.statusText || 'Running',
        })
        sendE2EJSON(res, 200, { ok: true })
        return
      }
      if (req.method === 'DELETE' && url.pathname === '/desktop-state') {
        this.desktopRuntimeResource.resetProjectedDesktopStateForE2E()
        this.desktopRuntimeResource.desktopTrayResource.replaceStateForE2E(
          undefined,
        )
        sendE2EJSON(res, 200, { ok: true })
        return
      }
      if (req.method === 'GET' && url.pathname === '/tray-state') {
        sendE2EJSON(
          res,
          200,
          this.desktopRuntimeResource.desktopTrayResource.getState(),
        )
        return
      }
      // The renderer key dispatcher handles command keybindings, so no
      // main-process shortcut registry may claim the leader or the palette key.
      // This route reports what globalShortcut currently holds, since a key
      // injected through the debugging protocol reaches the renderer whether or
      // not a native shortcut would have stolen it first.
      if (req.method === 'GET' && url.pathname === '/globalshortcut-state') {
        sendE2EJSON(res, 200, {
          leaderRegistered:
            electron.globalShortcut.isRegistered('Control+Space'),
          paletteRegistered:
            electron.globalShortcut.isRegistered('CommandOrControl+K'),
        })
        return
      }
      if (req.method === 'POST' && url.pathname === '/open-or-focus') {
        await this.desktopRuntimeResource.OpenOrFocusMainWindow({
          route: url.searchParams.get('route') || undefined,
        })
        sendE2EJSON(res, 200, { ok: true })
        return
      }
      if (req.method === 'POST' && url.pathname === '/activate') {
        this.app.emit('activate')
        sendE2EJSON(res, 200, { ok: true })
        return
      }
      if (req.method === 'POST' && url.pathname === '/quit') {
        await this.desktopRuntimeResource.QuitDesktopRuntime({})
        sendE2EJSON(res, 200, { ok: true })
        return
      }
      sendE2EJSON(res, 404, { error: 'not found' })
    } catch (err) {
      console.error('electron e2e control request failed', err)
      sendE2EError(res, 500)
    }
  }

  private setupWebRuntimeClientPort() {
    ipcMain.on('BLDR_ELECTRON_CLIENT_OPEN', async (event, init: Uint8Array) => {
      const initMsg = WebRuntimeClientInit.fromBinary(init)
      const clientPort = event.ports[0]
      this.webRuntime.handleClient(
        initMsg,
        messagePortMainToMessagePort(clientPort),
      )
    })
  }

  // setupWebRuntimeHostSocket sets up the socket to the WebRuntimeHost.
  private setupWebRuntimeHostSocket() {
    // workdir is the directory where the app looks for the socket.
    const runtimeUuid = this.webRuntime.webRuntimeId
    let workdir = this.distPath
    if (path.extname(workdir) === '.asar') {
      workdir = path.dirname(workdir)
    }

    const pipeRoot = process.env.BLDR_PIPE_ROOT || workdir

    // Build the IPC path using the pipesock utility
    const ipcPath = buildPipeName(pipeRoot, runtimeUuid)

    // socketConn reads and writes to the socket.
    const socketConn = new StreamConn(this.webRuntime.getWebRuntimeServer(), {
      direction: 'inbound',
    })

    // Connect to the pipe and set up bidirectional communication
    const sock = connectToPipe(ipcPath, socketConn, () => {
      this.webRuntimeHostOpenStreamCtr.set(socketConn.buildOpenStreamFunc())
    })

    // Handle socket end (process exit)
    sock.on('end', () => {
      // Assume the app is exiting.
      process.exit(0)
    })

    // Handle socket errors (process exit with error)
    sock.on('error', (err) => {
      console.error(err)
      // Exit on a socket error as well.
      process.exit(1)
    })
  }

  // createWindow creates a new browser window.
  // hash is an optional URL hash to navigate to after loading (without the # prefix).
  private createWindow(webDocumentId?: string, hash?: string) {
    const init = this.electronInit
    const preload = path.join(this.distPath, 'preload.mjs')
    const nwindow = new electron.BrowserWindow({
      // Only show the OS window frame on MacOS.
      frame: isMac,
      titleBarStyle: isMac ? 'hidden' : undefined,

      title:
        windowTitleOverride || init.windowTitle || init.appName || undefined,
      height: windowSizeOverride?.height || init.windowHeight || 680,
      width: windowSizeOverride?.width || init.windowWidth || 900,
      show: false,

      webPreferences: {
        sandbox: true,
        nodeIntegration: false,
        contextIsolation: true,
        preload,

        // Background throttling is enabled because timeout-based lifecycle
        // issues are fixed. WebDocument uses visibility-aware reconnect with
        // exponential backoff. However, backgroundThrottling could be set to
        // false to prevent background throttling altogether.
        backgroundThrottling: true,
      },
    })

    if (windowTitleOverride) {
      // Without preventDefault the renderer's document.title replaces the
      // override as soon as the page loads.
      nwindow.on('page-title-updated', (event) => {
        event.preventDefault()
      })
    }

    if (isDebug && init.devTools) {
      nwindow.webContents.openDevTools()
    }
    if (logRendererEvents) {
      const label = webDocumentId ?? 'main'
      nwindow.webContents.on('console-message', (event) => {
        const { level, message, sourceId, lineNumber } = event
        console.log(
          `[renderer:${label}:console:${level}] ${message} (${sourceId}:${lineNumber})`,
        )
      })
      nwindow.webContents.on('did-navigate-in-page', (_event, url) => {
        console.log(`[renderer:${label}:navigate-in-page] ${url}`)
      })
    }
    nwindow.webContents.once('did-finish-load', () => {
      if (!nwindow.isDestroyed()) {
        nwindow.show()
      }
    })

    // Build the URL with an optional hash.
    nwindow.loadURL(this.buildWindowUrl(webDocumentId, hash))
    if (webDocumentId) {
      this.attachWebDocumentWindowLifecycle(webDocumentId, nwindow)
    }

    // guardNavigation decides where the window may go. It cancels the event
    // unless the page stays in the app.
    const guardNavigation = (
      event: { preventDefault: () => void },
      targetUrl: string,
    ) => {
      // A same-URL navigation is a page reload and must proceed. The page
      // closes its runtime client in beforeunload before this event fires, so
      // cancelling a reload here leaves a live page with no connection.
      if (targetUrl === nwindow.webContents.getURL()) {
        return
      }

      if (this.isRuntimeDownloadUrl(targetUrl)) {
        event.preventDefault()
        nwindow.webContents.downloadURL(targetUrl)
        return
      }
      if (!this.isInternalUrl(targetUrl)) {
        event.preventDefault()
        this.openExternalLink(targetUrl)
        return
      }

      // SPA guard: the app only works at /index.html with hash routing.
      // If something tries to navigate to e.g. app://index.html/feed.xml,
      // block it and redirect back to the correct base URL.
      try {
        const parsed = new URL(targetUrl)
        if (parsed.pathname !== '/index.html') {
          event.preventDefault()
          nwindow.loadURL(this.buildWindowUrl(webDocumentId))
        }
      } catch {
        // Block navigation to an invalid URL.
        event.preventDefault()
      }
    }

    // Handle navigation to external URLs (clicked links)
    nwindow.webContents.on('will-navigate', guardNavigation)

    // A server can redirect a navigation that will-navigate allowed. Electron
    // also reports the redirects of embedded frames here. Those stay in their
    // frame, so they proceed.
    nwindow.webContents.on('will-redirect', (event) => {
      if (event.isMainFrame) {
        guardNavigation(event, event.url)
      }
    })

    // Handle window.open() calls: only allow the same origin with a different
    // hash.
    nwindow.webContents.setWindowOpenHandler(({ url: targetUrl }) => {
      if (this.isRuntimeDownloadUrl(targetUrl)) {
        nwindow.webContents.downloadURL(targetUrl)
        return { action: 'deny' }
      }
      // Handle external URLs
      if (!this.isInternalUrl(targetUrl)) {
        this.openExternalLink(targetUrl)
        return { action: 'deny' }
      }

      try {
        const parsed = new URL(targetUrl)

        // Extract the hash (remove the leading #).
        const hash = parsed.hash ? parsed.hash.slice(1) : ''

        // Create a popout window with the preserved hash.
        const popoutDocId = `popout-${Date.now()}`
        const popoutWindow = this.createWindow(popoutDocId, hash)
        this.browserWindows[popoutDocId] = popoutWindow
      } catch {
        // Deny the request for an invalid URL.
      }

      // Deny the default behavior because the app handles window.open() calls.
      return { action: 'deny' }
    })

    return nwindow
  }

  // attachWebDocumentWindowLifecycle invalidates runtime clients for window teardown and reload.
  private attachWebDocumentWindowLifecycle(
    webDocumentId: string,
    nwindow: electron.BrowserWindow,
  ) {
    const state = { invalidated: false }
    const invalidate = (reason: string) => {
      if (state.invalidated) {
        return
      }
      state.invalidated = true
      const err = new Error(reason)
      this.abortWebDocumentFetches(webDocumentId, reason)
      this.webRuntime.invalidateClient(webDocumentId, err)
    }

    // Invalidate only when a main-frame navigation commits and replaces the
    // document. A started navigation can still be cancelled: will-navigate
    // turns export links into downloads and blocks external URLs, and
    // did-start-navigation fires before it. Invalidating at start would leave
    // the surviving page without a runtime client. The first commit is the
    // window's initial load, which has no earlier document to invalidate.
    let documentCommitted = false
    nwindow.webContents.on('did-navigate', (_event, url) => {
      if (!documentCommitted) {
        documentCommitted = true
        return
      }
      invalidate(`navigation committed: ${url}`)
    })
    nwindow.webContents.on('render-process-gone', (_event, details) => {
      invalidate(`renderer gone: ${details.reason}`)
    })
    nwindow.on('closed', () => {
      invalidate(`window closed: ${webDocumentId}`)
      if (this.browserWindows[webDocumentId] === nwindow) {
        delete this.browserWindows[webDocumentId]
      }
      if (webDocumentId === 'electron-init') {
        this.desktopRuntimeResource.setMainWindowOpen(false)
      }
    })
  }

  // abortWebDocumentFetches aborts in-flight proxied fetches for a WebDocument.
  private abortWebDocumentFetches(webDocumentId?: string, reason?: string) {
    if (!webDocumentId) {
      return
    }
    this.fetchTracker.abortClient(
      webDocumentId,
      new Error(reason ?? `web document closed: ${webDocumentId}`),
    )
  }

  private async openOrFocusMainWindow(request?: OpenOrFocusMainWindowRequest) {
    if (request?.installedApp) {
      this.installedApp = request.installedApp
    }
    const routeHash = this.normalizeRouteHash(request?.route)
    if (routeHash) {
      await this.createRouteWindow(routeHash)
      return
    }

    const nwindow = this.browserWindows['electron-init']
    if (!nwindow || nwindow.isDestroyed()) {
      await this.createWebDocument({ id: 'electron-init' })
      return
    }

    if (nwindow.isMinimized()) {
      nwindow.restore()
    }
    nwindow.show()
    nwindow.focus()
  }

  /** quitDesktopRuntime closes the shell after the daemon's Quit decision, even if its reply is lost. */
  private async quitDesktopRuntime(): Promise<void> {
    try {
      // Ask the daemon to decide stop or busy before this shell begins exiting.
      const daemonSocket = process.env[desktopDaemonSocketEnv]
      if (daemonSocket) {
        let otherWork: string[] = []

        // Release the requesting connection before Electron begins its exit.
        {
          using connection = await connectUnixResourceClient(
            `unix://${daemonSocket}`,
            new AbortController().signal,
          )
          const result = await new DesktopControlServiceClient(
            connection.rpc,
          ).QuitDesktop({})
          otherWork = result.otherWork ?? []
        }

        // Explain any retained work while the desktop can still show a dialog.
        if (otherWork.length) {
          await dialog.showMessageBox({
            type: 'info',
            title: 'Spacewave daemon is in use',
            message: 'The desktop will close. Other work is still running.',
            detail: `Still using it: ${new Intl.ListFormat('en', { type: 'conjunction' }).format(otherWork)}.`,
            buttons: ['Quit desktop'],
          })
        }
      }
    } catch (error) {
      console.error('desktop Quit could not confirm daemon demand', error)
    } finally {
      // Shell exit releases the owner's desktop service demand even if the reply was lost.
      this.app.quit()
    }
  }

  private hasTrayBackgroundPresence(): boolean {
    return (
      this.electronInit.desktopPresencePolicy ===
      DesktopPresencePolicy.TRAY_BACKGROUND
    )
  }

  private async createRouteWindow(routeHash: string): Promise<void> {
    this.routeWindowCounter += 1
    await this.createWebDocument(
      { id: `electron-route-${this.routeWindowCounter}` },
      routeHash,
    )
  }

  private buildWindowUrl(webDocumentId?: string, hash?: string): string {
    let url = webDocumentId
      ? `${APP_SCHEME}://index.html?webDocumentId=${encodeURIComponent(webDocumentId)}`
      : `${APP_SCHEME}://index.html`

    if (hash) {
      url += `#${hash}`
    }
    return url
  }

  private normalizeRouteHash(route?: string): string {
    if (!route) {
      return ''
    }
    if (route.startsWith('#')) {
      return route.slice(1)
    }
    return route
  }

  // openExternalLink opens url in the system's handler for its scheme. It
  // ignores a url outside externalLinkSchemes, and every url when the app
  // config denies external links.
  private openExternalLink(url: string): void {
    // Honor the app's setting before looking at the link.
    if (this.electronInit.externalLinks === ExternalLinks.DENY) {
      return
    }

    // Ignore a link that does not parse or names another scheme.
    let parsed: URL
    try {
      parsed = new URL(url)
    } catch {
      return
    }
    if (!externalLinkSchemes.has(parsed.protocol)) {
      return
    }

    // Open the parsed form, so the system sees the URL that was checked.
    void shell.openExternal(parsed.href)
  }

  // isInternalUrl checks if a URL is internal to the app.
  private isInternalUrl(url: string): boolean {
    try {
      const parsed = new URL(url)
      return parsed.protocol === `${APP_SCHEME}:`
    } catch {
      return false
    }
  }

  private isRuntimeDownloadUrl(url: string): boolean {
    try {
      const parsed = new URL(url)
      return (
        parsed.protocol === `${APP_SCHEME}:` &&
        runtimeDownloadPathPattern.test(parsed.pathname)
      )
    } catch {
      return false
    }
  }

  // createWebDocument is called by the WebRuntimeHost to create a new WebDocument.
  private async createWebDocument(
    req: Message<CreateWebDocumentRequest>,
    hash?: string,
  ): Promise<CreateWebDocumentResponse> {
    const id = req.id
    if (!id) {
      return { created: false }
    }
    const nwindow = this.createWindow(id, hash)
    this.browserWindows[id] = nwindow
    if (id === 'electron-init') {
      this.desktopRuntimeResource.setMainWindowOpen(true)
    }
    return { created: true }
  }

  // removeWebDocument is called to remove a browser window.
  private async removeWebDocument(
    req: Message<RemoveWebDocumentRequest>,
  ): Promise<RemoveWebDocumentResponse> {
    const doc = req.id && this.browserWindows[req.id]
    if (!doc) {
      return { removed: false }
    }
    this.abortWebDocumentFetches(req.id)
    // NOTE: the close() call might not work if !closable or interrupted.
    // The close() call behaves the same as if the user clicked the X.
    doc.close()
    return { removed: true }
  }
}

function sendE2EJSON(res: ServerResponse, statusCode: number, value: unknown) {
  res.statusCode = statusCode
  res.setHeader('content-type', 'application/json')
  res.end(
    JSON.stringify(value, (_key, val) =>
      typeof val === 'bigint' ? val.toString() : val,
    ),
  )
}

function sendE2EError(res: ServerResponse, statusCode: number) {
  sendE2EJSON(res, statusCode, { error: 'internal server error' })
}

async function readE2EJSON<T>(req: IncomingMessage): Promise<T> {
  const chunks: Buffer[] = []
  for await (const chunk of req) {
    chunks.push(Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk))
  }
  const raw = Buffer.concat(chunks).toString('utf8').trim()
  return raw ? (JSON.parse(raw) as T) : ({} as T)
}

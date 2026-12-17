import { EventEmitter } from 'node:events'
import { existsSync, realpathSync } from 'node:fs'
import { createServer as createHTTPServer, type Server } from 'node:http'
import { isAbsolute, relative, resolve, sep } from 'node:path'
import { pushable } from 'it-pushable'
import {
  createServer,
  DevEnvironment,
  version,
  type Alias,
  type Connect,
  type HotChannel,
  type HotPayload,
  type Plugin,
  type ViteDevServer,
} from 'vite'

import {
  Event,
  InvokeRequest,
  InvokeResponse,
  SendRequest,
  Session,
  WatchRequest,
} from '../../../frontend/frontend.pb.js'
import {
  DevelopmentChange,
  DevelopmentChangeKind,
  DevelopmentConfig,
  DevelopmentResult,
} from './vite.pb.js'
import { buildConfig, createDevelopmentViteLogger } from './build.js'
import {
  adaptDevelopmentClient,
  bindDevelopmentImports,
} from './development-client.js'
import { goTsResolver } from './go-ts-resolver.js'
import { SourceWatcher } from './source-watcher.js'
import { collectExportNames, generateFacadeModule } from './facade-exports.js'
import {
  isWebPkgModule,
  readPackageServedNameMap,
  resolveNodeWebPkgRoot,
} from './plugin.js'

/**
 * excludeExternalAliases keeps aliases from rewriting external packages or
 * their subpaths. Vite applies aliases before any plugin, so an alias that
 * matched an external import would bypass the import map. Each alias becomes a
 * pattern guarded by a lookbehind that inspects the whole import. The alias's
 * match, capture groups, and replacement are unchanged. A string alias keeps
 * its exact-or-subpath matching.
 */
export function excludeExternalAliases(
  aliases: Alias[],
  external: string[],
): Alias[] {
  if (external.length === 0) return aliases
  const pkgs = external.map(escapeRegExp).join('|')
  const guard = `(?<=^(?!(?:${pkgs})(?:/|$))[\\s\\S]*)`
  return aliases.map((alias) => {
    const pattern =
      typeof alias.find === 'string'
        ? `^${escapeRegExp(alias.find)}(?=/|$)`
        : alias.find.source
    const flags = typeof alias.find === 'string' ? '' : alias.find.flags
    return { ...alias, find: new RegExp(`${guard}(?:${pattern})`, flags) }
  })
}

function escapeRegExp(value: string): string {
  return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

/** escapesRoot reports whether a relative path equals the root or leaves it. */
function escapesRoot(root: string, path: string): boolean {
  const inside = relative(root, resolve(root, path))
  return (
    isAbsolute(path) ||
    !inside ||
    inside === '..' ||
    inside.startsWith('..' + sep)
  )
}

/**
 * ignoredSourcePath is the frontend watcher's filter: Vite's own exclusions
 * (.git, node_modules, test-results), the Bldr state directories (.bldr*,
 * which hold sockets a watcher cannot open), scratch files (.tmp) and vendored
 * Go modules, each with everything beneath it. It tests a segment match in
 * well under a microsecond, where a picomatch `**` glob costs about 20 us
 * under Bun; see SourceWatcher.
 */
export function ignoredSourcePath(path: string): boolean {
  return /(?:^|[\\/])(?:\.bldr[^\\/]*|\.tmp|vendor|\.git|node_modules|test-results)(?:[\\/]|$)/.test(
    path,
  )
}

/** webPkgSpecifierPrefix begins every shared package import specifier. */
const webPkgSpecifierPrefix = 'bldr-web-pkg/'

/** sourceWebPkgRoute serves shared packages with editable source by served name. */
const sourceWebPkgRoute = '@bldr-web-pkg/'

/** sourceWebPkgShim prefixes the virtual module re-exporting a source package. */
const sourceWebPkgShim = '\0bldr-web-pkg:'

/** sourceWebPkgFacadeRoute serves session-free live-rebindable facades. */
const sourceWebPkgFacadeRoute = '@bldr-facade/'

/** sourceWebPkgFacadeVirtual prefixes virtual facade modules. */
const sourceWebPkgFacadeVirtual = '\0bldr-facade:'

/** viewWrapperRoute serves self-accepting view wrapper modules for entrypoints. */
const viewWrapperRoute = '@bldr-view/'

/** viewWrapperVirtual prefixes the virtual module wrapping a configured entrypoint. */
const viewWrapperVirtual = '\0bldr-view:'

/** changeEvents maps reported edits to Vite's watcher events. */
const changeEvents: Record<DevelopmentChangeKind, string> = {
  [DevelopmentChangeKind.DevelopmentChangeKind_CHANGE]: 'change',
  [DevelopmentChangeKind.DevelopmentChangeKind_ADD]: 'add',
  [DevelopmentChangeKind.DevelopmentChangeKind_UNLINK]: 'unlink',
}

/** DevelopmentEnvironment retains one Vite graph behind the compiler RPC. */
export class DevelopmentEnvironment {
  private readonly messages = new EventEmitter()
  private readonly clients = new EventEmitter()
  private readonly backendMessages = new EventEmitter()
  private readonly backendClients = new EventEmitter()
  private readonly entrypoints: Set<string>
  private sequence = 0n
  private backendSequence = 0n
  private server?: ViteDevServer
  private listener?: Server
  private root?: string
  private watcher?: SourceWatcher

  /** session is immutable for this environment's lifetime. */
  public readonly session: Session

  constructor(private readonly config: DevelopmentConfig) {
    // Reject malformed namespaces and source attachments at their owner.
    if (!/^[a-zA-Z0-9-]+$/.test(config.sessionId ?? '')) {
      throw new Error('Bldr frontend: invalid session ID')
    }
    for (const entry of config.entrypoints ?? []) {
      if (escapesRoot(resolve(config.rootDir!), entry)) {
        throw new Error(
          `Bldr frontend: entrypoint escapes the project: ${entry}`,
        )
      }
    }

    // Only Bldr's route namespace crosses into browser-visible source.
    const routePrefix = config.routePrefix || '/b/fe/'
    if (!/^\/b\/fe\/(?:rpc\/[a-zA-Z0-9_-]+\/)?$/.test(routePrefix)) {
      throw new Error('Bldr frontend: invalid route prefix')
    }
    this.entrypoints = new Set(config.entrypoints ?? [])
    this.session = Session.create({
      id: config.sessionId,
      routePrefix: `${routePrefix}${config.sessionId}/`,
      entrypoints: [...this.entrypoints],
      viteVersion: version,
    })
  }

  /** start publishes readiness after middleware and dependency preparation. */
  public async start(): Promise<DevelopmentResult> {
    // Load the project's ordinary plugins in an isolated compiler process.
    const root = resolve(this.config.rootDir!)
    this.root = realpathSync(root)
    const dist = resolve(this.config.distDir!)
    const dependencies = resolve(root, 'node_modules')
    process.env.BLDR_PROJECT_ROOT = root
    process.env.BLDR_DIST_ROOT = dist
    process.env.NODE_ENV = 'development'

    // Discover the compiler and project configuration files.
    const distSource = existsSync(resolve(dist, 'bldr'))
      ? resolve(dist, 'bldr')
      : dist
    const configPaths = [
      resolve(distSource, 'web/bundler/vite/vite-base.config.ts'),
      ...(this.config.configPaths ?? []).map((value) => resolve(root, value)),
    ]
    if (!this.config.disableProjectConfig) {
      for (const extension of ['ts', 'js', 'mjs', 'cjs']) {
        const path = resolve(root, `vite.config.${extension}`)
        if (existsSync(path) && !configPaths.includes(path))
          configPaths.push(path)
      }
    }
    const config = await buildConfig(
      { command: 'serve', mode: 'development' },
      ...configPaths,
    )

    // Resolve the shared packages' immutable served entry names.
    const webPkgIDs = this.config.webPkgIds ?? []
    const servedNameMaps: Record<string, Map<string, string>> = {}
    for (const pkgID of webPkgIDs) {
      const pkgRoot = resolveNodeWebPkgRoot(pkgID, root)
      if (pkgRoot) servedNameMaps[pkgID] = readPackageServedNameMap(pkgRoot)
    }

    // Preserve canonical imports and the project's source aliases.
    const canonical = [
      ...new Set([...(this.config.externalPkgs ?? []), '@aptre/bldr']),
    ]
    const external = [...canonical, ...webPkgIDs]
    const inPackages = (source: string, pkgs: string[]) =>
      pkgs.some((pkg) => source === pkg || source.startsWith(pkg + '/'))
    const isExternal = (source: string) => inPackages(source, external)
    const aliases = Array.isArray(config.resolve?.alias)
      ? config.resolve.alias
      : Object.entries(config.resolve?.alias ?? {}).map(
          ([find, replacement]) => ({ find, replacement }),
        )
    const refreshPath = `${this.session.routePrefix}@react-refresh`
    const sessionID = this.session.id!
    const sessionRoutePrefix = this.session.routePrefix!
    const getServer = () => this.server
    const entrypoints = this.entrypoints

    // aliasTarget returns the path a project alias rewrites source to.
    const aliasTarget = (source: string) => {
      const alias = aliases.find(({ find }) =>
        typeof find === 'string'
          ? source === find || source.startsWith(find + '/')
          : find.test(source),
      )
      return alias ? source.replace(alias.find, alias.replacement) : null
    }

    // editableTarget returns the project source path an aliased import of a
    // shared package resolves to, or null when it has no editable source.
    const editableTarget = (source: string) => {
      const target = aliasTarget(source)
      if (!target || inPackages(source, canonical)) return null
      const local = relative(root, target)
      const inside =
        isAbsolute(target) &&
        local !== '..' &&
        !local.startsWith('..' + sep) &&
        !isAbsolute(local) &&
        local.split(sep)[0] !== 'node_modules'
      return inside ? target : null
    }

    // Serve shared packages with editable source through session-free facades
    // so the browser's frozen import map remains valid across resyncs and
    // compiler session replacements.
    const baseRoutePrefix = this.config.routePrefix || '/b/fe/'
    const sourcePkgIDs = webPkgIDs.filter((id) => editableTarget(id))
    const webPkgImports: Record<string, string> = {}
    for (const id of webPkgIDs) {
      const served = sourcePkgIDs.includes(id)
        ? `${baseRoutePrefix}facade/${id}/`
        : `/b/pkg/${id}/`
      webPkgImports[`${webPkgSpecifierPrefix}${id}/`] = served
    }
    const sourceWebPkgSpecifier = (url: string, routePrefix: string) => {
      const served = url.split('?')[0]!.slice(routePrefix.length + 1)
      const id = sourcePkgIDs.find((id) => served.startsWith(id + '/'))
      return id && served.endsWith('.mjs') ? served.slice(0, -4) : null
    }

    // Keep canonical import-map modules external before Vite resolves aliases.
    const adapter: Plugin = {
      name: 'bldr-frontend',
      enforce: 'pre',
      configureServer(server) {
        // Middleware mode broadcasts Vite errors but falls through to the host.
        // Retain the failure status before Vite's error middleware consumes it.
        const markError: Connect.ErrorHandleFunction = (
          error,
          _request,
          response,
          next,
        ) => {
          response.statusCode = 500
          next(error)
        }
        return () => server.middlewares.use(markError)
      },
      async resolveId(source, importer) {
        if (this.environment?.name === 'backend') return null
        // Preserve the document's refresh runtime and shared package boundary.
        if (source === '/@react-refresh')
          return { id: refreshPath, external: true }
        if (source.startsWith('/' + viewWrapperRoute)) {
          const entrypoint = source
            .split('?')[0]!
            .slice(viewWrapperRoute.length + 1)
          return entrypoints.has(entrypoint)
            ? viewWrapperVirtual + entrypoint
            : null
        }
        if (source.startsWith('/' + sourceWebPkgRoute)) {
          const specifier = sourceWebPkgSpecifier(source, sourceWebPkgRoute)
          return specifier ? sourceWebPkgShim + specifier : null
        }
        if (source.startsWith('/' + sourceWebPkgFacadeRoute)) {
          const specifier = sourceWebPkgSpecifier(
            source,
            sourceWebPkgFacadeRoute,
          )
          return specifier ? sourceWebPkgFacadeVirtual + specifier : null
        }
        if (!isExternal(source)) return null

        // Project-local shared UI uses the same graph as application sources.
        // Canonical renderer packages always retain their import-map identity.
        const target = isWebPkgModule(source)
          ? editableTarget(source)
          : aliasTarget(source)
        if (target) return this.resolve(target, importer, { skipSelf: true })
        if (isWebPkgModule(source) || inPackages(source, canonical))
          return { id: source, external: true }
        return null
      },
      async load(id) {
        if (this.environment?.name === 'backend') return null
        // Vite pre-transforms every static import whose resolved id is not a
        // URL, including the bare ids resolveId marks external above, and logs
        // a failed load for each (hundreds per page). The document import map
        // serves these ids and bindDevelopmentImports rewrites every import of
        // them, so this body only answers the warmup. It throws if a missed
        // rewrite ever makes the browser evaluate it.
        if (isExternal(id) && (isWebPkgModule(id) || inPackages(id, canonical)))
          return `throw new Error(${JSON.stringify(id + ' is served by the import map')})\n`
        // Wrap each configured entrypoint in a self-accepting view boundary so
        // an unaccepted update remounts only that view instead of the document.
        if (id.startsWith(viewWrapperVirtual)) {
          const entrypoint = id.slice(viewWrapperVirtual.length)
          const specifier = JSON.stringify('/' + entrypoint)
          const key = JSON.stringify(entrypoint)
          return (
            `import * as source from ${specifier}\n` +
            `import { publishView } from '@aptre/bldr'\n` +
            `export default publishView(${key}, source)\n` +
            `if (import.meta.hot) { import.meta.hot.accept() }\n`
          )
        }

        // Generate a session-free live-rebindable facade whose export let
        // bindings initialize from the current session's shim and update in
        // place on resync or compiler session replacement.
        if (id.startsWith(sourceWebPkgFacadeVirtual)) {
          const rawSpecifier = id.slice(sourceWebPkgFacadeVirtual.length)
          const servedPath = sourceWebPkgRoute + rawSpecifier + '.mjs'
          // Emit root-relative shim path so Vite resolves it through adapter.resolveId
          // and prepends the active session's base route prefix automatically.
          const shimUrl = `/${servedPath}`
          const clientEnv = getServer()?.environments.client
          const exportNames = await collectExportNames(
            rawSpecifier,
            async (source, importer) => {
              // transformRequest rewrites imports with the session base prefix;
              // strip it before re-resolving transitive export * targets.
              const normalized = source.startsWith(sessionRoutePrefix)
                ? '/' + source.slice(sessionRoutePrefix.length)
                : source
              const resolved = await this.resolve(normalized, importer)
              return resolved && !resolved.external ? resolved.id : null
            },
            async (moduleId) => {
              if (!clientEnv) return null
              const res = await clientEnv.transformRequest(moduleId)
              return res?.code ?? null
            },
          )
          return generateFacadeModule(shimUrl, servedPath, exportNames)
        }

        // A shim has a default export even when its source has none. Reading
        // the namespace keeps that case from failing to link, and publishing it
        // lets graph resync detect when prebuilt code holds a stale instance.
        if (!id.startsWith(sourceWebPkgShim)) return null
        const rawSpecifier = id.slice(sourceWebPkgShim.length)
        const specifier = JSON.stringify(rawSpecifier)
        const servedPath = JSON.stringify(
          sourceWebPkgRoute + rawSpecifier + '.mjs',
        )
        return (
          `import * as source from ${specifier}\n` +
          `import { publishShim } from '@aptre/bldr'\n` +
          `publishShim(${servedPath}, source)\n` +
          `export * from ${specifier}\n` +
          `export default source.default\n`
        )
      },
      transform(code, id) {
        if (this.environment?.name === 'backend') return null
        if (id.split('?')[0].endsWith('/vite/dist/client/client.mjs')) {
          return { code: adaptDevelopmentClient(code, sessionID), map: null }
        }
        return null
      },
    }
    const canonicalImports: Plugin = {
      name: 'bldr-frontend-imports',
      enforce: 'post',
      transform: {
        order: 'post',
        handler(code) {
          if (this.environment?.name === 'backend') return null
          const bound = bindDevelopmentImports(
            code,
            sessionRoutePrefix,
            external,
            refreshPath,
            webPkgIDs,
            servedNameMaps,
          )
          return bound === code ? null : { code: bound, map: null }
        },
      },
    }
    const channel: HotChannel = {
      send: (payload) => this.publish(payload),
      on: this.clients.on.bind(this.clients),
      off: this.clients.off.bind(this.clients),
    }
    const backendChannel: HotChannel = {
      send: (payload) => this.publishBackend(payload),
      on: this.backendClients.on.bind(this.backendClients),
      off: this.backendClients.off.bind(this.backendClients),
    }

    // Vite's listener is private, so every browser module crosses Bldr Fetch.
    this.server = await createServer({
      ...config,
      configFile: false,
      root,
      cacheDir: this.config.cacheDir,
      base: this.session.routePrefix,
      appType: 'custom',
      mode: 'development',
      clearScreen: false,
      oxc: config.oxc === false ? false : { target: 'es2022', ...config.oxc },
      customLogger: createDevelopmentViteLogger(),
      plugins: [
        adapter,
        ...(config.plugins ?? []),
        goTsResolver(root, dist),
        canonicalImports,
      ],
      resolve: {
        ...config.resolve,
        alias: excludeExternalAliases(aliases, external),
      },
      optimizeDeps: {
        ...config.optimizeDeps,
        entries: this.config.entrypoints,
        // Shared packages with editable source resolve through the adapter
        // to project files, so they stay scannable. Vite's scanner treats an
        // excluded id as external and never crawls it, which hid their
        // dependencies until the page imported them and forced a dependency
        // rebundle and full reload during cold start.
        exclude: [
          ...new Set([
            ...(config.optimizeDeps?.exclude ?? []),
            ...external.filter((id) => !sourcePkgIDs.includes(id)),
          ]),
        ],
      },
      server: {
        middlewareMode: true,
        ws: false,
        hmr: true,
        // An external source owner reports each edit through change().
        // Otherwise the compiler's SourceWatcher drives Vite's watcher events,
        // unless the project configured Vite's own watcher.
        watch:
          this.config.externalChanges || !config.server?.watch
            ? null
            : {
                ...config.server.watch,
                ignored: config.server.watch.ignored ?? ignoredSourcePath,
              },
        fs: {
          strict: true,
          allow: [
            root,
            dist,
            ...(config.server?.fs?.allow ?? []),
            ...(existsSync(dependencies) ? [realpathSync(dependencies)] : []),
          ],
        },
      },
      environments: {
        client: {
          dev: {
            createEnvironment: (name, resolved) =>
              new DevEnvironment(name, resolved, {
                hot: true,
                transport: channel,
              }),
          },
        },
        backend: {
          consumer: 'server',
          resolve: {
            noExternal: true,
          },
          dev: {
            createEnvironment: (name, resolved) =>
              new DevEnvironment(name, resolved, {
                hot: true,
                transport: backendChannel,
              }),
          },
        },
      },
    })
    const server = this.server

    // Own the source watcher when neither an external owner nor the project
    // configures one; a project's explicit null keeps it off. Vite's
    // NoopWatcher receives its events, and files Vite asks to watch outside
    // the root reach the same watcher.
    if (!this.config.externalChanges && config.server?.watch === undefined) {
      const cacheDir = this.config.cacheDir
        ? relative(root, resolve(root, this.config.cacheDir))
        : ''
      const watcher = new SourceWatcher(
        root,
        (path) =>
          ignoredSourcePath(path) ||
          (cacheDir !== '' &&
            (path === cacheDir || path.startsWith(cacheDir + sep))),
        (event, path) => server.watcher.emit(event, path),
        (error) =>
          server.config.logger.warn(`source watcher: ${error.message}`),
      )
      server.watcher.add = (paths) => {
        for (const path of [paths].flat()) watcher.addFile(resolve(root, path))
        return server.watcher
      }
      this.watcher = watcher
      void watcher.start()
    }

    // Configuration changes close this compiler so its supervisor can replace it.
    server.restart = async () => {
      await this.close()
      process.exit(0)
    }

    // Serve Vite middleware through the compiler's private HTTP adapter.
    this.listener = createHTTPServer((request, response) => {
      server.middlewares(request, response, () => {
        if (response.statusCode === 500) {
          response.end('Frontend compilation failed')
          return
        }
        response.writeHead(404)
        response.end('Frontend module not found')
      })
    })
    const listener = this.listener

    // Bun can expire keep-alive while a completed write is still draining to
    // Bldr's RPC proxy. The compiler lifetime owns these private connections.
    // close() releases them explicitly after cancellation or replacement.
    listener.keepAliveTimeout = 0
    await new Promise<void>((resolve, reject) => {
      listener.once('error', reject)
      listener.listen(0, '127.0.0.1', () => {
        listener.off('error', reject)
        resolve()
      })
    })
    const address = listener.address()
    if (!address || typeof address === 'string')
      throw new Error('Bldr frontend listener has no TCP address')

    // Dependency preparation is admitted by the native caller, not idle time.
    await server.environments.client.depsOptimizer?.scanProcessing
    const refresh =
      await server.environments.client.pluginContainer.load('/@react-refresh')
    return {
      session: this.session,
      privateUrl: `http://127.0.0.1:${address.port}`,
      refreshRuntime: typeof refresh === 'string' ? refresh : refresh?.code,
      webPkgImports,
    }
  }

  /**
   * watch emits a snapshot and bounded updates. A gap forces client recovery.
   */
  public async *watch(
    request?: WatchRequest,
    signal?: AbortSignal,
  ): AsyncGenerator<Event> {
    const isBackend = request?.environment === 'backend'
    const messages = isBackend ? this.backendMessages : this.messages
    const clients = isBackend ? this.backendClients : this.clients

    // Subscribe synchronously before yielding the current sequence.
    const queue = pushable<Event>({ objectMode: true })
    const receive = (event: Event) => {
      if (queue.readableLength >= 64) {
        queue.end(new Error('Bldr frontend update consumer fell behind'))
        return
      }
      queue.push(event)
    }
    const abort = () => queue.end()
    messages.on('update', receive)
    messages.on('close', abort)
    signal?.addEventListener('abort', abort, { once: true })
    if (signal?.aborted) abort()

    // Forward the snapshot and updates until this subscription is released.
    try {
      const sequence = isBackend ? this.backendSequence : this.sequence
      yield Event.create({ session: this.session, sequence })
      clients.emit('connection')
      yield* queue
    } finally {
      messages.off('update', receive)
      messages.off('close', abort)
      signal?.removeEventListener('abort', abort)
      queue.end()
    }
  }

  /** send accepts upstream custom events only for the current environment. */
  public send(request: SendRequest): void {
    // Vite owns this opaque protocol. Narrow its client event at the adapter.
    if (request.sessionId !== this.session.id)
      throw new Error('Bldr frontend session expired')
    const payload: unknown = JSON.parse(request.payload ?? '')
    if (
      !payload ||
      typeof payload !== 'object' ||
      !('type' in payload) ||
      payload.type !== 'custom' ||
      !('event' in payload) ||
      typeof payload.event !== 'string'
    ) {
      throw new Error('Bldr frontend: expected a Vite custom event')
    }
    const data = 'data' in payload ? payload.data : undefined
    const isBackend = request.environment === 'backend'
    const clients = isBackend ? this.backendClients : this.clients
    const publish = isBackend
      ? (reply: HotPayload) => this.publishBackend(reply)
      : (reply: HotPayload) => this.publish(reply)
    clients.emit(payload.event, data, {
      send: publish,
    })
  }

  /**
   * invoke executes one Vite ModuleRunner transport invoke request against the
   * named Vite environment (defaulting to "backend").
   */
  public async invoke(request: InvokeRequest): Promise<InvokeResponse> {
    if (request.sessionId && request.sessionId !== this.session.id) {
      throw new Error('Bldr frontend session expired')
    }
    const server = this.server
    if (!server) {
      throw new Error('Bldr frontend: environment is not started')
    }
    const envName = request.environment || 'backend'
    const env = server.environments[envName]
    if (!env) {
      throw new Error(`Bldr frontend: unknown Vite environment: ${envName}`)
    }

    const parsed = JSON.parse(request.payload ?? '{}') as {
      data?: { name?: string; data?: unknown[] }
    }
    const name = parsed?.data?.name
    const args = parsed?.data?.data ?? []
    try {
      if (name === 'getBuiltins') {
        return InvokeResponse.create({
          payload: JSON.stringify({ result: [] }),
        })
      }
      if (name === 'fetchModule') {
        const id = String(args[0] ?? '')
        const importer = typeof args[1] === 'string' ? args[1] : undefined
        const options =
          args[2] && typeof args[2] === 'object'
            ? (args[2] as { cached?: boolean; startOffset?: number })
            : undefined
        const result = await env.fetchModule(id, importer, options)
        return InvokeResponse.create({
          payload: JSON.stringify({ result }),
        })
      }
      return InvokeResponse.create({
        payload: JSON.stringify({ result: null }),
      })
    } catch (error) {
      const err = error instanceof Error ? error : new Error(String(error))
      return InvokeResponse.create({
        payload: JSON.stringify({
          error: {
            name: err.name,
            message: err.message,
            stack: err.stack,
          },
        }),
      })
    }
  }

  /** change delivers edits the source owner already wrote under the root. */
  public change(changes: DevelopmentChange[]): void {
    // Validate the whole batch before Vite observes any of it.
    if (!this.config.externalChanges)
      throw new Error('Bldr frontend: environment watches its own source')
    const server = this.server
    const root = this.root
    if (!server || !root)
      throw new Error('Bldr frontend: environment is not started')
    const events = changes.map((change) => {
      const path = change.path ?? ''
      if (escapesRoot(root, path)) {
        throw new Error(`Bldr frontend: change escapes the project: ${path}`)
      }
      return {
        path: resolve(root, path),
        event: changeEvents[change.kind ?? 0],
      }
    })

    // Vite's watcher listeners own invalidation and HMR for each event.
    for (const { path, event } of events) server.watcher.emit(event, path)
  }

  /**
   * updateEntrypoints updates the configured view wrappers in place and emits
   * an ordered entrypoint-list event in the same compiler session.
   */
  public updateEntrypoints(nextEntrypoints: string[]): void {
    // Validate every requested entrypoint stays inside the project root.
    const root = resolve(this.config.rootDir!)
    for (const entry of nextEntrypoints) {
      if (escapesRoot(root, entry)) {
        throw new Error(
          `Bldr frontend: entrypoint escapes the project: ${entry}`,
        )
      }
    }

    // Update the live entrypoint set and publish an ordered event without
    // changing the session ID.
    this.entrypoints.clear()
    for (const entry of nextEntrypoints) {
      this.entrypoints.add(entry)
    }
    const list = [...this.entrypoints]
    this.session.entrypoints = list
    this.sequence++
    this.messages.emit(
      'update',
      Event.create({
        sequence: this.sequence,
        entrypoints: list,
      }),
    )
  }

  /** close releases the listener, graph, watchers, and pending subscriptions. */
  public async close(): Promise<void> {
    // Close subscriptions before awaiting Vite's outstanding transforms.
    this.watcher?.close()
    this.messages.emit('close')
    this.backendMessages.emit('close')
    const listener = this.listener
    this.listener = undefined
    const closed =
      listener &&
      new Promise<void>((resolve, reject) =>
        listener.close((error) => {
          if (
            error &&
            (error as NodeJS.ErrnoException).code !== 'ERR_SERVER_NOT_RUNNING'
          )
            reject(error)
          else resolve()
        }),
      )
    listener?.closeAllConnections()
    await Promise.all([this.server?.close(), closed])
  }

  /** publish assigns ordering at the compiler graph's notification boundary. */
  private publish(payload: HotPayload): void {
    this.sequence++
    this.messages.emit(
      'update',
      Event.create({
        sequence: this.sequence,
        payload: JSON.stringify(payload),
      }),
    )
  }

  /** publishBackend assigns ordering for backend environment HMR events. */
  private publishBackend(payload: HotPayload): void {
    this.backendSequence++
    this.backendMessages.emit(
      'update',
      Event.create({
        sequence: this.backendSequence,
        payload: JSON.stringify(payload),
      }),
    )
  }
}

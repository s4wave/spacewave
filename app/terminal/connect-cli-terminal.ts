import {
  Client as ResourceClient,
  isResourceClientInitTimeout,
  ResourceServiceClient,
  ResourceServiceServiceName,
  type ClientResourceRef,
} from '@aptre/bldr-sdk/resource/index.js'
import {
  createHandler,
  createMux,
  type Client as SRPCClient,
  type LookupMethod,
  type MessageStream,
} from 'starpc'

import type { RunCliRequest } from '@s4wave/sdk/cli/terminal/terminal.pb.js'
import { CliTerminalServiceClient } from '@s4wave/sdk/cli/terminal/terminal_srpc.pb.js'
import { Root } from '@s4wave/sdk/root'
import type { Session } from '@s4wave/sdk/session/session.js'
import { SessionResourceServiceDefinition } from '@s4wave/sdk/session/session_srpc.pb.js'
import { SystemStatusServiceDefinition } from '@s4wave/sdk/status/status_srpc.pb.js'
import type { TerminalFrame } from '@s4wave/sdk/terminal/terminal.pb.js'

const cliPluginResourceServiceId =
  'plugin/spacewave-cli-plugin/' + ResourceServiceServiceName

// connectCliTerminal runs one CLI prompt in the CLI plugin. Core refuses to
// mount a Session for that plugin, so the page lends it the reads the commands
// make, for this Session alone, until the prompt ends.
export async function* connectCliTerminal(
  plugin: SRPCClient,
  core: ResourceClient,
  sessionIndex: number,
  frames: MessageStream<TerminalFrame>,
  signal: AbortSignal,
): AsyncGenerator<TerminalFrame> {
  // Tie the plugin connection to this prompt.
  const connection = new AbortController()
  const promptSignal = AbortSignal.any([signal, connection.signal])
  const resources = new ResourceClient(
    new ResourceServiceClient(plugin, { service: cliPluginResourceServiceId }),
    promptSignal,
  )
  try {
    // Lend the Session, then run the prompt over it.
    const root = await accessPluginRoot(resources, promptSignal)
    const { resourceId } = await resources.attachResource(
      'cli-session',
      buildCliSessionReads(core, sessionIndex),
      promptSignal,
    )
    const terminal = new CliTerminalServiceClient(root.client)
    yield* terminal.RunCli(
      runCliRequests(resourceId, sessionIndex, frames),
      promptSignal,
    )
  } finally {
    connection.abort()
  }
}

// accessPluginRoot waits for the CLI plugin to answer. The first use of the
// plugin fetches it, which can take longer than one connection attempt waits,
// so an attempt that runs out of time starts another until signal ends.
export async function accessPluginRoot(
  resources: Pick<ResourceClient, 'accessRootResource'>,
  signal: AbortSignal,
): Promise<ClientResourceRef> {
  for (;;) {
    try {
      return await resources.accessRootResource()
    } catch (error) {
      if (signal.aborted || !isResourceClientInitTimeout(error)) throw error
    }
  }
}

// runCliRequests sends the lent Session before the terminal frames.
async function* runCliRequests(
  sessionResourceId: number,
  sessionIndex: number,
  frames: MessageStream<TerminalFrame>,
): AsyncGenerator<RunCliRequest> {
  yield {
    body: { case: 'init', value: { sessionResourceId, sessionIndex } },
  }
  for await (const frame of frames) {
    yield { body: { case: 'frame', value: frame } }
  }
}

// buildCliSessionReads serves the four Session reads the CLI commands make and
// no other method. It takes no request field from the plugin, because
// WatchResourcesList has one that makes core mount and read every Space. Each
// call mounts the Session for its own duration, so a prompt outlives a reconnect
// to core.
export function buildCliSessionReads(
  core: ResourceClient,
  sessionIndex: number,
): LookupMethod {
  const mountSession = async (signal: AbortSignal): Promise<Session> => {
    using root = new Root(await core.accessRootResource())
    const mounted = await root.mountSessionByIdx(
      { sessionIdx: sessionIndex },
      signal,
    )
    if (!mounted) throw new Error(`no session found at index ${sessionIndex}`)
    return mounted.session
  }
  async function* watchSession<T>(
    signal: AbortSignal,
    watch: (session: Session) => AsyncIterable<T>,
  ): AsyncGenerator<T> {
    using session = await mountSession(signal)
    yield* watch(session)
  }

  const mux = createMux()
  mux.register(
    createHandler(SessionResourceServiceDefinition, {
      GetSessionInfo: async (_request, signal) => {
        using session = await mountSession(signal)
        return await session.getSessionInfo(signal)
      },
      WatchResourcesList: (_request, signal) =>
        watchSession(signal, (session) =>
          session.watchResourcesList({}, signal),
        ),
      WatchLockState: (_request, signal) =>
        watchSession(signal, (session) => session.watchLockState({}, signal)),
    }),
  )
  mux.register(
    createHandler(SystemStatusServiceDefinition, {
      WatchRecoveryStatus: (_request, signal) =>
        watchSession(signal, (session) =>
          session.systemStatus.watchRecoveryStatus(signal),
        ),
    }),
  )
  return mux.lookupMethod
}
